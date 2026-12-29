package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	"github.com/accuknox/agentz/internal/observer"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
)

// clusterQueue holds River jobs that need a connected cluster. Each names it in
// an installation_id argument, and snoozes while the cluster is unavailable.
const clusterQueue = "clusters"

const readinessTimeout = 5 * time.Second

// clusterLink reaches the runtime of each connected cluster.
type clusterLink interface {
	Conn(installation uuid.UUID) grpc.ClientConnInterface
	Recheck(ctx context.Context, installations ...uuid.UUID)
	Serve(ctx context.Context, identity link.Identity, workers, replicas net.Listener) error
}

func (s *Service) clusterConn(installation string) (grpc.ClientConnInterface, error) {
	id, err := uuid.Parse(installation)
	if err != nil || s.clusters == nil {
		return nil, status.Error(codes.Unavailable, "Cluster unavailable")
	}
	return s.clusters.Conn(id), nil
}

func (s *Service) newClusters() *link.Gateway {
	return link.NewGateway(link.GatewayConfig{
		Author:    s.authorHandler(),
		Observe:   (&observer.Receiver{Pool: s.db.pool}).Receive,
		Queries:   s.db.queries,
		RelayAddr: s.cfg.ClusterAdvertiseAddr,
		Confirm: func(ctx context.Context, worker spiffeid.ID, clusterUID uuid.UUID) error {
			err := s.confirmClusterEnrollment(ctx, worker, clusterUID)
			for _, refusal := range []error{errEnrollmentRetired, errClusterInUse, errWrongCluster} {
				if errors.Is(err, refusal) {
					return status.Error(codes.PermissionDenied, refusal.Error())
				}
			}
			return err
		},
		Changed: s.clusterChanged,
	})
}

// serveClusters accepts workers until ctx ends.
func (s *Service) serveClusters(ctx context.Context, identity link.Identity) {
	retryCluster(ctx, "serve clusters", func() error {
		var listen net.ListenConfig
		workers, err := listen.Listen(ctx, "tcp", s.cfg.ClusterAddr)
		if err != nil {
			return fmt.Errorf("listen for clusters: %w", err)
		}
		replicas, err := listen.Listen(ctx, "tcp", s.cfg.ClusterRelayAddr)
		if err != nil {
			return errors.Join(fmt.Errorf("listen for gateway replicas: %w", err), workers.Close())
		}
		slog.InfoContext(ctx, "accepting clusters", slog.String("addr", s.cfg.ClusterAddr))
		return s.clusters.Serve(ctx, identity, workers, replicas)
	})
}

// clusterChanged brings forward the jobs that were waiting for a cluster. They
// also retry on their own, so a failure here only delays them.
func (s *Service) clusterChanged(ctx context.Context, installation uuid.UUID) {
	waiting := river.NewJobListParams().
		Queues(clusterQueue).
		States(rivertype.JobStateScheduled, rivertype.JobStateRetryable).
		Where("args->>'installation_id' = @installation", river.NamedArgs{"installation": installation.String()}).
		First(1000)
	jobs, err := s.cleanup.JobList(ctx, waiting)
	if err != nil {
		slog.WarnContext(ctx, "list jobs waiting for a cluster", slog.Any("err", err))
		return
	}
	for _, job := range jobs.Jobs {
		_, err := s.cleanup.JobRetry(ctx, job.ID)
		if err != nil && !errors.Is(err, rivertype.ErrNotFound) {
			slog.WarnContext(ctx, "wake job waiting for a cluster", slog.Int64("job_id", job.ID), slog.Any("err", err))
			return
		}
	}
}

