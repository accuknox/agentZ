package link

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	"github.com/accuknox/agentz/internal/link/linkpb"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

const (
	routeTTL      = 45 * time.Second
	renewInterval = 15 * time.Second
	// writeLimit keeps a reconnect storm from taking every database connection.
	writeLimit = 8
)

// Queries is the part of the gateway database that records worker sessions.
type Queries interface {
	GatewayAdoptClusterConnection(context.Context, gatewaydb.GatewayAdoptClusterConnectionParams) (int64, error)
	GatewayRecordIncompatibleCluster(context.Context, gatewaydb.GatewayRecordIncompatibleClusterParams) error
	GatewayRenewClusterConnections(context.Context, gatewaydb.GatewayRenewClusterConnectionsParams) ([]gatewaydb.GatewayRenewClusterConnectionsRow, error)
	GatewayReleaseClusterConnection(context.Context, gatewaydb.GatewayReleaseClusterConnectionParams) error
	GatewayReportCluster(context.Context, gatewaydb.GatewayReportClusterParams) (bool, error)
	GatewayGetClusterRoute(context.Context, uuid.UUID) (gatewaydb.GatewayGetClusterRouteRow, error)
}

// GatewayConfig describes one control-plane replica.
type GatewayConfig struct {
	Author  AuthorHandler
	Observe ObserveHandler
	Queries Queries
	// RelayAddr is where the other replicas reach this one.
	RelayAddr string
	// Confirm checks a worker's enrollment before its session is adopted.
	Confirm func(ctx context.Context, worker spiffeid.ID, cluster uuid.UUID) error
	// Changed runs when a worker first reports in a session, and when its
	// readiness or features change.
	Changed func(ctx context.Context, installation uuid.UUID)
}

// Gateway accepts worker sessions and routes runtime calls to them.
type Gateway struct {
	linkpb.UnimplementedLinkServer
	cfg GatewayConfig
	// id tells this process apart from a later one at the same address.
	id     uuid.UUID
	writes chan struct{}
	// observing bounds telemetry apart from the writes that keep sessions alive.
	observing chan struct{}

	mu       sync.Mutex
	identity Identity
	sessions map[uuid.UUID]*session
	peers    map[peerKey]*grpc.ClientConn
}

type peerKey struct {
	addr string
	lane linkpb.Lane
}

// NewGateway returns a replica that reaches no cluster until Serve.
func NewGateway(cfg GatewayConfig) *Gateway {
	return &Gateway{
		cfg:       cfg,
		id:        uuid.New(),
		writes:    make(chan struct{}, writeLimit),
		observing: make(chan struct{}, observeLimit),
		sessions:  map[uuid.UUID]*session{},
		peers:     map[peerKey]*grpc.ClientConn{},
	}
}

// Serve accepts workers and other replicas until ctx ends, then releases every
// session so its worker can move to another replica.
func (g *Gateway) Serve(ctx context.Context, identity Identity, workers, replicas net.Listener) error {
	g.mu.Lock()
	g.identity = identity
	g.mu.Unlock()
	common := []grpc.ServerOption{
		grpc.MaxRecvMsgSize(maxFrame),
		grpc.MaxHeaderListSize(maxHeaders),
		grpc.ConnectionTimeout(handshakeTimeout),
		// Fixed windows turn off the estimator, which can grow a stream's buffer to 16 MiB.
		grpc.InitialWindowSize(512 << 10),
		// Sessions release their routes before the database closes.
		grpc.WaitForHandlers(true),
	}
	public := grpc.NewServer(append(common,
		grpc.Creds(serverCredentials(identity, authorizeWorker(identity))),
		grpc.InitialConnWindowSize(workerWindow),
		// Control, Report and two lanes, with room for replacements.
		grpc.MaxConcurrentStreams(28),
		grpc.KeepaliveParams(keepalive.ServerParameters{MaxConnectionIdle: 5 * time.Minute}),
		// The default refuses pings closer together than five minutes.
		grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: heartbeatInterval / 2}),
	)...)
	linkpb.RegisterLinkServer(public, g)
	private := grpc.NewServer(append(common,
		grpc.Creds(serverCredentials(identity, authorizeSelf(identity))),
		grpc.InitialConnWindowSize(4<<20),
	)...)
	linkpb.RegisterRelayServer(private, relay{gateway: g})

	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error { return public.Serve(workers) })
	group.Go(func() error { return private.Serve(replicas) })
	group.Go(func() error {
		g.renewUntil(ctx)
		return nil
	})
	group.Go(func() error {
		<-ctx.Done()
		for _, s := range g.current() {
			s.end(status.Error(codes.Unavailable, "This AgentZ gateway is shutting down"))
		}
		public.Stop()
		private.Stop()
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, peer := range g.peers {
			peer.Close()
		}
		clear(g.peers)
		g.identity = nil
		return nil
	})
	return group.Wait()
}

