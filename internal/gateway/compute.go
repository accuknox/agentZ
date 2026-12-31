package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/accuknox/agentz/internal/compute"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/link"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// clusterComputeTimeout exceeds the cluster's own limit on reading its metrics.
const clusterComputeTimeout = 8 * time.Second

// GetAgentCompute reads the workspace authorized by requireAgentBoundAccess without waking the agent.
func (s *Service) GetAgentCompute(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.GetAgentComputeParams) {
	ctx := r.Context()
	auth, ok := requestAuthState(ctx)
	if !ok || auth.claims == nil || auth.tenantNamespace == "" {
		apiutil.WriteError(w, r, apiutil.Forbidden("workspace access required", nil))
		return
	}
	if auth.installationID == "" && s.compute == nil {
		apiutil.WriteError(w, r, apiutil.NotFound("compute monitoring is disabled", nil))
		return
	}
	if !compute.Supported(params.Range) {
		apiutil.WriteError(w, r, apiutil.BadRequest("unsupported compute range", errBadRequest))
		return
	}
	read := s.hostedCompute
	if auth.installationID != "" {
		read = s.clusterCompute
	}
	view, apiErr := read(ctx, auth, name, params.Range)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	apiutil.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) hostedCompute(ctx context.Context, auth requestAuth, name string, span gatewayapi.GetAgentComputeParamsRange) (gatewayapi.AgentCompute, *apiutil.APIError) {
	var agent agentzv1alpha1.Agent
	key := types.NamespacedName{Namespace: auth.tenantNamespace, Name: name}
	if err := s.kube.authorityReader().Get(ctx, key, &agent); err != nil {
		return gatewayapi.AgentCompute{}, mapKubeHTTPError("get agent", err)
	}
	points, observedAt, err := s.compute.History(ctx, &agent, span, time.Now())
	if err != nil {
		return gatewayapi.AgentCompute{}, apiutil.NewError(
			http.StatusServiceUnavailable,
			"metrics_unavailable",
			"Compute metrics are temporarily unavailable.",
			err,
		)
	}
	return gatewayapi.AgentCompute{
		Status:     agentStatus(&agent),
		Points:     points,
		ObservedAt: &observedAt,
	}, nil
}

// clusterCompute reads an agent on a customer cluster. When it cannot, it
// returns what that agent's cluster last confirmed and says why.
func (s *Service) clusterCompute(ctx context.Context, auth requestAuth, name string, span gatewayapi.GetAgentComputeParamsRange) (gatewayapi.AgentCompute, *apiutil.APIError) {
	view := gatewayapi.AgentCompute{Points: []gatewayapi.AgentComputePoint{}}
	installation, err := uuid.Parse(auth.installationID)
	if err != nil {
		return view, apiutil.RequestFailed(err)
	}
	access := resourceAccess{
		userID:         auth.claims.UserID,
		organizationID: auth.claims.OrganizationID,
		workspaceID:    auth.workspaceID,
		namespace:      auth.tenantNamespace,
		installationID: auth.installationID,
		owner:          metav1.OwnerReference{UID: auth.workspaceUID},
	}
	ref, apiErr := s.agentRef(ctx, access, name)
	if apiErr != nil {
		return view, apiErr
	}
	row, err := s.db.queries.GatewayGetAgentForDeletion(ctx, gatewaydb.GatewayGetAgentForDeletionParams{
		TenantNamespace: access.namespace,
		AgentName:       name,
	})
	if err != nil {
		return view, mapGatewayStoreError("read agent", err)
	}
	agent, err := agentView(row, nil)
	if err != nil {
		return view, apiutil.RequestFailed(err)
	}
	view.Status = agent.Status

	call, cancel := context.WithTimeout(ctx, clusterComputeTimeout)
	defer cancel()
	history, err := pb.NewComputeClient(s.clusters.Conn(installation)).History(call, &pb.ComputeRequest{Agent: ref, Range: string(span)})
	view.Gap = computeGap(history, err)
	if view.Gap == nil && err != nil {
		return view, configurationError(err)
	}
	if view.Gap == nil {
		if err := json.Unmarshal(history.PointsJson, &view.Points); err != nil {
			return view, apiutil.RequestFailed(err)
		}
		// A cluster whose clock runs ahead must not outrank its later reports.
		observedAt := history.ObservedAt.AsTime()
		if now := time.Now(); observedAt.After(now) {
			observedAt = now
		}
		view.ObservedAt = &observedAt
		err := s.db.queries.GatewayStoreAgentCompute(ctx, gatewaydb.GatewayStoreAgentComputeParams{
			TenantNamespace: access.namespace,
			AgentName:       name,
			Uid:             ref.Uid,
			Span:            string(span),
			ObservedAt:      observedAt,
			Points:          history.PointsJson,
		})
		if err != nil {
			slog.WarnContext(ctx, "keep compute history", "namespace", access.namespace, "agent", name, "err", err)
		}
		return view, nil
	}

	last, err := s.db.queries.GatewayGetAgentCompute(ctx, gatewaydb.GatewayGetAgentComputeParams{
		TenantNamespace: access.namespace,
		AgentName:       name,
		Uid:             ref.Uid,
		Span:            string(span),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return view, nil
	}
	if err != nil {
		return view, apiutil.RequestFailed(err)
	}
	view.ObservedAt = &last.ObservedAt
	if err := json.Unmarshal(last.Points, &view.Points); err != nil {
		return view, apiutil.RequestFailed(err)
	}
	return view, nil
}

// computeGap explains why usage could not be read. It returns nil for a
// current reading, and for an error that waiting cannot clear.
func computeGap(history *pb.ComputeHistory, err error) *gatewayapi.AgentComputeGap {
	gap := func(code gatewayapi.AgentComputeGapCode, message string) *gatewayapi.AgentComputeGap {
		return &gatewayapi.AgentComputeGap{Code: code, Message: message}
	}
	if err == nil {
		switch history.Gap {
		case pb.ComputeHistory_NONE:
			return nil
		case pb.ComputeHistory_NOT_CONFIGURED:
			return gap(
				gatewayapi.ComputeGapNotConfigured,
				"Compute history is turned off for this cluster. Its administrator can turn it on in the cluster's Helm values. Agents are not affected.",
			)
		default:
			return gap(gatewayapi.ComputeGapUnavailable, "This cluster's usage data is temporarily unavailable. Agents are not affected.")
		}
	}
	code := status.Code(err)
	switch {
	case link.Undelivered(err) && code == codes.FailedPrecondition:
		return gap(gatewayapi.ComputeGapIncompatible, status.Convert(err).Message())
	case link.Undelivered(err) && code == codes.Unavailable:
		return gap(gatewayapi.ComputeGapOffline, "This cluster is offline, so usage cannot be updated. Agents there may still be running.")
	case link.Undelivered(err), code == codes.Unavailable, code == codes.DeadlineExceeded:
		return gap(gatewayapi.ComputeGapUnavailable, "This cluster did not answer in time. Agents there may still be running.")
	}
	return nil
}
