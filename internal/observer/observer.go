package observer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	observerpb "github.com/cilium/cilium/api/v1/observer"
	"github.com/jackc/pgx/v5/pgxpool"
	pb "github.com/kubearmor/KubeArmor/protobuf"
	tracev1 "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	observerdb "github.com/accuknox/agentz/internal/observer/db"
)

// Config describes how the observer consumes telemetry.
type Config struct {
	// A customer cluster may run without either relay.
	KubeArmorRelayAddr      string
	HubbleRelayAddr         string
	OTLPTraceGRPCAddr       string
	OTLPAppGRPCAddr         string
	OTLPTraceMaxMessageSize int
	BatchSize               int
	FlushInterval           time.Duration
}

// Validate reports invalid observer configuration before any side effects.
func (c Config) Validate() error {
	if c.OTLPTraceGRPCAddr == "" {
		return errors.New("otlp trace grpc address must not be empty")
	}
	if c.OTLPAppGRPCAddr == "" || c.OTLPAppGRPCAddr == c.OTLPTraceGRPCAddr {
		return errors.New("app OTLP listener must have a separate address")
	}
	if c.OTLPTraceMaxMessageSize < 0 {
		return errors.New("otlp trace max message size must not be negative")
	}
	if c.BatchSize <= 0 {
		return errors.New("batch size must be greater than zero")
	}
	if c.FlushInterval <= 0 {
		return errors.New("flush interval must be greater than zero")
	}
	return nil
}

// Serve writes telemetry to PostgreSQL and blocks until context cancellation or
// failure.
func Serve(ctx context.Context, postgresDSN string, cfg Config) error {
	if postgresDSN == "" {
		return errors.New("postgres dsn must not be empty")
	}
	if cfg.KubeArmorRelayAddr == "" || cfg.HubbleRelayAddr == "" {
		return errors.New("kubearmor and hubble relay addresses must not be empty")
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("validate config: %w", err)
	}

	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, postgresDSN)
	if err != nil {
		return fmt.Errorf("create postgres pool: %w", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping postgres: %w", err)
	}

	var wg sync.WaitGroup
	defer wg.Wait()
	defer stop()
	wg.Go(func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		queries := observerdb.New(pool)
		for {
			_, err := queries.DeleteExpiredGuardrailEvents(ctx)
			if err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "delete expired guardrail events", slog.Any("error", err))
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
	return collect(ctx, cfg, &dbStore{db: pool}, nil)
}

// exportFunc stores an OTLP request and returns how many spans it rejected.
type exportFunc func(ctx context.Context, req *tracev1.ExportTraceServiceRequest, app bool) (int, error)

// collect feeds telemetry to st until ctx ends. With export, OTLP requests are
// answered once it returns. Otherwise they join the samples queued for st.
func collect(ctx context.Context, cfg Config, st store, export exportFunc) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// Only the relays report pods that must be matched to agents.
	var res *resolver
	if cfg.KubeArmorRelayAddr != "" || cfg.HubbleRelayAddr != "" {
		var err error
		if res, err = newResolver(); err != nil {
			return fmt.Errorf("create resolver: %w", err)
		}
	}

	evCh := make(chan event, cfg.BatchSize*4)
	stats := &stats{}
	sink := &sink{store: st, stats: stats, cfg: cfg, events: evCh}
	if export == nil {
		export = func(ctx context.Context, req *tracev1.ExportTraceServiceRequest, app bool) (int, error) {
			events, rejected := traceEventsFromOTLPRequest(req, app)
			for _, ev := range events {
				if err := sendEvent(ctx, evCh, ev); err != nil {
					return 0, err
				}
			}
			atomic.AddUint64(&stats.received, uint64(len(events)))
			return rejected, nil
		}
	}

	var wg sync.WaitGroup
	sinkDone := make(chan struct{})
	go func() {
		defer close(sinkDone)
		sink.run(ctx)
	}()
	if cfg.KubeArmorRelayAddr != "" {
		wg.Go(func() {
			retryStream(ctx, "kubearmor relay stream failed", []any{slog.String("mode", "logs")}, func() error {
				return consumeKubeArmorStream(ctx, cfg, res, evCh, stats, "logs", pb.LogServiceClient.WatchLogs, kubeArmorLogEvent)
			})
		})
		wg.Go(func() {
			retryStream(ctx, "kubearmor relay stream failed", []any{slog.String("mode", "alerts")}, func() error {
				return consumeKubeArmorStream(ctx, cfg, res, evCh, stats, "alerts", pb.LogServiceClient.WatchAlerts, kubeArmorAlertEvent)
			})
		})
	}
	if cfg.HubbleRelayAddr != "" {
		wg.Go(func() {
			retryStream(ctx, "hubble relay stream failed", nil, func() error {
				return consumeHubbleStream(ctx, cfg, res, evCh, stats)
			})
		})
	}
	receivers := []*traceReceiver{
		{addr: cfg.OTLPTraceGRPCAddr, export: export, stats: stats},
		{addr: cfg.OTLPAppGRPCAddr, app: true, export: export, stats: stats},
	}
	for _, receiver := range receivers {
		wg.Go(func() {
			if err := receiver.run(ctx, cfg); err != nil {
				cancel(err)
			}
		})
	}
	wg.Go(func() {
		logStats(ctx, stats)
	})

	<-ctx.Done()
	wg.Wait()
	close(evCh)
	<-sinkDone
	if err := context.Cause(ctx); !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func retryStream(ctx context.Context, msg string, attrs []any, consume func() error) {
	backoff := time.Second
	for ctx.Err() == nil {
		err := consume()
		if err == nil || ctx.Err() != nil {
			return
		}

		slog.ErrorContext(ctx, msg, append(attrs, slog.Any("error", err))...)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

type kubeArmorWatch[M any] func(pb.LogServiceClient, context.Context, *pb.RequestMessage, ...grpc.CallOption) (grpc.ServerStreamingClient[M], error)

// kubeArmorMessage is a pointer to a KubeArmor stream message M.
type kubeArmorMessage[M any] interface {
	*M
	kubeArmorRecord
}

func consumeKubeArmorStream[M any, P kubeArmorMessage[M]](ctx context.Context, cfg Config, r *resolver, out chan<- event, s *stats, mode string, watch kubeArmorWatch[M], toEvent func(P, string) (event, bool)) error {
	conn, client, err := newKubeArmorRelayClient(ctx, cfg.KubeArmorRelayAddr)
	if err != nil {
		return err
	}
	defer conn.Close()

	stream, err := watch(client, ctx, &pb.RequestMessage{Filter: "all"})
	if err != nil {
		return err
	}
	slog.InfoContext(ctx, "connected to KubeArmor "+mode+" stream")
	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		item := P(msg)
		atomic.AddUint64(&s.received, 1)
		agentName, ok := r.resolve(
			ctx,
			item.GetNamespaceName(),
			parseLabels(item.GetLabels()),
			item.GetOwner().GetName(),
			item.GetPodName(),
		)
		var ev event
		if ok {
			ev, ok = toEvent(item, agentName)
		}
		if !ok {
			atomic.AddUint64(&s.filtered, 1)
			continue
		}
		if err := sendEvent(ctx, out, ev); err != nil {
			return err
		}
	}
}

func sendEvent(ctx context.Context, out chan<- event, ev event) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case out <- ev:
		return nil
	}
}

