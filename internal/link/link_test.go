package link

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/accuknox/agentz/internal/enrollment"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	"github.com/accuknox/agentz/internal/link/linkpb"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

func listen(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return listener
}

// authority issues identities as SPIRE would.
type authority struct {
	domain spiffeid.TrustDomain
	key    *ecdsa.PrivateKey
	cert   *x509.Certificate
}

func newAuthority(t *testing.T) *authority {
	t.Helper()
	ca := &authority{domain: spiffeid.RequireTrustDomainFromString("agentz.test")}
	ca.cert, ca.key = ca.sign(t, &x509.Certificate{
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
		NotAfter:              time.Now().Add(time.Hour),
		URIs:                  []*url.URL{ca.domain.ID().URL()},
	})
	return ca
}

func (ca *authority) sign(t *testing.T, template *x509.Certificate) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template.SerialNumber = big.NewInt(time.Now().UnixNano())
	template.Subject = pkix.Name{Organization: []string{"test"}}
	template.NotBefore = time.Now().Add(-time.Minute)
	parent, signer := ca.cert, ca.key
	if parent == nil {
		parent, signer = template, key
	}
	der, err := x509.CreateCertificate(rand.Reader, template, parent, key.Public(), signer)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}

// identity is one workload's certificate, renewable like the Workload API's.
type identity struct {
	ca      *authority
	current atomic.Pointer[x509svid.SVID]
}

func (ca *authority) issue(t *testing.T, id spiffeid.ID, life time.Duration) *identity {
	t.Helper()
	i := &identity{ca: ca}
	i.renew(t, id, life)
	return i
}

func (i *identity) renew(t *testing.T, id spiffeid.ID, life time.Duration) {
	t.Helper()
	cert, key := i.ca.sign(t, &x509.Certificate{
		NotAfter:    time.Now().Add(life),
		URIs:        []*url.URL{id.URL()},
		KeyUsage:    x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	})
	i.current.Store(&x509svid.SVID{ID: id, Certificates: []*x509.Certificate{cert}, PrivateKey: key})
}

func (i *identity) GetX509SVID() (*x509svid.SVID, error) { return i.current.Load(), nil }

func (i *identity) GetX509BundleForTrustDomain(spiffeid.TrustDomain) (*x509bundle.Bundle, error) {
	return x509bundle.FromX509Authorities(i.ca.domain, []*x509.Certificate{i.ca.cert}), nil
}

func (ca *authority) worker(t *testing.T, installation, enrolled uuid.UUID) *identity {
	return ca.issue(t, enrollment.WorkerID(ca.domain, installation, enrolled), time.Hour)
}

func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// lostLink fails every exchange, as a dropped connection does.
type lostLink struct {
	linkpb.LinkClient
	session  *workerSession
	attempts atomic.Int64
}

func (l *lostLink) Exchange(context.Context, ...grpc.CallOption) (grpc.BidiStreamingClient[linkpb.Frame, linkpb.Frame], error) {
	if l.attempts.Add(1) == 1000 {
		l.session.close()
	}
	return nil, errLost
}

func TestLostSessionOpensNoMoreExchanges(t *testing.T) {
	for _, kind := range []linkpb.Lane{linkpb.Lane_LANE_INTERACTIVE, linkpb.Lane_LANE_CONTROL} {
		group, ctx := errgroup.WithContext(t.Context())
		worker := &workerSession{ctx: ctx, group: group}
		client := &lostLink{session: worker}
		spare := laneLimits[kind] / 2
		worker.lanes[kind] = workerLane{client: client, spare: spare}
		worker.demand(kind, 0)
		if err := group.Wait(); status.Code(err) != codes.Unavailable {
			t.Fatalf("losing the %v lane returned %v", kind, err)
		}
		if n := client.attempts.Load(); n != int64(spare) {
			t.Errorf("the %v lane opened %d exchanges, want only the first %d", kind, n, spare)
		}
	}
}

// memoryRoute stores one installation's route.
type memoryRoute struct {
	Queries
	gateway *Gateway
	status  atomic.Pointer[[]byte]
	// adopting runs after the handshake and before the Welcome.
	adopting func()
}

func (r *memoryRoute) GatewayAdoptClusterConnection(context.Context, gatewaydb.GatewayAdoptClusterConnectionParams) (int64, error) {
	if r.adopting != nil {
		r.adopting()
	}
	return 1, nil
}

