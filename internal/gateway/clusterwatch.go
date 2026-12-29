package gateway

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// WatchClusters sends a snapshot on connect or membership changes, then only changed rows.
func (s *Service) WatchClusters(w http.ResponseWriter, r *http.Request, params gatewayapi.WatchClustersParams) {
	s.serveStream(w, r, func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError) {
		ctx := r.Context()
		claims, apiErr := externalWorkspaceClaims(ctx)
		if apiErr != nil {
			return nil, apiErr
		}
		var id pgtype.UUID
		topics := &s.streams.clusters
		topic := "org/" + claims.OrganizationID
		if params.ClusterId != nil {
			id = pgtype.UUID{Bytes: *params.ClusterId, Valid: true}
			topic = params.ClusterId.String() + "/dependencies"
			topics.subscribe(ctx, params.ClusterId.String()+"/contact", wake)
		}
		topics.subscribe(ctx, topic, wake)
		rows, apiErr := s.readClusters(ctx, id)
		if apiErr != nil {
			return nil, apiErr
		}
		if id.Valid && len(rows) == 0 {
			return nil, clusterNotFound(*params.ClusterId)
		}

		var sent sentItems[gatewayapi.Cluster]
		var readAfter time.Time
		update := func(ctx context.Context, out sseWriter) (time.Duration, error) {
			if delay := time.Until(readAfter); delay > 0 {
				return delay, nil
			}
			if sent != nil {
				rows, apiErr = s.readClusters(ctx, id)
				if apiErr != nil {
					if apiErr.Status < 500 {
						return 0, io.EOF
					}
					return 0, apiErr
				}
			}
			now := time.Now()
			next := now.Add(healthRepair)
			snapshot := sent == nil || len(sent) != len(rows)
			items := make([]gatewayapi.Cluster, 0, len(rows))
			for _, row := range rows {
				item := clusterView(row)
				if id.Valid {
					var err error
					item.Dependencies, err = s.clusterDependencies(ctx, row.ID)
					if err != nil {
						return 0, err
					}
				}
				if _, known := sent[row.ID.String()]; !id.Valid && !known {
					topics.subscribe(ctx, row.ID.String()+"/contact", wake)
					// Close the race between the list read and subscribing to a newly discovered ID.
					nudge(wake)
					snapshot = true
				}
				if row.Connected {
					// The database decides whether a lease is live. Its clock may differ from ours.
					expiry := now.Add(row.LeaseExpiresAt.Time.Sub(row.LeaseCheckedAt))
					if expiry.Before(next) {
						next = expiry
					}
				}
				pending := item.Enrollment != nil && item.Enrollment.State == gatewayapi.ClusterEnrollmentPending
				if pending && item.Enrollment.ExpiresAt.Before(next) {
					next = item.Enrollment.ExpiresAt
				}
				items = append(items, item)
			}
			if snapshot {
				sent = nil
			}
			key := func(c gatewayapi.Cluster) string { return c.Id.String() }
			event := func(changed []gatewayapi.Cluster) any {
				return gatewayapi.WatchClustersEvent{Clusters: changed, Snapshot: snapshot}
			}
			err := sent.sendChanges(out, items, key, event)
			// Batch bursts of worker reports. A pending wake must never postpone an expiry.
			if !id.Valid {
				readAfter = time.Now().Add(time.Second)
				if next.Before(readAfter) {
					readAfter = next
				}
			}
			return max(time.Millisecond, time.Until(next)), err
		}
		return &stream{
			update:  update,
			recheck: func(ctx context.Context) *apiutil.APIError { return s.authorizeClusterRead(ctx, claims) },
		}, nil
	})
}