func newKubeArmorRelayClient(ctx context.Context, addr string) (*grpc.ClientConn, pb.LogServiceClient, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, nil, fmt.Errorf("dial kubearmor relay %s: %w", addr, err)
	}

	client := pb.NewLogServiceClient(conn)
	nonce := int32(time.Now().UnixNano())
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	reply, err := client.HealthCheck(checkCtx, &pb.NonceMessage{Nonce: nonce})
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("kubearmor relay healthcheck: %w", err)
	}
	if reply.GetRetval() != nonce {
		_ = conn.Close()
		return nil, nil, errors.New("kubearmor relay healthcheck nonce mismatch")
	}
	return conn, client, nil
}

func newHubbleRelayClient(ctx context.Context, addr string) (*grpc.ClientConn, observerpb.ObserverClient, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, nil, fmt.Errorf("dial hubble relay %s: %w", addr, err)
	}

	client := observerpb.NewObserverClient(conn)
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err = client.ServerStatus(checkCtx, &observerpb.ServerStatusRequest{})
	if err != nil {
		_ = conn.Close()
		return nil, nil, fmt.Errorf("hubble relay status: %w", err)
	}
	return conn, client, nil
}

func consumeHubbleStream(ctx context.Context, cfg Config, r *resolver, out chan<- event, s *stats) error {
	conn, client, err := newHubbleRelayClient(ctx, cfg.HubbleRelayAddr)
	if err != nil {
		return err
	}
	defer conn.Close()

	// Limit fields to those read by hubbleFlowEvent. Filtering out whole
	// flows would slow the relay's sorting buffer on quiet clusters.
	stream, err := client.GetFlows(ctx, &observerpb.GetFlowsRequest{
		Follow: true,
		FieldMask: &fieldmaskpb.FieldMask{
			Paths: []string{
				"time", "verdict", "IP", "l4", "source", "destination_names", "l7", "traffic_direction", "is_reply",
			},
		},
	})
	if err != nil {
		return fmt.Errorf("get hubble flows: %w", err)
	}
	slog.InfoContext(ctx, "connected to Hubble relay stream")

	cache := &dnsCache{items: map[dnsCacheKey]dnsCacheEntry{}}
	for {
		item, err := stream.Recv()
		if err != nil {
			return err
		}
		if item.GetFlow() == nil {
			continue
		}
		atomic.AddUint64(&s.received, 1)
		ev, ok := hubbleFlowEvent(ctx, item.GetFlow(), r, cache)
		if !ok {
			atomic.AddUint64(&s.filtered, 1)
			continue
		}
		if err := sendEvent(ctx, out, ev); err != nil {
			return err
		}
	}
}

func logStats(ctx context.Context, s *stats) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			vals := s.values()
			slog.InfoContext(
				ctx,
				"observer stats",
				slog.Uint64("received", vals.received),
				slog.Uint64("filtered", vals.filtered),
				slog.Uint64("flushed", vals.flushed),
				slog.Uint64("failed", vals.failed),
				slog.Uint64("discarded", vals.discarded),
				slog.Uint64("pending", vals.pending),
				slog.Int64("last_commit_unix_nano", vals.lastCommit),
			)
		}
	}
}
