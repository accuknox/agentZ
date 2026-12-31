package link

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/spiffetls/tlsconfig"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/accuknox/agentz/internal/link/linkpb"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

const (
	checkInterval = 15 * time.Second
	reportMaxAge  = 30 * time.Second
	checkTimeout  = 5 * time.Second
	// refusedRetry applies while only a person can fix the cause.
	refusedRetry = time.Minute
)

var reconnectBackoff = backoff.Config{
	BaseDelay:  500 * time.Millisecond,
	Multiplier: 1.6,
	Jitter:     0.2,
	MaxDelay:   15 * time.Second,
}

// Connector serves registered operations over an outbound control plane session.
type Connector struct {
	// Server is the host and port of the control plane.
	Server     string
	ServerID   spiffeid.ID
	Identity   Identity
	ClusterUID uuid.UUID
	Version    string
	Proxy      string
	Status     func(context.Context) *runtimepb.Status
	Authoring  *Authoring
	Observer   linkpb.ObservationReportsClient

	handlers map[string]func(grpc.ServerStream) error
	// dialer replaces the network in tests, including any proxy.
	dialer func(context.Context, string) (net.Conn, error)
}

// Run keeps one session open until ctx ends.
func (c *Connector) Run(ctx context.Context) {
	id := uuid.New()
	delay := reconnectBackoff.BaseDelay
	var next []*connection
	for {
		started := time.Now()
		var err error
		next, err = c.session(ctx, id, next)
		if time.Since(started) > silenceLimit {
			delay = reconnectBackoff.BaseDelay
		}
		// Even if ctx has ended, the next session must close its connections.
		if errors.Is(err, errRenewing) {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		wait := delay
		delay = min(time.Duration(float64(delay)*reconnectBackoff.Multiplier), reconnectBackoff.MaxDelay)
		code := status.Code(err)
		if code == codes.PermissionDenied || code == codes.FailedPrecondition {
			wait = refusedRetry
		}
		// Workers that lost the same gateway must not return together.
		wait = wait/2 + rand.N(wait)
		slog.WarnContext(ctx, "control plane session ended", slog.Any("err", err), slog.Duration("retry_in", wait))
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
	}
}

var errRenewing = errors.New("replacing the session before its certificate expires")

// connection carries one lane. The interactive one also carries Control, so its
// replica owns the session. The control one also carries Report, which keeps it
// in use. Each can reach a different replica.
type connection struct {
	*grpc.ClientConn
	// Expiries of the certificates in this connection's handshake. The worker's
	// identity can rotate right after it, but the gateway holds it to this one.
	replica, worker atomic.Pointer[time.Time]
	status          *runtimepb.Status // Sent with the Hello of a prepared session.
}

// ready waits for the handshakes to finish, and reports whether they did.
func (c *connection) ready(ctx context.Context) bool {
	for state := c.GetState(); state != connectivity.Ready; state = c.GetState() {
		// A connection that the server closed is idle.
		c.Connect()
		if !c.WaitForStateChange(ctx, state) {
			return false
		}
	}
	return true
}

func (c *Connector) dial() (*connection, error) {
	conn := &connection{}
	authorizeServer := tlsconfig.AuthorizeID(c.ServerID)
	authorize := func(id spiffeid.ID, chains [][]*x509.Certificate) error {
		if err := authorizeServer(id, chains); err != nil {
			return err
		}
		conn.replica.Store(new(chains[0][0].NotAfter))
		return nil
	}
	trace := tlsconfig.Trace{
		GotCertificate: func(got tlsconfig.GotCertificateInfo, _ any) {
			if got.Err == nil {
				conn.worker.Store(new(got.Cert.Leaf.NotAfter))
			}
		},
	}
	creds := clientCredentials(c.Identity, authorize, tlsconfig.WithTrace(trace))
	server, options := c.Server, []grpc.DialOption{grpc.WithContextDialer(c.dialer)}
	if c.Proxy != "" {
		// gRPC resolves and connects to the proxy, which resolves the gateway.
		server = "dns:///" + c.Proxy
		options = []grpc.DialOption{grpc.WithContextDialer(connectThrough(c.Server)), grpc.WithAuthority(c.Server)}
	}
	var err error
	conn.ClientConn, err = grpc.NewClient(server, append(
		options,
		grpc.WithTransportCredentials(creds),
		grpc.WithNoProxy(),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxFrame)),
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff:           reconnectBackoff,
			MinConnectTimeout: handshakeTimeout,
		}),
		grpc.WithMaxHeaderListSize(maxHeaders),
		// Only the interactive connection carries heartbeats. Pings find the others
		// dead, and keep a proxy from closing them as idle.
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:    heartbeatInterval,
			Timeout: silenceLimit - heartbeatInterval,
		}),
		grpc.WithInitialWindowSize(512<<10),
		grpc.WithInitialConnWindowSize(workerWindow),
		// Closes the bulk connection between transfers.
		grpc.WithIdleTimeout(time.Minute),
		grpc.WithDisableRetry(),
		grpc.WithDisableServiceConfig(),
	)...)
	return conn, err
}