func (*memoryRoute) GatewayRenewClusterConnections(_ context.Context, p gatewaydb.GatewayRenewClusterConnectionsParams) ([]gatewaydb.GatewayRenewClusterConnectionsRow, error) {
	return []gatewaydb.GatewayRenewClusterConnectionsRow{{InstallationID: p.InstallationIds[0], Generation: 1}}, nil
}

func (*memoryRoute) GatewayReleaseClusterConnection(context.Context, gatewaydb.GatewayReleaseClusterConnectionParams) error {
	return nil
}

func (r *memoryRoute) GatewayReportCluster(_ context.Context, p gatewaydb.GatewayReportClusterParams) (bool, error) {
	r.status.Store(&p.Status)
	return true, nil
}

func (r *memoryRoute) GatewayGetClusterRoute(context.Context, uuid.UUID) (gatewaydb.GatewayGetClusterRouteRow, error) {
	status := r.status.Load()
	if status == nil {
		return gatewaydb.GatewayGetClusterRouteRow{}, pgx.ErrNoRows
	}
	return gatewaydb.GatewayGetClusterRouteRow{
		GatewayID:  r.gateway.id,
		Generation: 1,
		Status:     *status,
	}, nil
}

type echoFiles struct {
	runtimepb.UnimplementedAgentFilesServer
}

func (echoFiles) Transfer(stream runtimepb.AgentFiles_TransferServer) error {
	for {
		input, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		out := &runtimepb.Content{Kind: &runtimepb.Content_Data{Data: input.GetData()}}
		if err := stream.Send(out); err != nil {
			return err
		}
	}
}

func healthy(context.Context) *runtimepb.Status {
	current := &runtimepb.Status{ObservedAt: timestamppb.Now()}
	current.Checks = []*runtimepb.Check{{Name: "runtime", Ready: true}}
	for name, contract := range runtimepb.Contracts() {
		current.Features = append(current.Features, &runtimepb.Feature{Name: name, Contract: contract})
	}
	return current
}

// lostConn passes nothing once lost, but stays open, like a stalled proxy tunnel.
type lostConn struct {
	net.Conn
	lost *atomic.Bool
}

func (c lostConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	for err == nil && c.lost.Load() {
		n, err = c.Conn.Read(p)
	}
	return n, err
}

func (c lostConn) Write(p []byte) (int, error) {
	if c.lost.Load() {
		return len(p), nil
	}
	return c.Conn.Write(p)
}

// lostLanes is a session in memory, whose connections can each be lost.
type lostLanes struct {
	*Gateway
	installation uuid.UUID
	current      [len(laneLimits)]atomic.Pointer[atomic.Bool]
	stopWorker   context.CancelFunc
	ended        chan error
}

func startLostLanes(t *testing.T) *lostLanes {
	t.Helper()
	installation := uuid.New()
	return startLanes(t, installation, newAuthority(t).worker(t, installation, uuid.New()), &memoryRoute{})
}

func startLanes(t *testing.T, installation uuid.UUID, self *identity, route *memoryRoute) *lostLanes {
	t.Helper()
	ca := self.ca
	l := &lostLanes{installation: installation, ended: make(chan error, 1)}
	l.Gateway = NewGateway(GatewayConfig{
		Queries: route,
		Confirm: func(context.Context, spiffeid.ID, uuid.UUID) error { return nil },
	})
	route.gateway = l.Gateway
	workers, relays := bufconn.Listen(1<<20), bufconn.Listen(1<<20)
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() {
		err := l.Serve(ctx, ca.issue(t, enrollment.GatewayID(ca.domain), time.Hour), workers, relays)
		if err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	c := &Connector{
		Server:   "passthrough:///gateway",
		ServerID: enrollment.GatewayID(ca.domain),
		Identity: self,
		Status:   healthy,
	}
	runtimepb.RegisterAgentFilesServer(c, echoFiles{})
	conns := make([]*connection, len(laneLimits))
	for kind := range conns {
		c.dialer = func(ctx context.Context, _ string) (net.Conn, error) {
			conn, err := workers.DialContext(ctx)
			lost := &atomic.Bool{}
			l.current[kind].Store(lost)
			return lostConn{Conn: conn, lost: lost}, err
		}
		var err error
		if conns[kind], err = c.dial(); err != nil {
			t.Fatal(err)
		}
	}
	worker, stopWorker := context.WithCancel(ctx)
	l.stopWorker = stopWorker
	running.Go(func() {
		next, err := c.session(worker, uuid.New(), conns)
		closeAll(next)
		l.ended <- err
	})
	t.Cleanup(func() { cancel(); running.Wait() })
	eventually(t, "a transfer", func() bool { return l.transfer(t, 0) == nil })
	return l
}

// transfer exchanges a message on a bulk stream, and another after a pause.
func (l *lostLanes) transfer(t *testing.T, pause time.Duration) error {
	ctx, cancel := context.WithTimeout(t.Context(), pause+5*time.Second)
	defer cancel()
	stream, err := runtimepb.NewAgentFilesClient(l.Conn(l.installation)).Transfer(ctx)
	if err != nil {
		return err
	}
	for range 2 {
		if err := stream.Send(&runtimepb.AgentFileInput{Kind: &runtimepb.AgentFileInput_Data{Data: []byte("part")}}); err != nil {
			return err
		}
		if _, err := stream.Recv(); err != nil {
			return err
		}
		time.Sleep(pause)
	}
	return nil
}

func (l *lostLanes) beginTransfer(t *testing.T) runtimepb.AgentFiles_TransferClient {
	t.Helper()
	stream, err := runtimepb.NewAgentFilesClient(l.Conn(l.installation)).Transfer(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	part := &runtimepb.AgentFileInput{Kind: &runtimepb.AgentFileInput_Data{Data: []byte("part")}}
	if err := stream.Send(part); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	return stream
}

func TestShutdownDrainsActiveTransfer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLostLanes(t)
		stream := l.beginTransfer(t)
		l.stopWorker()
		time.Sleep(time.Second)
		if err := stream.CloseSend(); err != nil {
			t.Fatal(err)
		}
		if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
			t.Fatalf("shutdown interrupted the transfer: %v", err)
		}
		<-l.ended
	})
}

