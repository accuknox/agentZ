package link

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/link/linkpb"
)

const (
	maxWaiting = 64
	// waitLimit covers a burst that needs the worker to open more exchanges.
	waitLimit = 10 * time.Second
)

// session is a worker's connection to this replica.
type session struct {
	installation uuid.UUID
	enrollment   uuid.UUID
	generation   int64
	ctx          context.Context
	end          context.CancelCauseFunc
	// expires is when this replica's claim lapses unless PostgreSQL renews it.
	expires atomic.Pointer[time.Time]
	lanes   [len(laneLimits)]lane
}

type lane struct {
	offers  chan *exchange
	open    atomic.Int32
	waiting atomic.Int32
	taken   atomic.Int64
	demand  chan struct{}
}

func newSession(ctx context.Context, worker workerPeer, generation int64, expires time.Time) *session {
	s := &session{
		installation: worker.installation,
		enrollment:   worker.enrollment,
		generation:   generation,
	}
	s.ctx, s.end = context.WithCancelCause(ctx)
	s.expires.Store(&expires)
	for i := range s.lanes {
		s.lanes[i].offers = make(chan *exchange)
		s.lanes[i].demand = make(chan struct{}, 1)
	}
	return s
}

// offer lends stream to one caller and returns when the caller is done with it.
func (s *session) offer(ctx context.Context, enrollment uuid.UUID, kind linkpb.Lane, stream frames) error {
	if enrollment != s.enrollment {
		return errStaleRoute
	}
	l := &s.lanes[kind]
	defer l.open.Add(-1)
	if int(l.open.Add(1)) > laneLimits[kind] {
		return status.Error(codes.ResourceExhausted, "The session has too many exchanges")
	}
	done := make(chan struct{})
	x := &exchange{frames: stream, release: sync.OnceFunc(func() { close(done) })}
	select {
	case l.offers <- x:
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-s.ctx.Done():
		return context.Cause(s.ctx)
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-s.ctx.Done():
		return context.Cause(s.ctx)
	}
}

func (s *session) check(ctx context.Context) error {
	if ctx.Err() != nil {
		return errEnded(ctx)
	}
	if s.ctx.Err() != nil || !time.Now().Before(*s.expires.Load()) {
		return errStaleRoute
	}
	return nil
}

// take waits for an exchange, asking the worker for one when none is idle.
func (s *session) take(ctx context.Context, kind linkpb.Lane) (*exchange, error) {
	if err := s.check(ctx); err != nil {
		return nil, err
	}
	l := &s.lanes[kind]
	claim := func(x *exchange) (*exchange, error) {
		l.taken.Add(1)
		if err := s.check(ctx); err != nil {
			x.release()
			return nil, err
		}
		return x, nil
	}
	defer func() {
		// The exchange that answered an earlier demand may have gone to a
		// caller that never waited.
		if l.waiting.Load() > 0 {
			nudge(l.demand)
		}
	}()
	select {
	case x := <-l.offers:
		return claim(x)
	default:
	}
	defer l.waiting.Add(-1)
	if l.waiting.Add(1) > maxWaiting {
		return nil, undelivered(codes.ResourceExhausted, busy, "This cluster has too many requests waiting")
	}
	nudge(l.demand)
	timeout := time.NewTimer(waitLimit)
	defer timeout.Stop()
	select {
	case x := <-l.offers:
		return claim(x)
	case <-ctx.Done():
		return nil, errEnded(ctx)
	case <-s.ctx.Done():
		return nil, errStaleRoute
	case <-timeout.C:
		return nil, undelivered(codes.ResourceExhausted, busy, "The cluster did not respond in time. Try again.")
	}
}

func errEnded(ctx context.Context) error { return endedBy(ctx.Err()) }

func endedBy(cause error) error {
	return undelivered(status.FromContextError(cause).Code(), busy, "The request ended before the cluster could take it")
}

func nudge(wake chan<- struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}
