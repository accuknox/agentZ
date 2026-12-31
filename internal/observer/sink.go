package observer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type store interface {
	insertBatch(ctx context.Context, b *batch) error
}

type stats struct {
	received   uint64
	filtered   uint64
	flushed    uint64
	failed     uint64
	discarded  uint64
	pending    uint64
	lastCommit int64
}

// values returns the current absolute counters.
func (s *stats) values() stats {
	return stats{
		received:   atomic.LoadUint64(&s.received),
		filtered:   atomic.LoadUint64(&s.filtered),
		flushed:    atomic.LoadUint64(&s.flushed),
		failed:     atomic.LoadUint64(&s.failed),
		discarded:  atomic.LoadUint64(&s.discarded),
		pending:    atomic.LoadUint64(&s.pending),
		lastCommit: atomic.LoadInt64(&s.lastCommit),
	}
}

// writer stores a batch, setting aside the records that PostgreSQL refuses.
type writer struct {
	store    store
	stats    *stats
	b        batch
	pending  []batch
	timedOut bool
}

func (w *writer) count() int {
	n := w.b.count()
	for _, part := range w.pending {
		n += part.count()
	}
	return n
}

// flush returns early, keeping what it has not stored, when a retry could succeed.
func (w *writer) flush(ctx context.Context) {
	failures, discarded := 0, 0
	defer func() {
		if discarded > 10 {
			slog.WarnContext(
				ctx,
				"discarded invalid telemetry records",
				"discarded", discarded,
				"unlogged", discarded-10,
			)
		}
	}()
	for ctx.Err() == nil {
		if w.b.count() == 0 {
			if len(w.pending) == 0 {
				return
			}
			w.b = w.pending[len(w.pending)-1]
			w.pending[len(w.pending)-1] = batch{}
			w.pending = w.pending[:len(w.pending)-1]
		}
		before := w.b.count()
		err := w.store.insertBatch(ctx, &w.b)
		previousTimeout := w.timedOut
		w.timedOut = w.b.count() > 0 && errors.Is(err, context.DeadlineExceeded)
		if filtered := before - w.b.count(); filtered > 0 {
			atomic.AddUint64(&w.stats.filtered, uint64(filtered))
		}
		if err == nil {
			// Split batches share backing arrays. Release committed payloads without
			// touching their uncommitted siblings. The healthy path needs no scan.
			if len(w.pending) > 0 {
				w.b.release()
			}
			w.b = batch{}
			atomic.AddUint64(&w.stats.flushed, 1)
			atomic.StoreInt64(&w.stats.lastCommit, time.Now().UnixNano())
			continue
		}
		atomic.AddUint64(&w.stats.failed, 1)
		if w.timedOut && previousTimeout && w.b.count() > 1 {
			slog.WarnContext(ctx, "split observer batch after repeated timeouts", "rows", w.b.count())
			w.split()
			w.timedOut = false
			return
		}
		var pg *pgconn.PgError
		permanent := false
		if errors.As(err, &pg) {
			switch pg.Code {
			case "22P05", "22021", "22P02", "22003", "22001", "22007", "22008", "23502", "23503", "23514":
				permanent = true
			}
		}
		if !permanent {
			if pg != nil {
				slog.ErrorContext(ctx, "flush observer batch", "sqlstate", pg.Code)
				return
			}
			slog.ErrorContext(ctx, "flush observer batch", slog.Any("error", err))
			return
		}
		failures++
		var bad batch
		var record *recordError
		indexed := errors.As(err, &record)
		switch {
		case w.b.count() == 1:
			bad, w.b = w.b, batch{}
		case indexed && failures == 1:
			var tail batch
			w.b, tail = w.b.split(record.index)
			bad, tail = tail.split(1)
			if tail.count() > 0 {
				w.pending = append(w.pending, tail)
			}
		default:
			// COPY has no row index. Subdivision also prevents dense
			// failures from repeatedly serializing an almost-full batch.
			w.split()
			continue
		}
		// A payload PostgreSQL cannot store, such as JSON with NUL, must not
		// cost the operation its identity and usage. Retry it once without.
		if len(bad.apps) == 1 {
			app := &bad.apps[0]
			payloads := []*[]byte{
				&app.InputMessages,
				&app.OutputMessages,
				&app.ToolArguments,
				&app.ToolResult,
				&app.ToolError,
			}
			stripped := false
			for _, payload := range payloads {
				if hasPayloadValue(*payload) {
					stripped = true
				}
				*payload = []byte(null)
			}
			if stripped {
				slog.WarnContext(ctx, "drop unstorable app operation payloads", "sqlstate", pg.Code,
					"trace_id", fmt.Sprintf("%x", app.TraceID), "span_id", fmt.Sprintf("%x", app.SpanID))
				w.pending = append(w.pending, bad)
				continue
			}
		}
		discarded++
		atomic.AddUint64(&w.stats.discarded, 1)
		if discarded <= 10 {
			attrs := []any{
				"sqlstate", pg.Code,
				"table", pg.TableName,
				"column", pg.ColumnName,
				"constraint", pg.ConstraintName,
			}
			if indexed {
				attrs = append(attrs, "stage", record.stage)
			}
			switch {
			case len(bad.traces) > 0:
				ev := bad.traces[0].span
				attrs = append(
					attrs,
					"kind", "trace",
					"namespace", ev.TenantNamespace,
					"agent", ev.AgentName,
					"trace_id", fmt.Sprintf("%x", ev.TraceID),
					"span_id", fmt.Sprintf("%x", ev.SpanID),
				)
			case len(bad.apps) > 0:
				ev := bad.apps[0]
				attrs = append(
					attrs,
					"kind", "app",
					"organization", ev.OrganizationID,
					"workspace", ev.WorkspaceID,
					"client", ev.ClientID,
					"trace_id", fmt.Sprintf("%x", ev.TraceID),
					"span_id", fmt.Sprintf("%x", ev.SpanID),
				)
			case len(bad.processes) > 0:
				ev := bad.processes[0]
				attrs = append(
					attrs,
					"kind", "process",
					"namespace", ev.TenantNamespace,
					"agent", ev.AgentName,
					"time", ev.EventTime,
				)
			case len(bad.files) > 0:
				ev := bad.files[0]
				attrs = append(
					attrs,
					"kind", "file",
					"namespace", ev.TenantNamespace,
					"agent", ev.AgentName,
					"time", ev.EventTime,
				)
			case len(bad.networks) > 0:
				ev := bad.networks[0]
				attrs = append(
					attrs,
					"kind", "network",
					"namespace", ev.TenantNamespace,
					"agent", ev.AgentName,
					"time", ev.EventTime,
				)
			case len(bad.guardrails) > 0:
				ev := bad.guardrails[0]
				attrs = append(
					attrs,
					"kind", "guardrail",
					"namespace", ev.namespace,
					"trace_id", fmt.Sprintf("%x", ev.row.TraceID),
					"span_id", fmt.Sprintf("%x", ev.row.SpanID),
				)
			}
			// PostgreSQL Detail/Where/Message can contain captured content.
			slog.WarnContext(ctx, "discard invalid telemetry record", attrs...)
		}
		bad.release()
	}
}