func (g *Gateway) current() []*session {
	g.mu.Lock()
	defer g.mu.Unlock()
	sessions := make([]*session, 0, len(g.sessions))
	for _, s := range g.sessions {
		sessions = append(sessions, s)
	}
	return sessions
}

func (g *Gateway) session(installation uuid.UUID, generation int64) *session {
	g.mu.Lock()
	defer g.mu.Unlock()
	if s := g.sessions[installation]; s != nil && s.generation == generation {
		return s
	}
	return nil
}

func (g *Gateway) register(s *session) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if previous := g.sessions[s.installation]; previous != nil {
		if previous.generation > s.generation {
			s.end(errReplaced)
			return
		}
		previous.end(errReplaced)
	}
	g.sessions[s.installation] = s
}

func (g *Gateway) unregister(s *session) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sessions[s.installation] == s {
		delete(g.sessions, s.installation)
	}
}

var errReplaced = status.Error(codes.Aborted, "This session is no longer current")

func (g *Gateway) renewUntil(ctx context.Context) {
	ticker := time.NewTicker(renewInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			g.renew(ctx, g.current())
		}
	}
}

// Recheck ends sessions this replica no longer has a claim to. Call it with an
// installation whose enrollment changed, or with none after missing changes.
func (g *Gateway) Recheck(ctx context.Context, installations ...uuid.UUID) {
	sessions := g.current()
	if len(installations) > 0 {
		sessions = sessions[:0]
		g.mu.Lock()
		for _, id := range installations {
			if s := g.sessions[id]; s != nil {
				sessions = append(sessions, s)
			}
		}
		g.mu.Unlock()
	}
	g.renew(ctx, sessions)
}

func (g *Gateway) renew(ctx context.Context, sessions []*session) {
	if len(sessions) == 0 {
		return
	}
	ids := make([]uuid.UUID, len(sessions))
	for i, s := range sessions {
		ids[i] = s.installation
	}
	// The claim is timed from before the query, so it never outlives the row.
	expires := time.Now().Add(routeTTL)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rows, err := g.cfg.Queries.GatewayRenewClusterConnections(ctx, gatewaydb.GatewayRenewClusterConnectionsParams{
		Ttl:             interval(routeTTL),
		GatewayID:       g.id,
		InstallationIds: ids,
	})
	if err != nil {
		slog.ErrorContext(ctx, "renew cluster connections", slog.Any("err", err))
		for _, s := range sessions {
			if !time.Now().Before(*s.expires.Load()) {
				s.end(status.Error(codes.Unavailable, "AgentZ could not renew this session"))
			}
		}
		return
	}
	renewed := make(map[uuid.UUID]int64, len(rows))
	for _, row := range rows {
		renewed[row.InstallationID] = row.Generation
	}
	for _, s := range sessions {
		if renewed[s.installation] == s.generation {
			s.expires.Store(&expires)
			continue
		}
		s.end(errReplaced)
	}
}

func interval(d time.Duration) pgtype.Interval {
	return pgtype.Interval{Microseconds: d.Microseconds(), Valid: true}
}

// write runs a session update, a few at a time.
func (g *Gateway) write(ctx context.Context, update func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	select {
	case g.writes <- struct{}{}:
		defer func() { <-g.writes }()
		return update(ctx)
	case <-ctx.Done():
		return status.Error(codes.ResourceExhausted, "AgentZ is handling too many reconnecting clusters")
	}
}

