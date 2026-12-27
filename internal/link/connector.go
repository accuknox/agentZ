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
	"slices"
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
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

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

// Connector keeps a worker connected to the control plane. It forwards the
// runtime operations it was compiled with and holds no authority of its own.
type Connector struct {
	// Server is the host and port of the control plane.
	Server     string
	ServerID   spiffeid.ID
	Identity   Identity
	ClusterUID uuid.UUID
	Version    string
	Runtime    grpc.ClientConnInterface
	// Observer serves captured detail and the reports that index it.
	Observer grpc.ClientConnInterface

	// dialer replaces the network in tests, including any proxy.
	dialer    func(context.Context, string) (net.Conn, error)
	connected atomic.Bool
}

// Connected reports whether a session has been accepted and is still open.
func (c *Connector) Connected() bool { return c.connected.Load() }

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
		if code := status.Code(err); code == codes.PermissionDenied || code == codes.FailedPrecondition {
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
	authorize := tlsconfig.AuthorizeID(c.ServerID)
	creds := clientCredentials(c.Identity, func(id spiffeid.ID, chains [][]*x509.Certificate) error {
		if err := authorize(id, chains); err != nil {
			return err
		}
		conn.replica.Store(new(chains[0][0].NotAfter))
		return nil
	}, tlsconfig.WithTrace(tlsconfig.Trace{
		GotCertificate: func(got tlsconfig.GotCertificateInfo, _ any) {
			if got.Err == nil {
				conn.worker.Store(new(got.Cert.Leaf.NotAfter))
			}
		},
	}))
	server, options := c.Server, []grpc.DialOption{grpc.WithContextDialer(c.dialer)}
	if proxy := proxyFor(c.Server); proxy != "" && c.dialer == nil {
		// gRPC resolves and connects to the proxy, which resolves the gateway.
		server = "dns:///" + proxy
		options = []grpc.DialOption{grpc.WithContextDialer(connectThrough(c.Server)), grpc.WithAuthority(c.Server)}
	}
	var err error
	conn.ClientConn, err = grpc.NewClient(server, append(options,
		grpc.WithTransportCredentials(creds),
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
	if current := c.check(ctx, nil); ctx.Err() == nil && len(current.Features) > 0 {
		// The old session may still report newer capacity before it closes.
		current.Capacity = nil
		interactive.status = current
	}
	return conns
}

// session serves one generation. It closes the connections it is given and
// dials the missing ones. With errRenewing it returns the next session's.
func (c *Connector) session(ctx context.Context, id uuid.UUID, prepared []*connection) ([]*connection, error) {
	conns := make([]*connection, len(laneLimits))
	copy(conns, prepared)
	defer closeAll(conns)
	if err := c.open(conns); err != nil {
		return nil, err
	}

	group, ctx := errgroup.WithContext(ctx)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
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

	s := &workerSession{
		connector:  c,
		generation: welcome.Generation,
		control:    control,
		ctx:        ctx,
		group:      group,
	}
	// A replacement takes one round trip to arrive. Keep half of each
	// latency-sensitive lane ready while the other half handles calls.
	for kind, conn := range conns {
		s.lanes[kind].client = linkpb.NewLinkClient(conn)
		if linkpb.Lane(kind) != linkpb.Lane_LANE_BULK {
			s.lanes[kind].spare = laneLimits[kind] / 2
		}
	}
	slog.InfoContext(ctx, "connected to the control plane", slog.Int64("generation", s.generation))
	c.connected.Store(true)
	defer c.connected.Store(false)

	s.demand(linkpb.Lane_LANE_INTERACTIVE, 0)
	s.demand(linkpb.Lane_LANE_CONTROL, 0)
	group.Go(s.beat)
	group.Go(s.listen)
	group.Go(s.report)
	for range authorSlots {
		group.Go(s.authoring)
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
func (s *workerSession) admit(kind linkpb.Lane) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lanes[kind].idle--
	s.fill(kind)
	return !s.closed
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
	if !s.admit(kind) || errors.Is(err, io.EOF) {
		return nil
	}
	x := &exchange{frames: stream, release: cancel}
	s.connector.serve(ctx, x, first.GetCall())
	return nil
}

// serve forwards one call to the runtime and returns its outcome.
func (c *Connector) serve(ctx context.Context, x *exchange, call *linkpb.Call) {
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if call.GetTimeout() != nil {
		callCtx, cancel = context.WithTimeout(callCtx, call.Timeout.AsDuration())
		defer cancel()
	}
	upstream, err := c.forward(callCtx, call)
	received := make(chan struct{})
	go func() {
		defer close(received)
		// The control plane ends the stream to cancel the call.
		defer cancel()
		for {
			frame, err := x.Recv()
			if err != nil {
				return
			}
			if upstream == nil {
				continue
			}
			switch kind := frame.Kind.(type) {
			case *linkpb.Frame_Message:
				stalled := time.AfterFunc(stallLimit, cancel)
				// The response side reports why a send failed.
				_ = upstream.SendMsg(rawMessage(kind.Message))
				stalled.Stop()
			case *linkpb.Frame_HalfClose:
				_ = upstream.CloseSend()
			}
		}
	}()
	for err == nil {
		var message rawMessage
		if err = upstream.RecvMsg(&message); err != nil {
			break
		}
		if x.send(&linkpb.Frame{Kind: &linkpb.Frame_Message{Message: message}}) != nil {
			return
		}
	}
	if errors.Is(err, io.EOF) {
		err = nil
	}
	if x.send(endFrame(err)) != nil {
		return
	}
	// Leaving first would reset the stream and could drop the end frame.
	defer time.AfterFunc(stallLimit, x.release).Stop()
	<-received
}

func (c *Connector) forward(ctx context.Context, call *linkpb.Call) (grpc.ClientStream, error) {
	method := call.GetMethod()
	operation, ok := runtimepb.Lookup(method)
	if !ok {
		return nil, undelivered(codes.FailedPrecondition, incompatible, upgradeGuidance("this feature", true))
	}
	if operation.Contract != call.Contract {
		return nil, undelivered(
			codes.FailedPrecondition, incompatible,
			upgradeGuidance(runtimepb.Label(operation.Service), operation.Contract < call.Contract),
		)
	}
	target := c.Runtime
	if operation.Service == observations && c.Observer != nil {
		target = c.Observer
	}
	desc := &grpc.StreamDesc{ServerStreams: true, ClientStreams: true}
	return target.NewStream(ctx, desc, method, grpc.ForceCodecV2(rawCodec{}), grpc.MaxCallRecvMsgSize(MaxMessage))
}

// report sends the runtime's status when it changes, and often enough to keep
// its age bounded.
func (s *workerSession) report() error {
	var sent *runtimepb.Status
	var sentAt time.Time
	answered := time.Now()
	// The status in a Hello takes sequence 1.
	for sequence := int64(2); ; {
		current := s.connector.check(s.ctx, sent)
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

// check asks the runtime for its status. An unreachable runtime keeps the
// features it last reported, since a restart does not change its contracts.
func (c *Connector) check(ctx context.Context, last *runtimepb.Status) *runtimepb.Status {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	current, err := runtimepb.NewReadinessClient(c.Runtime).Check(ctx, &runtimepb.CheckRequest{})
	if err == nil {
		// The connector and runtime can roll out at different times.
		contracts := runtimepb.Contracts()
		current.Features = slices.DeleteFunc(current.Features, func(f *runtimepb.Feature) bool {
			return contracts[f.Name] != f.Contract
		})
		if c.Observer != nil {
			current.Features = append(current.Features, &runtimepb.Feature{Name: observations, Contract: contracts[observations]})
		}
		return current
	}
	slog.WarnContext(ctx, "check worker runtime", slog.Any("err", err))
	return &runtimepb.Status{
		Checks: []*runtimepb.Check{{
			Name:    "runtime",
			Message: "The worker runtime is not responding. Ask the cluster's administrator to check the installation.",
		}},
		Features:   last.GetFeatures(),
		ObservedAt: timestamppb.Now(),
	}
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

// rawMessage is an encoded protobuf message that the connector does not read.
type rawMessage []byte

type rawCodec struct{}

// Marshal passes an encoded message through.
func (rawCodec) Marshal(v any) (mem.BufferSlice, error) {
	return mem.BufferSlice{mem.SliceBuffer(v.(rawMessage))}, nil
}

// Unmarshal copies an encoded message out of the transport's buffers.
func (rawCodec) Unmarshal(data mem.BufferSlice, v any) error {
	*v.(*rawMessage) = data.Materialize()
	return nil
}

// Name keeps the content type of an ordinary protobuf call.
func (rawCodec) Name() string { return "proto" }

var _ encoding.CodecV2 = rawCodec{}
