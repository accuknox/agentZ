package observer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	observerdb "github.com/accuknox/agentz/internal/observer/db"
)

type shutdownStore struct {
	rows int
	err  error
}

func (s *shutdownStore) insertBatch(ctx context.Context, b *batch) error {
	s.err = ctx.Err()
	s.rows += len(b.apps)
	return s.err
}

func TestSinkDrainsAfterProducersStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		events := make(chan event)
		store := &shutdownStore{}
		sink := &sink{
			store:  store,
			stats:  &stats{},
			cfg:    Config{BatchSize: 500, FlushInterval: time.Hour},
			events: events,
		}
		done := make(chan struct{})
		go func() { defer close(done); sink.run(ctx) }()
		events <- event{app: &observerdb.InsertAppOperationParams{ClientID: "before-cancel"}}
		cancel()
		synctest.Wait()
		// An in-flight OTLP export may finish after the process receives SIGTERM.
		events <- event{app: &observerdb.InsertAppOperationParams{ClientID: "in-flight"}}
		close(events)
		<-done
		if store.err != nil || store.rows != 2 {
			t.Fatalf("shutdown lost accepted telemetry: rows=%d err=%v", store.rows, store.err)
		}
	})
}

type retryStore struct {
	attempts int
	rows     int
	cancel   context.CancelFunc
}

func (s *retryStore) insertBatch(_ context.Context, b *batch) error {
	s.attempts++
	if s.attempts == 1 {
		if s.cancel != nil {
			s.cancel()
		}
		return errors.New("temporary failure")
	}
	s.rows += len(b.apps)
	return nil
}

func TestSinkRetainsFailedBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, shutdown := range []bool{false, true} {
			ctx, cancel := context.WithCancel(t.Context())
			events := make(chan event, 2)
			events <- event{app: &observerdb.InsertAppOperationParams{ClientID: "first"}}
			events <- event{app: &observerdb.InsertAppOperationParams{ClientID: "buffered"}}
			close(events)
			store := &retryStore{}
			if shutdown {
				store.cancel = cancel
			}
			sink := &sink{
				store:  store,
				stats:  &stats{},
				cfg:    Config{BatchSize: 1, FlushInterval: time.Millisecond},
				events: events,
			}
			sink.run(ctx)
			cancel()
			if store.attempts != 3 || store.rows != 2 {
				t.Fatalf("shutdown=%v: accepted events lost after recovery: attempts=%d rows=%d", shutdown, store.attempts, store.rows)
			}
		}
	})
}

// recoveryStore models rollback, indexed statements and unindexed COPY errors.
type recoveryStore struct {
	seen        map[string]int
	attempts    int
	maxRows     int
	transient   bool
	interrupted bool
	code        string
}

func (s *recoveryStore) insertBatch(_ context.Context, b *batch) error {
	s.attempts++
	if s.maxRows > 0 && b.count() > s.maxRows {
		return fmt.Errorf("write batch: %w", context.DeadlineExceeded)
	}
	if s.code != "" && s.attempts == 1 {
		return &pgconn.PgError{Code: s.code}
	}
	if s.transient && len(s.seen) > 0 && !s.interrupted {
		s.interrupted = true
		return &pgconn.PgError{Code: "40001"}
	}
	for _, ev := range b.processes {
		if strings.HasPrefix(ev.Process, "bad") {
			return &pgconn.PgError{Code: "22021"}
		}
	}
	for i, ev := range b.apps {
		if strings.HasPrefix(ev.ClientID, "bad") {
			code := s.code
			if code == "" {
				code = "22P05"
			}
			return &recordError{
				error: &pgconn.PgError{Code: code},
				index: len(b.processes) + i,
				stage: "app operation",
			}
		}
	}
	for _, ev := range b.processes {
		s.seen[ev.Process]++
	}
	for _, ev := range b.apps {
		s.seen[ev.ClientID]++
	}
	return nil
}

func TestWriterSplitsAfterRepeatedTimeouts(t *testing.T) {
	store := &recoveryStore{seen: make(map[string]int), maxRows: 2}
	w := writer{store: store, stats: &stats{}}
	want := map[string]int{"a": 1, "b": 1, "c": 1, "d": 1, "e": 1}
	for id := range want {
		w.b.add(event{app: &observerdb.InsertAppOperationParams{ClientID: id}})
	}
	w.flush(t.Context())
	if !w.timedOut || w.b.count() != len(want) {
		t.Fatal("first timeout should retain the whole batch for retry")
	}
	for range 4 {
		w.flush(t.Context())
	}
	if w.count() != 0 || w.stats.discarded != 0 || !maps.Equal(store.seen, want) {
		t.Fatalf("pending=%d discarded=%d committed=%v", w.count(), w.stats.discarded, store.seen)
	}
}