// GetClusterReadiness handles GET /api/cluster/{clusterId}/readiness.
func (s *Service) GetClusterReadiness(w http.ResponseWriter, r *http.Request, clusterID gatewayapi.ClusterIDPath) {
	rows, apiErr := s.readClusters(r.Context(), pgtype.UUID{Bytes: clusterID, Valid: true})
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if len(rows) == 0 {
		apiutil.WriteError(w, r, clusterNotFound(clusterID))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), readinessTimeout)
	defer cancel()
	reported, err := runtimepb.NewReadinessClient(s.clusters.Conn(clusterID)).Check(ctx, &runtimepb.CheckRequest{})
	if err != nil {
		apiutil.WriteError(w, r, clusterCallError(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, clusterReadiness(reported))
}

// clusterCallError maps a failure to reach a cluster. Handle the runtime's own
// status codes first, since only the caller knows what they mean.
func clusterCallError(err error) *apiutil.APIError {
	message := status.Convert(err).Message()
	switch {
	case link.Undelivered(err) && status.Code(err) == codes.FailedPrecondition:
		return apiutil.NewError(http.StatusServiceUnavailable, "cluster_incompatible", message, err)
	case status.Code(err) == codes.DeadlineExceeded:
		message = "This cluster did not answer in time"
	case link.Undelivered(err):
	case status.Code(err) == codes.Unavailable:
		message = "The connection to this cluster was lost before it answered"
	default:
		return apiutil.RequestFailed(err)
	}
	return apiutil.NewError(http.StatusServiceUnavailable, "cluster_unavailable", message, err)
}

func clusterConnection(row gatewaydb.GatewayListClustersRow) gatewayapi.ClusterConnection {
	view := gatewayapi.ClusterConnection{
		State: gatewayapi.ClusterConnectionNeverConnected,
		Readiness: gatewayapi.ClusterReadiness{
			State:  gatewayapi.ClusterReadinessUnknown,
			Checks: []gatewayapi.ClusterCheck{},
		},
		Features: []gatewayapi.ClusterFeature{},
	}
	if row.LastContactAt.Valid {
		view.LastContactAt = &row.LastContactAt.Time
		view.WorkerVersion = &row.WorkerVersion.String
		view.State = gatewayapi.ClusterConnectionDisconnected
		guidance := link.ProtocolGuidance(row.ProtocolMin.Int64, row.ProtocolMax.Int64)
		if guidance != "" {
			view.State = gatewayapi.ClusterConnectionIncompatible
			view.Guidance = &guidance
		}
		if row.Connected {
			view.State = gatewayapi.ClusterConnectionConnected
		}
	}

	var reported *runtimepb.Status
	// Disconnected clusters show their last report. A live session must confirm its own status.
	if row.Status != nil && (!row.Connected || row.Reported) {
		var err error
		reported, err = link.UnmarshalStatus(row.Status)
		if err != nil {
			slog.Error("read stored cluster status", slog.String("installation", row.ID.String()), slog.Any("err", err))
		}
	}
	if reported != nil {
		view.Readiness = clusterReadiness(reported)
		if notice := reported.GetUpdateNotice(); notice != "" {
			view.UpdateNotice = &notice
		}
	}
	contracts := runtimepb.Contracts()
	for _, name := range slices.Sorted(maps.Keys(contracts)) {
		feature := gatewayapi.ClusterFeature{
			Name:  name,
			Label: runtimepb.Label(name),
			State: gatewayapi.ClusterFeatureUnknown,
		}
		switch {
		case view.State == gatewayapi.ClusterConnectionIncompatible:
			feature.State = gatewayapi.ClusterFeatureIncompatible
			feature.Guidance = view.Guidance
		case len(reported.GetFeatures()) > 0:
			feature.State = gatewayapi.ClusterFeatureAvailable
			if guidance := link.FeatureGuidance(name, contracts[name], reported); guidance != "" {
				feature.State = gatewayapi.ClusterFeatureIncompatible
				feature.Guidance = &guidance
			}
		}
		view.Features = append(view.Features, feature)
	}
	return view
}

func clusterReadiness(reported *runtimepb.Status) gatewayapi.ClusterReadiness {
	view := gatewayapi.ClusterReadiness{
		State:  gatewayapi.ClusterNotReady,
		Checks: make([]gatewayapi.ClusterCheck, 0, len(reported.Checks)),
	}
	if link.Ready(reported) {
		view.State = gatewayapi.ClusterReady
	}
	if reported.ObservedAt != nil {
		view.ObservedAt = new(reported.ObservedAt.AsTime())
	}
	for _, check := range reported.Checks {
		view.Checks = append(view.Checks, gatewayapi.ClusterCheck{
			Name:    check.Name,
			Ready:   check.Ready,
			Message: check.Message,
		})
	}
	return view
}