// Control runs one worker session.
func (g *Gateway) Control(stream linkpb.Link_ControlServer) error {
	ctx, cancel, worker, err := authenticated(stream.Context())
	if err != nil {
		return err
	}
	defer cancel()

	requests := make(chan *linkpb.ControlRequest)
	go func() {
		defer cancel()
		for {
			request, err := stream.Recv()
			if err != nil {
				return
			}
			select {
			case requests <- request:
			case <-ctx.Done():
				return
			}
		}
	}()
	opening := time.NewTimer(handshakeTimeout)
	defer opening.Stop()
	var hello *linkpb.Hello
	select {
	case request := <-requests:
		hello = request.GetHello()
	case <-opening.C:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	if hello == nil {
		return status.Error(codes.InvalidArgument, "The session did not start with a hello")
	}

	s, err := g.adopt(ctx, worker, hello)
	if err != nil {
		return err
	}
	if s == nil {
		return stream.Send(&linkpb.ControlResponse{
			Kind: &linkpb.ControlResponse_Incompatible{
				Incompatible: &linkpb.Incompatible{
					Guidance: ProtocolGuidance(int64(hello.ProtocolMin), int64(hello.ProtocolMax)),
				},
			},
		})
	}
	log := slog.With(slog.String("installation", s.installation.String()), slog.Int64("generation", s.generation))
	log.InfoContext(ctx, "cluster connected", slog.String("worker_version", hello.WorkerVersion))
	var reporting sync.WaitGroup
	defer reporting.Wait()
	defer func() {
		s.end(context.Cause(ctx))
		g.unregister(s)
		g.release(ctx, s)
		log.InfoContext(ctx, "cluster disconnected", slog.Any("cause", context.Cause(s.ctx)))
	}()

	err = stream.Send(&linkpb.ControlResponse{
		Kind: &linkpb.ControlResponse_Welcome{
			Welcome: &linkpb.Welcome{
				Protocol:   min(ProtocolMax, hello.ProtocolMax),
				Generation: s.generation,
			},
		},
	})
	if err == nil && hello.Status != nil {
		// Changed can be slow, and heartbeats and demand must not wait for it.
		reporting.Go(func() {
			// The worker's first Report repeats this, so a failure only delays calls.
			ctx, cancel := context.WithTimeout(s.ctx, handshakeTimeout)
			defer cancel()
			_ = g.report(ctx, worker, &linkpb.ReportRequest{
				Generation: s.generation,
				Sequence:   1,
				Status:     hello.Status,
			})
		})
	}
	if err == nil {
		err = s.control(stream, requests)
	}
	s.end(err)
	return err
}

func (s *session) control(stream linkpb.Link_ControlServer, requests <-chan *linkpb.ControlRequest) error {
	silence := time.NewTimer(silenceLimit)
	defer silence.Stop()
	var err error
	for err == nil {
		select {
		case <-requests:
			silence.Reset(silenceLimit)
			err = stream.Send(&linkpb.ControlResponse{
				Kind: &linkpb.ControlResponse_Heartbeat{Heartbeat: &linkpb.Heartbeat{}},
			})
		case <-s.lanes[linkpb.Lane_LANE_INTERACTIVE].demand:
			err = s.sendDemand(stream, linkpb.Lane_LANE_INTERACTIVE)
		case <-s.lanes[linkpb.Lane_LANE_BULK].demand:
			err = s.sendDemand(stream, linkpb.Lane_LANE_BULK)
		case <-s.lanes[linkpb.Lane_LANE_CONTROL].demand:
			err = s.sendDemand(stream, linkpb.Lane_LANE_CONTROL)
		case <-silence.C:
			err = status.Error(codes.DeadlineExceeded, "The worker stopped sending heartbeats")
		case <-s.ctx.Done():
			err = context.Cause(s.ctx)
		}
	}
	return err
}

func (s *session) sendDemand(stream linkpb.Link_ControlServer, kind linkpb.Lane) error {
	l := &s.lanes[kind]
	return stream.Send(&linkpb.ControlResponse{
		Kind: &linkpb.ControlResponse_Demand{
			Demand: &linkpb.Demand{
				Lane:    kind,
				Through: int64(l.waiting.Load()) + l.taken.Load(),
			},
		},
	})
}

// adopt claims the installation for this replica. It returns no session for a
// worker whose protocol this build cannot speak.
func (g *Gateway) adopt(ctx context.Context, worker workerPeer, hello *linkpb.Hello) (*session, error) {
	cluster, err := uuid.Parse(hello.ClusterUid)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "The hello has no cluster UID")
	}
	connector, err := uuid.Parse(hello.ConnectorId)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "The hello has no connector ID")
	}
	claim := gatewaydb.GatewayAdoptClusterConnectionParams{
		InstallationID: worker.installation,
		EnrollmentID:   worker.enrollment,
		ConnectorID:    connector,
		GatewayID:      g.id,
		GatewayAddr:    g.cfg.RelayAddr,
		WorkerVersion:  hello.WorkerVersion,
		ProtocolMin:    int64(hello.ProtocolMin),
		ProtocolMax:    int64(hello.ProtocolMax),
		Ttl:            interval(routeTTL),
	}
	var s *session
	err = g.write(ctx, func(writeCtx context.Context) error {
		if err := g.cfg.Confirm(writeCtx, worker.id, cluster); err != nil {
			return err
		}
		if ProtocolGuidance(claim.ProtocolMin, claim.ProtocolMax) != "" {
			return g.cfg.Queries.GatewayRecordIncompatibleCluster(writeCtx, gatewaydb.GatewayRecordIncompatibleClusterParams{
				InstallationID: claim.InstallationID,
				EnrollmentID:   claim.EnrollmentID,
				ConnectorID:    claim.ConnectorID,
				GatewayID:      claim.GatewayID,
				GatewayAddr:    claim.GatewayAddr,
				WorkerVersion:  claim.WorkerVersion,
				ProtocolMin:    claim.ProtocolMin,
				ProtocolMax:    claim.ProtocolMax,
			})
		}
		expires := time.Now().Add(routeTTL)
		generation, err := g.cfg.Queries.GatewayAdoptClusterConnection(writeCtx, claim)
		if errors.Is(err, pgx.ErrNoRows) {
			return status.Error(codes.AlreadyExists, "Another connector for this installation is still connected")
		}
		if err != nil {
			return err
		}
		s = newSession(ctx, worker, generation, expires)
		g.register(s)
		return nil
	})
	if err == nil {
		return s, nil
	}
	if _, ok := status.FromError(err); ok {
		return nil, err
	}
	slog.ErrorContext(ctx, "adopt cluster connection", slog.String("installation", worker.installation.String()), slog.Any("err", err))
	return nil, status.Error(codes.Unavailable, "AgentZ could not start the session")
}