type recoveryCase struct {
	name      string
	size      int
	allBad    bool
	copy      bool
	transient bool
	shutdown  bool
}

func TestSinkIsolatesRejectedEvents(t *testing.T) {
	cases := []recoveryCase{
		{name: "indexed mixed", size: 20},
		{name: "copy mixed", size: 20, copy: true},
		{name: "dense indexed", size: 500, allBad: true},
		{name: "dense copy", size: 500, allBad: true, copy: true},
		{name: "partial commit then retry", size: 20, transient: true},
		{name: "shutdown recovery", size: 20, shutdown: true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			events := make(chan event, tt.size+1)
			want := make(map[string]int)
			discarded := 0
			for i := range tt.size {
				id := fmt.Sprintf("good-%d", i)
				rejected := tt.allBad || i%3 == 0
				if rejected {
					id = fmt.Sprintf("bad-%d", i)
					discarded++
				}
				ev := event{app: &observerdb.InsertAppOperationParams{ClientID: id}}
				if tt.copy {
					ev = event{process: &observerdb.InsertProcessEventsParams{Process: id}}
				}
				events <- ev
				if rejected {
					continue
				}
				want[id] = 1
			}
			// A later event must still be consumed after the retained batch recovers.
			events <- event{app: &observerdb.InsertAppOperationParams{ClientID: "later"}}
			want["later"] = 1
			close(events)
			store := &recoveryStore{seen: make(map[string]int), transient: tt.transient}
			s := &sink{
				store:  store,
				stats:  &stats{},
				cfg:    Config{BatchSize: tt.size, FlushInterval: time.Millisecond},
				events: events,
			}
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tt.shutdown {
					cancel()
				}
				s.run(ctx)
			})
			if !maps.Equal(store.seen, want) {
				t.Fatalf("committed records = %v, want %v", store.seen, want)
			}
			if s.stats.discarded != uint64(discarded) || s.stats.pending != 0 {
				t.Fatalf("stats = %+v", s.stats.values())
			}
			if store.attempts > 2*tt.size+20 {
				t.Fatalf("dense rejection caused %d attempts", store.attempts)
			}
			if tt.transient && !store.interrupted {
				t.Fatal("transient failure was not exercised")
			}
		})
	}
}

func TestSinkRetriesSystemErrors(t *testing.T) {
	codes := []string{"40001", "2200H", "23505"}
	for _, code := range codes {
		t.Run(code, func(t *testing.T) {
			events := make(chan event, 1)
			events <- event{app: &observerdb.InsertAppOperationParams{ClientID: "good"}}
			close(events)
			store := &recoveryStore{seen: make(map[string]int), code: code}
			s := &sink{
				store:  store,
				stats:  &stats{},
				cfg:    Config{BatchSize: 1, FlushInterval: time.Millisecond},
				events: events,
			}
			synctest.Test(t, func(t *testing.T) { s.run(t.Context()) })
			if store.seen["good"] != 1 || s.stats.discarded != 0 || store.attempts != 2 {
				t.Fatalf("system error mishandled: attempts=%d stats=%+v", store.attempts, s.stats.values())
			}
		})
	}
}

// jsonbStore rejects payloads with NUL, as PostgreSQL JSONB does.
type jsonbStore struct {
	stored []observerdb.InsertAppOperationParams
}

func (s *jsonbStore) insertBatch(_ context.Context, b *batch) error {
	for i, op := range b.apps {
		payloads := [][]byte{op.InputMessages, op.OutputMessages, op.ToolArguments, op.ToolResult, op.ToolError}
		for _, payload := range payloads {
			if bytes.Contains(payload, []byte(`\u0000`)) {
				return &recordError{
					error: &pgconn.PgError{Code: "22P05"},
					index: i,
					stage: "app operation",
				}
			}
		}
	}
	s.stored = append(s.stored, b.apps...)
	return nil
}