// open dials the lanes that conns lacks. Bulk connects on its first transfer.
func (c *Connector) open(conns []*connection) error {
	for kind := range conns {
		if conns[kind] != nil {
			continue
		}
		conn, err := c.dial()
		if err != nil {
			return err
		}
		conns[kind] = conn
		if linkpb.Lane(kind) != linkpb.Lane_LANE_BULK {
			conn.Connect()
		}
	}
	return nil
}

func closeAll(conns []*connection) {
	for _, conn := range conns {
		if conn != nil {
			conn.Close()
		}
	}
}

// prepare opens the next session's connections together. It leaves out those
// that have not finished their handshakes within limit. If none is missing, it
// also checks the runtime, so that the session can take calls from its Hello.
func (c *Connector) prepare(ctx context.Context, limit time.Duration) []*connection {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	conns := make([]*connection, len(laneLimits))
	if err := c.open(conns); err != nil {
		closeAll(conns)
		return nil
	}
	for _, kind := range []linkpb.Lane{linkpb.Lane_LANE_INTERACTIVE, linkpb.Lane_LANE_CONTROL} {
		if !conns[kind].ready(ctx) {
			conns[kind].Close()
			conns[kind] = nil
		}
	}
	interactive := conns[linkpb.Lane_LANE_INTERACTIVE]
	if interactive == nil || conns[linkpb.Lane_LANE_CONTROL] == nil {
		return conns
	}
	// A check that ran out of time says nothing about the runtime.
	if current := c.check(ctx); ctx.Err() == nil && len(current.Features) > 0 {
		// The old session may still report newer capacity before it closes.
		current.Capacity = nil
		interactive.status = current
	}
	return conns
}