// ProtocolGuidance says how to connect a worker that speaks these protocol
// versions, or returns "" when this build can speak one of them.
func ProtocolGuidance(workerMin, workerMax int64) string {
	switch {
	case workerMax < ProtocolMin:
		return upgradeGuidance("this connection", true)
	case workerMin > ProtocolMax:
		return upgradeGuidance("this connection", false)
	}
	return ""
}

func (g *Gateway) release(ctx context.Context, s *session) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	// A failed release only delays another connector until the route expires.
	err := g.cfg.Queries.GatewayReleaseClusterConnection(ctx, gatewaydb.GatewayReleaseClusterConnectionParams{
		InstallationID: s.installation,
		GatewayID:      g.id,
		Generation:     s.generation,
	})
	if err != nil {
		slog.WarnContext(ctx, "release cluster connection", slog.Any("err", err))
	}
}

// Report stores a worker's status on any replica.
func (g *Gateway) Report(ctx context.Context, request *linkpb.ReportRequest) (*linkpb.ReportResponse, error) {
	ctx, cancel, worker, err := authenticated(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	if request.Status == nil {
		return nil, status.Error(codes.InvalidArgument, "The report has no status")
	}
	if err := g.report(ctx, worker, request); err != nil {
		return nil, err
	}
	return &linkpb.ReportResponse{}, nil
}

func (g *Gateway) report(ctx context.Context, worker workerPeer, request *linkpb.ReportRequest) error {
	report := gatewaydb.GatewayReportClusterParams{
		InstallationID: worker.installation,
		EnrollmentID:   worker.enrollment,
		Generation:     request.Generation,
		Sequence:       request.Sequence,
		Ready:          Ready(request.Status),
	}
	var err error
	if request.Status.Capacity != nil {
		report.Capacity, err = protojson.Marshal(request.Status.Capacity)
		if err != nil {
			return status.Error(codes.InvalidArgument, err.Error())
		}
	}
	// Capacity has its own column, which outlives reports that lack it.
	stored := proto.CloneOf(request.Status)
	stored.Capacity = nil
	report.Status, err = protojson.Marshal(stored)
	if err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}

	var changed bool
	err = g.write(ctx, func(ctx context.Context) error {
		changed, err = g.cfg.Queries.GatewayReportCluster(ctx, report)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return status.Error(codes.FailedPrecondition, "This session is no longer current")
	}
	if err != nil {
		if _, ok := status.FromError(err); ok {
			return err
		}
		slog.ErrorContext(ctx, "store cluster report", slog.Any("err", err))
		return status.Error(codes.Unavailable, "AgentZ could not store the report")
	}
	if changed && g.cfg.Changed != nil {
		g.cfg.Changed(ctx, worker.installation)
	}
	return nil
}

// Ready reports whether every check in a status passed.
func Ready(s *runtimepb.Status) bool {
	for _, check := range s.Checks {
		if !check.Ready {
			return false
		}
	}
	return len(s.Checks) > 0
}

// Exchange lends a worker's stream to one caller.
func (g *Gateway) Exchange(stream grpc.BidiStreamingServer[linkpb.Frame, linkpb.Frame]) error {
	ctx, cancel, worker, err := authenticated(stream.Context())
	if err != nil {
		return err
	}
	defer cancel()
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	ready := first.GetReady()
	if ready == nil || int(ready.Lane) >= len(laneLimits) || ready.Lane < 0 {
		return status.Error(codes.InvalidArgument, "The exchange did not start with a valid offer")
	}
	if s := g.session(worker.installation, ready.Generation); s != nil {
		return s.offer(ctx, worker.enrollment, ready.Lane, stream)
	}

	// The bulk and control connections can reach a replica that does not own the session.
	route, err := g.route(ctx, worker.installation)
	if err != nil {
		return err
	}
	if route.GatewayID == g.id || route.Generation != ready.Generation {
		return errStaleRoute
	}
	x, err := g.dial(ctx, linkpb.RelayClient.Attach, route, &linkpb.Route{
		InstallationId: worker.installation.String(),
		EnrollmentId:   worker.enrollment.String(),
		Lane:           ready.Lane,
	})
	if err != nil {
		return err
	}
	// The owner can release an unused offer without sending a command.
	return splice(ctx, stream, x, nil)
}

func (g *Gateway) route(ctx context.Context, installation uuid.UUID) (gatewaydb.GatewayGetClusterRouteRow, error) {
	route, err := g.cfg.Queries.GatewayGetClusterRoute(ctx, installation)
	if errors.Is(err, pgx.ErrNoRows) {
		return route, errDisconnected
	}
	if ctx.Err() != nil {
		return route, errEnded(ctx)
	}
	if err != nil {
		slog.ErrorContext(ctx, "find cluster route", slog.Any("err", err))
		return route, undelivered(codes.Unavailable, notConnected, "The control plane could not find the connection to this cluster")
	}
	return route, nil
}

// open finds an exchange for one call, on this replica or on the owner.
func (g *Gateway) open(ctx context.Context, installation uuid.UUID, method runtimepb.Method) (*exchange, error) {
	route, err := g.route(ctx, installation)
	if err != nil {
		return nil, err
	}
	if route.Status == nil {
		return nil, undelivered(codes.Unavailable, notConnected, "This cluster has connected and is still starting")
	}
	reported, err := UnmarshalStatus(route.Status)
	if err != nil {
		return nil, undelivered(codes.Internal, notConnected, err.Error())
	}
	if len(reported.Features) == 0 {
		return nil, undelivered(
			codes.Unavailable, notConnected,
			"This cluster is connected, but the worker runtime is not responding. Try again shortly",
		)
	}
	if guidance := FeatureGuidance(method.Service, method.Contract, reported); guidance != "" {
		return nil, undelivered(codes.FailedPrecondition, incompatible, guidance)
	}

	kind := laneOf(method)
	if route.GatewayID == g.id {
		s := g.session(installation, route.Generation)
		if s == nil {
			return nil, errStaleRoute
		}
		return s.take(ctx, kind)
	}
	x, err := g.dial(ctx, linkpb.RelayClient.Call, route, &linkpb.Route{InstallationId: installation.String(), Lane: kind})
	if err != nil {
		return nil, err
	}
	// Nothing reaches the worker until the owner has an exchange for this call.
	frame, err := x.Recv()
	if err != nil || frame.GetReady() == nil {
		x.release()
		if Undelivered(err) {
			return nil, err
		}
		return nil, errStaleRoute
	}
	return x, nil
}

// UnmarshalStatus reads the status stored for a cluster.
func UnmarshalStatus(stored []byte) (*runtimepb.Status, error) {
	var s runtimepb.Status
	// A newer replica may have stored fields this one does not know.
	if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(stored, &s); err != nil {
		return nil, fmt.Errorf("read cluster status: %w", err)
	}
	return &s, nil
}

// FeatureGuidance says how to make a feature available, or returns "" when a
// worker with this status already supports the contract.
func FeatureGuidance(name string, contract uint32, s *runtimepb.Status) string {
	for _, feature := range s.Features {
		if feature.Name == name {
			if feature.Contract == contract {
				return ""
			}
			return upgradeGuidance(runtimepb.Label(name), feature.Contract < contract)
		}
	}
	return fmt.Sprintf(
		"This cluster doesn’t offer %s. Ask the cluster’s administrator to check its settings and version.",
		runtimepb.Label(name),
	)
}

type relayMethod func(linkpb.RelayClient, context.Context, ...grpc.CallOption) (grpc.BidiStreamingClient[linkpb.Frame, linkpb.Frame], error)

// dial opens a stream to the replica that owns a route.
func (g *Gateway) dial(ctx context.Context, method relayMethod, route gatewaydb.GatewayGetClusterRouteRow, target *linkpb.Route) (*exchange, error) {
	peer, err := g.peer(peerKey{addr: route.GatewayAddr, lane: target.Lane})
	if err != nil {
		return nil, undelivered(codes.Unavailable, notConnected, err.Error())
	}
	ctx, cancel := context.WithCancel(ctx)
	stream, err := method(linkpb.NewRelayClient(peer), ctx)
	if err == nil {
		target.GatewayId = route.GatewayID.String()
		target.Generation = route.Generation
		err = stream.Send(&linkpb.Frame{Kind: &linkpb.Frame_Route{Route: target}})
	}
	if err != nil {
		cancel()
		return nil, errStaleRoute
	}
	return &exchange{frames: stream, release: cancel}, nil
}

func (g *Gateway) peer(key peerKey) (*grpc.ClientConn, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if peer := g.peers[key]; peer != nil {
		return peer, nil
	}
	if g.identity == nil {
		return nil, errors.New("this AgentZ gateway has no identity yet")
	}
	peer, err := grpc.NewClient("passthrough:///"+key.addr,
		grpc.WithTransportCredentials(clientCredentials(g.identity, authorizeSelf(g.identity))),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxFrame)),
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff:           reconnectBackoff,
			MinConnectTimeout: 3 * time.Second,
		}),
		grpc.WithInitialWindowSize(512<<10),
		grpc.WithInitialConnWindowSize(4<<20),
		grpc.WithNoProxy(),
		grpc.WithDisableRetry(),
		grpc.WithDisableServiceConfig(),
	)
	if err == nil {
		g.peers[key] = peer
	}
	return peer, err
}