func TestSinkKeepsOperationsWithUnstorablePayloads(t *testing.T) {
	upload := appSpanFixture(0)
	for _, attribute := range upload.Attributes {
		if attribute.Key == attrLLMInputMessages {
			attribute.Value.Value = &commonpb.AnyValue_StringValue{
				StringValue: "--b\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\nRIFF\x00\x00\r\n--b--\r\n",
			}
		}
	}
	events := make(chan event, 2)
	for _, span := range []*tracepb.Span{appSpanFixture(1), upload} {
		op, err := appOperationFromOTLPSpan(span)
		if err != nil {
			t.Fatal(err)
		}
		events <- event{app: &op}
	}
	close(events)
	store := &jsonbStore{}
	s := &sink{
		store:  store,
		stats:  &stats{},
		cfg:    Config{BatchSize: 2, FlushInterval: time.Hour},
		events: events,
	}
	s.run(t.Context())
	if len(store.stored) != 2 || s.stats.discarded != 0 {
		t.Fatalf("stored %d operations, discarded %d", len(store.stored), s.stats.discarded)
	}
	kept, stripped := store.stored[0], store.stored[1]
	if !hasPayloadValue(kept.InputMessages) || !hasPayloadValue(kept.OutputMessages) {
		t.Fatal("a storable operation lost its payloads")
	}
	if hasPayloadValue(stripped.InputMessages) || hasPayloadValue(stripped.OutputMessages) {
		t.Fatal("unstorable payloads were retained")
	}
	if stripped.GrantID != "telemetry-test-grant" || !stripped.InputTokens.Valid || !stripped.CostUsd.Valid {
		t.Fatalf("operation identity or usage lost: %+v", stripped)
	}
}

type activeAgents struct {
	observerdb.Querier
	rows []observerdb.LockActiveAgentsRow
}

func (a activeAgents) LockActiveAgents(context.Context, observerdb.LockActiveAgentsParams) ([]observerdb.LockActiveAgentsRow, error) {
	return a.rows, nil
}

func TestBatchRejectsStaleAgentTelemetry(t *testing.T) {
	now := time.Now()
	earlier := now.Add(-time.Hour)
	q := activeAgents{
		rows: []observerdb.LockActiveAgentsRow{
			{TenantNamespace: "ns", AgentName: "agent", KubernetesUid: "new", CreatedAt: now},
			{TenantNamespace: "other", AgentName: "agent", CreatedAt: earlier},
		},
	}
	b := batch{
		processes: []observerdb.InsertProcessEventsParams{
			{TenantNamespace: "ns", AgentName: "agent", EventTime: earlier},
			{TenantNamespace: "other", AgentName: "agent", EventTime: earlier},
		},
		files: []observerdb.InsertFileEventsParams{
			{TenantNamespace: "ns", AgentName: "deleting", EventTime: now},
		},
		networks: []observerdb.InsertNetworkEventsParams{
			{TenantNamespace: "ns", AgentName: "agent", EventTime: now},
		},
	}
	trace := func(namespace, uid, service string, at time.Time) traceSpanEvent {
		t.Helper()
		span := &tracepb.Span{
			TraceId:           make([]byte, 16),
			SpanId:            make([]byte, 8),
			StartTimeUnixNano: uint64(at.UnixNano()),
			Attributes: []*commonpb.KeyValue{
				stringAttr(attrAgentZAgentName, "agent"),
				stringAttr(attrSessionID, "session"),
				stringAttr(attrAgentZAgentUID, "new"),
			},
		}
		attrs := []*commonpb.KeyValue{
			stringAttr(attrAgentZTenantNamespace, namespace),
			stringAttr("service.name", service),
			stringAttr(attrAgentZAgentUID, uid),
		}
		ev, err := traceEventFromOTLPSpan(span, attrsMap(attrs))
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	b.traces = []traceSpanEvent{
		trace("ns", "old", "opencode", now),
		trace("ns", "", "opencode", now),
		trace("ns", "new", "opencode", now),
		trace("other", "", "opencode", now),
		trace("ns", "", "agentz-mcp-gateway", now),
		trace("ns", "", "agentz-mcp-gateway", earlier),
	}
	if err := b.filterAgentEvents(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	if len(b.processes) != 1 || b.processes[0].TenantNamespace != "other" || len(b.files) != 0 || len(b.networks) != 1 {
		t.Fatal("event attributed to the wrong agent generation")
	}
	if len(b.traces) != 3 || b.traces[0].agentUID != "new" || b.traces[1].span.TenantNamespace != "other" || !b.traces[2].mcpGateway {
		t.Fatal("expected current native span, legacy agent span and current gateway span")
	}
}