func (w *writer) split() {
	var tail batch
	w.b, tail = w.b.split(w.b.count() / 2)
	w.pending = append(w.pending, tail)
}

type sink struct {
	store  store
	stats  *stats
	cfg    Config
	events <-chan event
}

func (s *sink) run(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.FlushInterval)
	defer ticker.Stop()

	w := writer{store: s.store, stats: s.stats}
	writeCtx := context.WithoutCancel(ctx)
	var stop context.CancelFunc
	flush := func() {
		if w.count() == 0 {
			return
		}
		attempt, cancel := context.WithTimeout(writeCtx, 10*time.Second)
		defer cancel()
		w.flush(attempt)
		atomic.StoreUint64(&s.stats.pending, uint64(w.count()))
	}

	shutdown := ctx.Done()
	closed := false
	for {
		if stop == nil && (closed || ctx.Err() != nil) {
			// Recover the retained batch and consume accepted events under one
			// shutdown budget. Producers may still be completing an export.
			writeCtx, stop = context.WithTimeout(writeCtx, 10*time.Second)
			defer stop()
			shutdown = nil
			ticker.Reset(250 * time.Millisecond)
			flush()
		}
		if writeCtx.Err() != nil || closed && w.count() == 0 {
			return
		}
		// Backpressure bounds a retained failed batch until the next attempt.
		events := s.events
		if closed || w.timedOut || len(w.pending) > 0 || w.b.count() >= s.cfg.BatchSize {
			events = nil
		}
		select {
		case <-shutdown:
			continue
		case <-writeCtx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				closed = true
				continue
			}
			w.b.add(ev)
			if w.b.count() >= s.cfg.BatchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}
