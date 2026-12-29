package gateway

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	dashboarddb "github.com/accuknox/agentz/internal/gateway/dashboard/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

type dashboardBacklog struct {
	dashboarddb.Querier
	replayError error
	cancel      context.CancelFunc
	keys        time.Time
	windows     time.Time
}

// DashboardDeleteExpiredAccounting simulates a replay cleanup failure.
func (b *dashboardBacklog) DashboardDeleteExpiredAccounting(_ context.Context, arg dashboarddb.DashboardDeleteExpiredAccountingParams) (int64, error) {
	b.keys = arg.Cutoff
	return 0, b.replayError
}

// DashboardDeleteExpiredWindows simulates cancellation after one successful batch.
func (b *dashboardBacklog) DashboardDeleteExpiredWindows(_ context.Context, arg dashboarddb.DashboardDeleteExpiredWindowsParams) (int64, error) {
	b.windows = arg.Cutoff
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
		err := s.sweepDashboards(ctx, nil)
		if !errors.Is(err, failure) || !errors.Is(err, context.Canceled) {
			t.Fatalf("expected the replay failure and cancellation after quota cleanup, got %v", err)
		}
		if time.Since(backlog.windows) != 48*time.Hour || time.Since(backlog.keys) != 30*24*time.Hour {
			t.Fatal("expected 48-hour quota windows and 30-day replay protection")
		}
	})
}

type mixedCharts struct {
	dashboarddb.Querier
	seriesReads int
	points      []dashboarddb.DashboardBucketTimeSeriesRow
}

// DashboardCountInvalidRecords marks the second widget invalid.
func (q *mixedCharts) DashboardCountInvalidRecords(_ context.Context, arg dashboarddb.DashboardCountInvalidRecordsParams) ([]dashboarddb.DashboardCountInvalidRecordsRow, error) {
	return []dashboarddb.DashboardCountInvalidRecordsRow{{Revision: arg.WidgetRevisions[1], InvalidCount: 1}}, nil
}

// DashboardBucketTimeSeries counts a read and returns the fixture points.
func (q *mixedCharts) DashboardBucketTimeSeries(context.Context, dashboarddb.DashboardBucketTimeSeriesParams) ([]dashboarddb.DashboardBucketTimeSeriesRow, error) {
	q.seriesReads++
	return q.points, nil
}

// DashboardReadRecords returns one record for the single expected widget.
func (q *mixedCharts) DashboardReadRecords(_ context.Context, arg dashboarddb.DashboardReadRecordsParams) ([]dashboarddb.DashboardReadRecordsRow, error) {
	if len(arg.WidgetRevisions) != 1 || arg.TenantNamespace != "tenant" {
		return nil, fmt.Errorf("unexpected scope: %+v", arg)
	}
	record := dashboarddb.DashboardReadRecordsRow{
		Revision: arg.WidgetRevisions[0],
		Payload:  []byte(`{"values":[12]}`),
	}
	return []dashboarddb.DashboardReadRecordsRow{record}, nil
}

func TestDashboardBatchesPreserveOrderAndSkipInvalidWidgets(t *testing.T) {
	widgets := []dashboarddb.DashboardWidget{
		{Revision: uuid.UUID{1}, Kind: "gauge"},
		{Revision: uuid.UUID{2}, Kind: "gauge"},
		{Revision: uuid.UUID{3}, Kind: "line"},
		{Revision: uuid.UUID{4}, Kind: "area"},
	}
	q := &mixedCharts{points: []dashboarddb.DashboardBucketTimeSeriesRow{{Revision: widgets[3].Revision, Values: []float64{2, 3}}}}
	req := gatewayapi.QueryDashboardRequest{From: time.Unix(0, 0), To: time.Unix(3600, 0)}
	results, cells, err := queryDashboardWidgets(t.Context(), q, requestAuth{tenantNamespace: "tenant"}, widgets, req, 60)
	if err != nil || cells != 4 || len(results) != 4 || q.seriesReads != 1 {
		t.Fatalf("results %v cells %d series reads %d err %v", results, cells, q.seriesReads, err)
	}
	ordered := *results[0].Value == 12 && results[1].Status == gatewayapi.InvalidData
	ordered = ordered && results[2].Status == gatewayapi.Empty && len(results[3].Points) == 1
	if !ordered {
		t.Fatalf("wrong widget order or data %+v", results)
	}
}
