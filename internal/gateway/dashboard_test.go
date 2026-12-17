package gateway

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	dashboarddb "github.com/accuknox/agentz/internal/gateway/dashboard/db"
)

type dashboardBacklog struct {
	dashboarddb.Querier
	replayError error
	cancel      context.CancelFunc
	keys        dashboarddb.DashboardDeleteExpiredAccountingParams
	windows     dashboarddb.DashboardDeleteExpiredWindowsParams
}

// DashboardDeleteExpiredAccounting simulates a replay cleanup failure.
func (b *dashboardBacklog) DashboardDeleteExpiredAccounting(_ context.Context, arg dashboarddb.DashboardDeleteExpiredAccountingParams) (int64, error) {
	b.keys = arg
	return 0, b.replayError
}

// DashboardDeleteExpiredWindows simulates cancellation after one successful batch.
func (b *dashboardBacklog) DashboardDeleteExpiredWindows(_ context.Context, arg dashboarddb.DashboardDeleteExpiredWindowsParams) (int64, error) {
	b.windows = arg
	b.cancel()
	return int64(arg.BatchSize), nil
}

// TestDashboardRetentionContinuesAfterReplayFailure checks that a window batch can still commit before shutdown.
func TestDashboardRetentionContinuesAfterReplayFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		failure := errors.New("replay storage unavailable")
		backlog := &dashboardBacklog{replayError: failure, cancel: cancel}
		s := &Service{db: database{dashboards: backlog}}
		err := s.sweepDashboards(ctx)
		if !errors.Is(err, failure) || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected the replay failure and cancellation after quota cleanup, got %v", err)
		}
		if backlog.windows.BatchSize != 1000 || backlog.keys.BatchSize != 1000 {
			t.Fatal("expected a bounded batch for both replay keys and quota windows")
		}
		if time.Since(backlog.windows.Cutoff) != 48*time.Hour || time.Since(backlog.keys.Cutoff) != 30*24*time.Hour {
			t.Fatal("expected 48-hour quota windows and 30-day replay protection")
		}
	})
}
