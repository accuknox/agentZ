package gateway

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// SetClusterPlacement permits or blocks new workspaces without interrupting existing work.
func (s *Service) SetClusterPlacement(w http.ResponseWriter, r *http.Request, id gatewayapi.ClusterIDPath) {
	var req gatewayapi.SetClusterPlacementJSONRequestBody
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	place := func(ctx context.Context, tx pgx.Tx, change clusterChange) (bool, error) {
		if req.Enabled == change.cluster.PlacementEnabled {
			return false, nil
		}
		if req.Enabled {
			if change.cluster.RemovalRequestedAt.Valid {
				return false, apiutil.Conflict("This cluster is being deleted", errors.New("cluster removal was requested"))
			}
			if err := s.checkBYOC(ctx, change.organizationID, placementDisabled); err != nil {
				return false, err
			}
		}
		return true, gatewaydb.New(tx).GatewaySetClusterPlacement(ctx, gatewaydb.GatewaySetClusterPlacementParams{
			ID:               id,
			OrganizationID:   change.organizationID,
			PlacementEnabled: req.Enabled,
		})
	}
	row, apiErr := s.changeCluster(r.Context(), id, "cluster.placement", place)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, clusterView(row))
}

const placementDisabled = "New self-hosted workspaces are turned off for this organization"

func (s *Service) checkBYOC(ctx context.Context, org, disabledMessage string) *apiutil.APIError {
	tenant, err := tenantObject(ctx)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	// The request may have waited on the organization lock. Re-read the
	// informer without making a network call inside the transaction.
	var current api.Tenant
	if err := s.kube.cache.Get(ctx, client.ObjectKeyFromObject(tenant), &current); err != nil {
		return apiutil.RequestFailed(err)
	}
	same := tenant.UID == current.UID && current.Spec.OrganizationID == org && current.DeletionTimestamp.IsZero()
	if !same || !current.Spec.Experimental.BYOC {
		return apiutil.Forbidden(disabledMessage, errors.New("BYOC is disabled"))
	}
	return nil
}

func (s *Service) workspacePlacement(ctx context.Context, q gatewaydb.Querier, org string, id pgtype.UUID) (string, *apiutil.APIError) {
	if err := s.checkBYOC(ctx, org, placementDisabled); err != nil {
		return "", err
	}
	rows, err := q.GatewayListClusters(ctx, gatewaydb.GatewayListClustersParams{OrganizationID: org, InstallationID: id})
	if err != nil {
		return "", apiutil.RequestFailed(err)
	}
	if len(rows) == 0 {
		return "", clusterNotFound(id.Bytes)
	}
	cluster := clusterView(rows[0])
	if !cluster.PlacementEnabled {
		return "", apiutil.Forbidden("New workspaces are disabled on this cluster", errors.New("placement grant required"))
	}
	state := cluster.Availability.State
	if state != gatewayapi.ClusterAvailable && state != gatewayapi.ClusterFull {
		message := ptr.Deref(cluster.Availability.Message, "This cluster is unavailable")
		return "", apiutil.Conflict(message, errors.New("cluster is not ready for placement"))
	}
	return cluster.Name, nil
}