func TestShutdownCancelsStalledTransfer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLostLanes(t)
		stream := l.beginTransfer(t)
		start := time.Now()
		l.stopWorker()
		<-l.ended
		if elapsed := time.Since(start); elapsed != 10*time.Second {
			t.Errorf("stalled transfer kept worker alive for %s", elapsed)
		}
		_, err := stream.Recv()
		code := status.Code(err)
		if (code != codes.Unavailable && code != codes.Canceled) || Undelivered(err) {
			t.Errorf("expected an unresolved transfer, got %v", err)
		}
	})
}

func TestLostBulkConnectionIsReplaced(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLostLanes(t)
		l.current[linkpb.Lane_LANE_BULK].Load().Store(true)
		start := time.Now()
		for err := l.transfer(t, 0); err != nil; err = l.transfer(t, 0) {
			if !Undelivered(err) {
				t.Errorf("a transfer that never left returned %v", err)
			}
			if lost := time.Since(start); lost > silenceLimit+heartbeatInterval {
				t.Fatalf("transfers still fail after %v: %v", lost, err)
			}
		}
		select {
		case err := <-l.ended:
			t.Errorf("losing the bulk connection ended the session: %v", err)
		default:
		}
	})
}

func TestLostControlConnectionEndsTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := startLostLanes(t)
		l.current[linkpb.Lane_LANE_CONTROL].Load().Store(true)
		start := time.Now()
		<-l.ended
		if lost := time.Since(start); lost > silenceLimit+heartbeatInterval {
			t.Errorf("the session lasted %v without its control connection", lost)
		}
	})
}

func TestQuietTransferStaysOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Long enough for the gateway to refuse pings, if it did not expect them.
		if err := startLostLanes(t).transfer(t, 10*time.Minute); err != nil {
			t.Errorf("a quiet transfer returned %v", err)
		}
	})
}

func TestSessionLifeFollowsTheFirstCertificateToExpire(t *testing.T) {
	conns := []*connection{{}, {}}
	certificates := map[string]*atomic.Pointer[time.Time]{
		"interactive replica": &conns[0].replica,
		"interactive worker":  &conns[0].worker,
		"control replica":     &conns[1].replica,
		"control worker":      &conns[1].worker,
	}
	for first := range certificates {
		for name, expiry := range certificates {
			left := 2 * time.Hour
			if name == first {
				left = time.Hour
			}
			expiry.Store(new(time.Now().Add(left)))
		}
		if life := sessionLife(conns...); life > 54*time.Minute || life < 47*time.Minute {
			t.Errorf("when the %s certificate has an hour left, the session lasts %v", first, life)
		}
	}
}