// session serves one generation. It closes the connections it is given and
// dials the missing ones. With errRenewing it returns the next session's.
func (c *Connector) session(parent context.Context, id uuid.UUID, prepared []*connection) ([]*connection, error) {
	conns := make([]*connection, len(laneLimits))
	copy(conns, prepared)
	defer closeAll(conns)
	if err := c.open(conns); err != nil {
		return nil, err
	}

	group, ctx := errgroup.WithContext(context.WithoutCancel(parent))
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	s := &workerSession{connector: c, ctx: ctx, group: group}
	// Keep the link alive for admitted calls during process shutdown. A lost
	// session still cancels every call immediately.
	stopDrain := context.AfterFunc(parent, func() {
		s.close()
		defer time.AfterFunc(10*time.Second, func() { cancel(parent.Err()) }).Stop()
		s.active.Wait()
		cancel(parent.Err())
	})
	defer stopDrain()
	opening := time.AfterFunc(handshakeTimeout, func() {
		cancel(status.Error(codes.DeadlineExceeded, "The control plane did not accept the session in time"))
	})
	defer opening.Stop()
	control, err := linkpb.NewLinkClient(conns[linkpb.Lane_LANE_INTERACTIVE]).Control(ctx)
	if err != nil {
		return nil, sessionError(ctx, err)
	}
	err = control.Send(&linkpb.ControlRequest{
		Kind: &linkpb.ControlRequest_Hello{
			Hello: &linkpb.Hello{
				ProtocolMin:   ProtocolMin,
				ProtocolMax:   ProtocolMax,
				WorkerVersion: c.Version,
				ConnectorId:   id.String(),
				ClusterUid:    c.ClusterUID.String(),
				Status:        conns[linkpb.Lane_LANE_INTERACTIVE].status,
			},
		},
	})
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, sessionError(ctx, err)
	}
	first, err := control.Recv()
	if err != nil {
		return nil, sessionError(ctx, err)
	}
	if refusal := first.GetIncompatible(); refusal != nil {
		return nil, status.Error(codes.FailedPrecondition, refusal.Guidance)
	}
	welcome := first.GetWelcome()
	if welcome == nil {
		return nil, status.Error(codes.Internal, "the control plane did not welcome the session")
	}
	if !conns[linkpb.Lane_LANE_CONTROL].ready(ctx) {
		return nil, sessionError(ctx, ctx.Err())
	}
	opening.Stop()

	// A stream keeps the certificates it opened with, so replace the session
	// while the current certificate can still be exchanged for a newer one.
	life := sessionLife(conns[linkpb.Lane_LANE_INTERACTIVE], conns[linkpb.Lane_LANE_CONTROL])

	s.generation, s.control = welcome.Generation, control
	// A replacement takes one round trip to arrive. Keep half of each
	// latency-sensitive lane ready while the other half handles calls.
	for kind, conn := range conns {
		s.lanes[kind].client = linkpb.NewLinkClient(conn)
		if linkpb.Lane(kind) != linkpb.Lane_LANE_BULK {
			s.lanes[kind].spare = laneLimits[kind] / 2
		}
	}
	slog.InfoContext(ctx, "connected to the control plane", slog.Int64("generation", s.generation))
	s.demand(linkpb.Lane_LANE_INTERACTIVE, 0)
	s.demand(linkpb.Lane_LANE_CONTROL, 0)
	group.Go(s.beat)
	group.Go(s.listen)
	group.Go(s.report)
	if c.Authoring != nil {
		for range authorSlots {
			group.Go(s.authoring)
		}
	}
	if c.Observer != nil {
		group.Go(s.observing)
	}
	group.Go(func() error {
		<-ctx.Done()
		// A command read after this point is dropped, so none is admitted for a
		// generation that a later session has replaced.
		s.close()
		return context.Cause(ctx)
	})
	var next []*connection
	select {
	case <-ctx.Done():
	case <-time.After(life):
		// Finish the slow handshakes while this session still serves calls. They
		// get less than half of the time its certificate has left.
		next = c.prepare(ctx, life/20)
		cancel(errRenewing)
	}
	err = sessionError(ctx, group.Wait())
	if !errors.Is(err, errRenewing) {
		closeAll(next)
		return nil, err
	}
	return next, err
}

// sessionError prefers the reason this side gave up over the canceled stream it left.
func sessionError(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}

func sessionLife(conns ...*connection) time.Duration {
	left := time.Duration(math.MaxInt64)
	for _, conn := range conns {
		left = min(left, time.Until(*conn.replica.Load()), time.Until(*conn.worker.Load()))
	}
	return time.Duration(float64(left) * (0.8 + 0.1*rand.Float64()))
}

type workerSession struct {
	connector  *Connector
	generation int64
	control    grpc.BidiStreamingClient[linkpb.ControlRequest, linkpb.ControlResponse]
	ctx        context.Context
	group      *errgroup.Group
	heard      atomic.Int64

	mu     sync.Mutex
	closed bool
	active sync.WaitGroup
	lanes  [len(laneLimits)]workerLane
}

type workerLane struct {
	client linkpb.LinkClient
	// spare exchanges stay open ahead of demand.
	spare int
	idle  int
	open  int
	// offered counts exchanges since the session began, up to the through
	// total the control plane last asked for.
	offered int64
	through int64
}

func (s *workerSession) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
}

func (s *workerSession) beat() error {
	s.heard.Store(time.Now().UnixNano())
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return context.Cause(s.ctx)
		case <-ticker.C:
		}
		if time.Since(time.Unix(0, s.heard.Load())) > silenceLimit {
			return status.Error(codes.DeadlineExceeded, "The control plane stopped answering heartbeats")
		}
		err := s.control.Send(&linkpb.ControlRequest{
			Kind: &linkpb.ControlRequest_Heartbeat{Heartbeat: &linkpb.Heartbeat{}},
		})
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
	}
}

func (s *workerSession) listen() error {
	for {
		response, err := s.control.Recv()
		if err != nil {
			return err
		}
		s.heard.Store(time.Now().UnixNano())
		demand := response.GetDemand()
		if demand != nil && demand.Lane >= 0 && int(demand.Lane) < len(laneLimits) {
			s.demand(demand.Lane, demand.Through)
		}
	}
}