// relay serves the other replicas.
type relay struct {
	linkpb.UnimplementedRelayServer
	gateway *Gateway
}

// accept finds the session a replica was routed to. A recycled address or a
// superseded generation finds none.
func (r relay) accept(stream frames) (*session, *linkpb.Route, error) {
	frame, err := stream.Recv()
	if err != nil {
		return nil, nil, err
	}
	route := frame.GetRoute()
	installation, err := uuid.Parse(route.GetInstallationId())
	if err != nil || int(route.Lane) >= len(laneLimits) || route.Lane < 0 {
		return nil, nil, status.Error(codes.InvalidArgument, "The stream did not start with a valid route")
	}
	s := r.gateway.session(installation, route.Generation)
	if s == nil || route.GatewayId != r.gateway.id.String() {
		return nil, nil, errStaleRoute
	}
	return s, route, nil
}

// Call connects another replica's call to an exchange held here.
func (r relay) Call(stream grpc.BidiStreamingServer[linkpb.Frame, linkpb.Frame]) error {
	s, route, err := r.accept(stream)
	if err != nil {
		return err
	}
	x, err := s.take(stream.Context(), route.Lane)
	if err != nil {
		return err
	}
	if err := stream.Send(&linkpb.Frame{Kind: &linkpb.Frame_Ready{Ready: &linkpb.Ready{}}}); err != nil {
		x.release()
		return err
	}
	return splice(stream.Context(), stream, x, errLost)
}

// Attach offers this replica an exchange that a worker opened on another.
func (r relay) Attach(stream grpc.BidiStreamingServer[linkpb.Frame, linkpb.Frame]) error {
	s, route, err := r.accept(stream)
	if err != nil {
		return err
	}
	enrollment, err := uuid.Parse(route.EnrollmentId)
	if err != nil {
		return errStaleRoute
	}
	return s.offer(stream.Context(), enrollment, route.Lane, stream)
}
