package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

// healthRepair bounds how long a lost notification, or a gateway that died
// without releasing its cluster, can hide a change.
const healthRepair = 30 * time.Second

// WatchWorkspaceHealth streams the health of the cluster a Workspace runs on
// to any of its members.
func (s *Service) WatchWorkspaceHealth(w http.ResponseWriter, r *http.Request, _ gatewayapi.WatchWorkspaceHealthParams) {
	s.serveStream(w, r, func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError) {
		claims, apiErr := externalWorkspaceClaims(r.Context())
		if apiErr != nil {
			return nil, apiErr
		}
		workspace, apiErr := s.healthScope(r.Context(), claims)
		if apiErr != nil {
			return nil, apiErr
		}
		placed := workspace.InstallationID.Valid
		if placed {
			s.streams.clusters.subscribe(r.Context(), uuid.UUID(workspace.InstallationID.Bytes).String(), wake)
		}
		var sent *gatewayapi.WatchWorkspaceHealthEvent
		update := func(ctx context.Context, out sseWriter) (time.Duration, error) {
			if _, apiErr := s.healthScope(ctx, claims); apiErr != nil {
				if apiErr.Status >= http.StatusInternalServerError {
					return 0, apiErr
				}
				return 0, io.EOF
			}
			current, err := s.workspaceHealth(ctx, workspace)
			if err != nil {
				return 0, err
			}
			var next time.Duration
			if placed {
				next = healthRepair
			}
			if sent != nil && reflect.DeepEqual(*sent, current) {
				return next, nil
			}
			sent = &current
			return next, out.send("", current)
		}
		recheck := func(ctx context.Context) *apiutil.APIError {
			_, apiErr := s.healthScope(ctx, claims)
			return apiErr
		}
		return &stream{update: update, recheck: recheck}, nil
	})
}

func (s *Service) healthScope(ctx context.Context, claims gatewayClaims) (gatewaydb.Workspace, *apiutil.APIError) {
	var none gatewaydb.Workspace
	if claims.WorkspaceID == "" {
		return none, resourceForbidden(errors.New("select a workspace"))
	}
	effective, err := authorization.New(s.db.queries).Resolve(ctx, authorization.Subject{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		return none, apiutil.RequestFailed(fmt.Errorf("authorize workspace health: %w", err))
	}
	scope := authorization.Scope{
		OrganizationID: claims.OrganizationID,
		WorkspaceID:    claims.WorkspaceID,
	}
	if !effective.HasAccess(scope) {
		return none, resourceForbidden(errors.New("workspace access is required"))
	}
	row, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             claims.WorkspaceID,
		OrganizationID: claims.OrganizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && row.DeletedAt.Valid {
		return none, workspaceNotFound(claims.WorkspaceID)
	}
	if err != nil {
		return none, apiutil.RequestFailed(fmt.Errorf("read workspace: %w", err))
	}
	return row, nil
}

func (s *Service) workspaceHealth(ctx context.Context, workspace gatewaydb.Workspace) (gatewayapi.WatchWorkspaceHealthEvent, error) {
	health := gatewayapi.WatchWorkspaceHealthEvent{
		Placement:           "Hosted",
		Availability:        gatewayapi.ClusterAvailability{State: gatewayapi.ClusterAvailable},
		UnavailableFeatures: []gatewayapi.ClusterFeature{},
		Exhausted:           []gatewayapi.ClusterExhaustedLimit{},
	}
	if !workspace.InstallationID.Valid {
		return health, nil
	}
	rows, err := s.db.queries.GatewayListClusters(ctx, gatewaydb.GatewayListClustersParams{
		OrganizationID: workspace.OrganizationID,
		InstallationID: workspace.InstallationID,
	})
	if err != nil {
		return health, fmt.Errorf("read workspace cluster: %w", err)
	}
	if len(rows) == 0 {
		return health, errors.New("workspace cluster does not exist")
	}
	cluster := clusterSummary(rows[0])
	health.Placement = cluster.Name
	health.Availability = clusterAvailability(cluster)
	health.ConfirmedAt = cluster.Connection.LastContactAt
	health.UnavailableFeatures = unavailableFeatures(cluster.Connection)
	if cluster.Capacity != nil {
		health.CapacityConfirmedAt = &cluster.Capacity.ObservedAt
		health.Exhausted = cluster.Capacity.Exhausted
	}
	return health, nil
}

// ListUnavailableClusterFeatures lets organization roles check compatibility
// without access to the cluster's administrative details.
func (s *Service) ListUnavailableClusterFeatures(w http.ResponseWriter, r *http.Request, clusterID gatewayapi.ClusterIDPath) {
	ctx := r.Context()
	claims, apiErr := externalWorkspaceClaims(ctx)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	effective, err := authorization.New(s.db.queries).Resolve(ctx, authorization.Subject{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if !effective.HasAccess(authorization.Scope{OrganizationID: claims.OrganizationID}) {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("organization access is required")))
		return
	}
	rows, err := s.db.queries.GatewayListClusters(ctx, gatewaydb.GatewayListClustersParams{
		OrganizationID: claims.OrganizationID,
		InstallationID: pgtype.UUID{Bytes: clusterID, Valid: true},
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if len(rows) == 0 {
		apiutil.WriteError(w, r, clusterNotFound(clusterID))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, unavailableFeatures(clusterConnection(rows[0])))
}

func unavailableFeatures(connection gatewayapi.ClusterConnection) []gatewayapi.ClusterFeature {
	features := []gatewayapi.ClusterFeature{}
	for _, feature := range connection.Features {
		if feature.State == gatewayapi.ClusterFeatureIncompatible {
			features = append(features, feature)
		}
	}
	return features
}