func TestRotationBeforeWelcomeKeepsTheRenewalOnTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		installation := uuid.New()
		ca := newAuthority(t)
		id := enrollment.WorkerID(ca.domain, installation, uuid.New())
		self := ca.issue(t, id, 20*time.Minute)
		presented := self.current.Load().Certificates[0].NotAfter
		rotate := func() { self.renew(t, id, time.Hour) }
		l := startLanes(t, installation, self, &memoryRoute{adopting: rotate})
		err := <-l.ended
		if left := time.Until(presented); !errors.Is(err, errRenewing) || left <= 0 {
			t.Errorf("the session ended with %v, %v before the certificate it presented", err, left)
		}
	})
}

// reportLink answers every other report until a time, and none after it.
type reportLink struct {
	linkpb.LinkClient
	until time.Time
	calls int
}

func (l *reportLink) Report(ctx context.Context, _ *linkpb.ReportRequest, _ ...grpc.CallOption) (*linkpb.ReportResponse, error) {
	l.calls++
	if l.calls%2 == 0 && time.Now().Before(l.until) {
		return &linkpb.ReportResponse{}, nil
	}
	<-ctx.Done()
	return nil, status.FromContextError(ctx.Err()).Err()
}

func TestUnansweredReportsEndTheSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		link := &reportLink{until: time.Now().Add(10 * time.Minute)}
		worker := &workerSession{ctx: t.Context(), connector: &Connector{Status: healthy}}
		worker.lanes[linkpb.Lane_LANE_CONTROL].client = link
		err := worker.report()
		silent := time.Since(link.until)
		if status.Code(err) != codes.DeadlineExceeded || silent < silenceLimit || silent > 2*time.Minute {
			t.Errorf("the session ended with %v, %v after its last answer", err, silent)
		}
	})
}

func TestConnectorRejectsChangedContractBeforeDispatch(t *testing.T) {
	c := &Connector{}
	const method = runtimepb.Readiness_Check_FullMethodName
	operation, ok := runtimepb.Lookup(method)
	if !ok {
		t.Fatal("missing readiness contract")
	}
	for _, contract := range []uint32{operation.Contract - 1, operation.Contract + 1} {
		err := c.dispatch(nil, &linkpb.Call{Method: method, Contract: contract})
		if whyUndelivered(err) != incompatible || status.Code(err) != codes.FailedPrecondition {
			t.Errorf("contract %d returned %v", contract, err)
		}
	}
}

type silentWorker struct {
	linkpb.Link_ControlServer
	demands int
}

func (w *silentWorker) Send(response *linkpb.ControlResponse) error {
	if response.GetDemand() != nil {
		w.demands++
	}
	return nil
}

func TestExpiredRouteCannotTakeLateOffer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSession(t.Context(), workerPeer{}, 1, time.Now().Add(time.Second))
		defer s.end(nil)
		const kind = linkpb.Lane_LANE_CONTROL
		go func() {
			<-s.lanes[kind].demand
			time.Sleep(2 * time.Second)
			if err := s.offer(t.Context(), s.enrollment, kind, nil); err != nil {
				t.Errorf("release late offer: %v", err)
			}
		}()
		x, err := s.take(t.Context(), kind)
		if x != nil {
			x.release()
		}
		if whyUndelivered(err) != staleRoute {
			t.Fatalf("expired route returned %v", err)
		}
		synctest.Wait()
	})
}

func TestCanceledCallerLeavesIdleExchange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSession(t.Context(), workerPeer{}, 1, time.Now().Add(time.Hour))
		defer s.end(nil)
		const kind = linkpb.Lane_LANE_INTERACTIVE
		go func() { _ = s.offer(t.Context(), s.enrollment, kind, nil) }()
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if x, err := s.take(ctx, kind); x != nil || status.Code(err) != codes.Canceled || !Undelivered(err) {
			t.Fatalf("canceled caller took an exchange: %v", err)
		}
		x, err := s.take(t.Context(), kind)
		if err != nil {
			t.Fatalf("next caller lost the offer: %v", err)
		}
		x.release()
	})
}

func TestDemandDoesNotKeepSilentWorkerConnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newSession(t.Context(), workerPeer{}, 1, time.Now().Add(time.Hour))
		defer s.end(nil)
		worker := &silentWorker{}
		start := time.Now()
		go func() {
			for range 3 {
				time.Sleep(silenceLimit / 4)
				nudge(s.lanes[linkpb.Lane_LANE_INTERACTIVE].demand)
			}
		}()
		err := s.control(worker, nil)
		if worker.demands != 3 || status.Code(err) != codes.DeadlineExceeded || time.Since(start) != silenceLimit {
			t.Fatalf("sent %d demands, ended after %v with %v", worker.demands, time.Since(start), err)
		}
	})
}