func (s *workerSession) demand(kind linkpb.Lane, through int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lanes[kind].through = through
	s.fill(kind)
}

// fill opens the exchanges a lane is short of. The caller holds mu.
func (s *workerSession) fill(kind linkpb.Lane) {
	l := &s.lanes[kind]
	for !s.closed && l.open < laneLimits[kind] && (l.idle < l.spare || l.offered < l.through) {
		l.open++
		l.idle++
		l.offered++
		s.group.Go(func() error { return s.exchange(kind) })
	}
}

// admit reports whether a command that arrived on an idle exchange may run.
func (s *workerSession) admit(kind linkpb.Lane, call *linkpb.Call) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lanes[kind].idle--
	s.fill(kind)
	if s.closed || call == nil {
		return false
	}
	s.active.Add(1)
	return true
}

func (s *workerSession) exchange(kind linkpb.Lane) error {
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.lanes[kind].open--
		s.fill(kind)
	}()
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	stream, err := s.lanes[kind].client.Exchange(ctx)
	if err == nil {
		err = stream.Send(&linkpb.Frame{
			Kind: &linkpb.Frame_Ready{Ready: &linkpb.Ready{Generation: s.generation, Lane: kind}},
		})
	}
	var first *linkpb.Frame
	if err == nil || errors.Is(err, io.EOF) {
		first, err = stream.Recv()
	}
	if err != nil && !errors.Is(err, io.EOF) {
		s.mu.Lock()
		l := &s.lanes[kind]
		l.idle--
		l.offered--
		// The next demand retries. Reopening at once would spin.
		l.through = min(l.through, l.offered)
		// Losing an exchange in any other lane ends the session, so open no spares.
		s.closed = s.closed || kind != linkpb.Lane_LANE_BULK
		s.mu.Unlock()
		if kind == linkpb.Lane_LANE_BULK {
			slog.WarnContext(ctx, "bulk exchange failed", slog.Any("err", err))
			return nil
		}
		return sessionError(s.ctx, err)
	}
	// A caller can release a taken exchange before sending its command.
	// Clean EOF consumes that offer without ending the session.
	call := first.GetCall()
	if !s.admit(kind, call) {
		return nil
	}
	defer s.active.Done()
	x := &exchange{frames: stream, release: cancel}
	s.connector.serve(ctx, x, call)
	return nil
}

// report sends the runtime's status when it changes, and often enough to keep
// its age bounded.
func (s *workerSession) report() error {
	var sent *runtimepb.Status
	var sentAt time.Time
	answered := time.Now()
	// The status in a Hello takes sequence 1.
	for sequence := int64(2); ; {
		current := s.connector.check(s.ctx)
		wait := checkInterval
		if time.Since(sentAt) >= reportMaxAge || !sameStatus(current, sent) {
			ctx, cancel := context.WithTimeout(s.ctx, handshakeTimeout)
			_, err := s.lanes[linkpb.Lane_LANE_CONTROL].client.Report(ctx, &linkpb.ReportRequest{
				Generation: s.generation,
				Sequence:   sequence,
				Status:     current,
			})
			cancel()
			sequence++
			switch {
			case err == nil:
				sent, sentAt = current, time.Now()
				answered = sentAt
			case status.Code(err) == codes.FailedPrecondition:
				return status.Error(codes.Aborted, "the control plane no longer accepts this session")
			// Heartbeats use another connection, so only reports can find this one dead.
			case status.Code(err) == codes.DeadlineExceeded && time.Since(answered) > reportMaxAge+silenceLimit:
				return status.Error(codes.DeadlineExceeded, "The control plane stopped answering reports")
			default:
				slog.WarnContext(s.ctx, "report cluster status", slog.Any("err", err))
				wait = time.Second + rand.N(time.Second)
			}
		}
		select {
		case <-s.ctx.Done():
			return context.Cause(s.ctx)
		case <-time.After(wait):
		}
	}
}

func (c *Connector) check(ctx context.Context) *runtimepb.Status {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	return c.Status(ctx)
}

func sameStatus(a, b *runtimepb.Status) bool {
	if a == nil || b == nil {
		return a == b
	}
	a, b = proto.CloneOf(a), proto.CloneOf(b)
	for _, s := range []*runtimepb.Status{a, b} {
		s.ObservedAt = nil
		if s.Capacity != nil {
			s.Capacity.ObservedAt = nil
		}
	}
	return proto.Equal(a, b)
}
