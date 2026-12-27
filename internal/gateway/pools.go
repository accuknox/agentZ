package gateway

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const poolUpdatedAtAnnotation = runtime.InferenceUpdatedAt

// ListInferencePools handles GET /api/inference/pool.
func (s *Service) ListInferencePools(w http.ResponseWriter, r *http.Request, params gatewayapi.ListInferencePoolsParams) {
	access, apiErr := s.inferenceAccess(r.Context(), params.XAgentZWorkspaceID, "", authorization.OperationListInferencePools)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)
	offset, apiErr := decodeOffsetPageToken(params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	items, err := s.listInferencePoolItems(r.Context(), access, nil)
	if err != nil {
		apiutil.WriteError(w, r, configurationError(err))
		return
	}
	page, next := offsetPage(items, offset, limit)
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListInferencePoolsResponse{Pools: page, NextPageToken: next})
}

// WatchInferencePools handles POST /api/inference/pool/watch.
func (s *Service) WatchInferencePools(w http.ResponseWriter, r *http.Request, params gatewayapi.WatchInferencePoolsParams) {
	s.serveStream(w, r, func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError) {
		access, apiErr := s.inferenceAccess(r.Context(), params.XAgentZWorkspaceID, "", authorization.OperationWatchInferencePools)
		if apiErr != nil {
			return nil, apiErr
		}
		var req gatewayapi.WatchInferencePoolsRequest
		if apiErr := apiutil.DecodeJSONBody(r, &req, true); apiErr != nil {
			return nil, apiErr
		}
		var filter map[string]struct{}
		if req.PoolIds != nil {
			filter = make(map[string]struct{}, len(*req.PoolIds))
			for _, name := range *req.PoolIds {
				filter[name] = struct{}{}
			}
		}
		if access.installationID == "" {
			s.kube.resolver.pools.notify(r.Context(), access.namespace, nil, wake)
			s.kube.resolver.sandboxes.notify(r.Context(), access.namespace, nil, wake)
		}
		list := func(ctx context.Context) ([]gatewayapi.InferencePool, error) {
			return s.listInferencePoolItems(ctx, access, filter)
		}
		event := func(items []gatewayapi.InferencePool) any {
			return gatewayapi.WatchInferencePoolsEvent{Pools: items}
		}
		return inferenceWatch(access, snapshots(list, event)), nil
	})
}

// CreateInferencePool handles POST /api/inference/pool.
func (s *Service) CreateInferencePool(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateInferencePoolParams) {
	var req gatewayapi.CreateInferencePoolRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	name := inferenceName("ipl-", params.IdempotencyKey)
	a, e := s.inferenceAccess(r.Context(), params.XAgentZWorkspaceID, "", authorization.OperationCreateInferencePool)
	if e != nil {
		s.rejectResource(w, r, a, name, e)
		return
	}
	s.savePool(w, r, a, name, params.IdempotencyKey, "", req)
}

// GetInferencePool handles GET /api/inference/pool/{poolName}.
func (s *Service) GetInferencePool(w http.ResponseWriter, r *http.Request, poolName gatewayapi.InferencePoolNamePath, params gatewayapi.GetInferencePoolParams) {
	access, apiErr := s.inferenceAccess(r.Context(), params.XAgentZWorkspaceID, "", authorization.OperationGetInferencePool)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	pool, usage, apiErr := s.poolAndUsage(r.Context(), access, poolName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, poolToAPI(pool, len(usage), access))
}

// UpdateInferencePool handles PUT /api/inference/pool/{poolName}.
func (s *Service) UpdateInferencePool(w http.ResponseWriter, r *http.Request, poolName gatewayapi.InferencePoolNamePath, params gatewayapi.UpdateInferencePoolParams) {
	access, apiErr := s.inferenceAccess(r.Context(), params.XAgentZWorkspaceID, poolName, authorization.OperationUpdateInferencePool)
	if apiErr != nil {
		s.rejectResource(w, r, access, poolName, apiErr)
		return
	}
	var req gatewayapi.UpdateInferencePoolRequest
	if e := apiutil.DecodeJSONBody(r, &req, false); e != nil {
		apiutil.WriteError(w, r, e)
		return
	}
	if req.ResourceVersion == "" {
		s.rejectResource(w, r, access, poolName, configurationConflict())
		return
	}
	s.savePool(w, r, access, poolName, params.IdempotencyKey, req.ResourceVersion, req.Pool)
}

// DeleteInferencePool handles DELETE /api/inference/pool/{poolName}.
func (s *Service) DeleteInferencePool(w http.ResponseWriter, r *http.Request, poolName gatewayapi.InferencePoolNamePath, params gatewayapi.DeleteInferencePoolParams) {
	access, apiErr := s.inferenceAccess(r.Context(), params.XAgentZWorkspaceID, poolName, authorization.OperationDeleteInferencePool)
	if apiErr != nil {
		s.rejectResource(w, r, access, poolName, apiErr)
		return
	}
	s.deleteInference(w, r, access, poolName, params.IdempotencyKey, params.IfMatch)
}

// GetInferencePoolUsage handles GET /api/inference/pool/{poolName}/usage.
func (s *Service) GetInferencePoolUsage(w http.ResponseWriter, r *http.Request, poolName gatewayapi.InferencePoolNamePath, params gatewayapi.GetInferencePoolUsageParams) {
	access, apiErr := s.inferenceAccess(r.Context(), params.XAgentZWorkspaceID, "", authorization.OperationGetInferencePoolUsage)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	_, usage, apiErr := s.poolAndUsage(r.Context(), access, poolName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.InferencePoolUsage{Pool: poolName, Sandboxes: usage})
}

func poolFromAPI(namespace, name string, input gatewayapi.InferencePoolWrite) *agentzv1alpha1.InferencePool {
	members := make([]agentzv1alpha1.InferencePoolMember, 0, len(input.Members))
	for _, member := range input.Members {
		members = append(members, agentzv1alpha1.InferencePoolMember{
			Scope:    agentzv1alpha1.ResourceScope(member.Scope),
			Provider: member.Provider,
			Model:    member.Model,
		})
	}
	return &agentzv1alpha1.InferencePool{
		TypeMeta: metav1.TypeMeta{
			APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
			Kind:       "InferencePool",
		},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: agentzv1alpha1.InferencePoolSpec{
			DisplayName:       input.DisplayName,
			AutomaticFailover: input.AutomaticFailover,
			Members:           members,
		},
	}
}

func validateInferencePoolDependencies(access resourceAccess, pool *agentzv1alpha1.InferencePool) []inference.Issue {
	issues := []inference.Issue{}
	for i, member := range pool.Spec.Members {
		var workspaceID string
		if member.Scope == agentzv1alpha1.ResourceScopeWorkspace {
			workspaceID = access.workspaceID
		}
		scope := authorization.Scope{
			OrganizationID: access.organizationID,
			WorkspaceID:    workspaceID,
		}
		if access.effective.Allows(scope, authorization.OperationGetInferenceProvider) {
			continue
		}
		issues = append(issues, inference.Issue{
			Field:   fmt.Sprintf("members.%d", i),
			Message: "effective Inference Provider read permission is required in the referenced scope",
		})
	}
	return issues
}

func poolToAPI(pool *agentzv1alpha1.InferencePool, usage int, access resourceAccess) gatewayapi.InferencePool {
	state := gatewayapi.InferencePoolState(pool.Status.State)
	if state == "" {
		state = gatewayapi.InferencePoolStateAccepted
	}
	members := make([]gatewayapi.InferencePoolMember, 0, len(pool.Spec.Members))
	for _, member := range pool.Spec.Members {
		members = append(members, gatewayapi.InferencePoolMember{
			Scope:    gatewayapi.ResourceScope(member.Scope),
			Provider: member.Provider,
			Model:    member.Model,
		})
	}
	conditions := make([]gatewayapi.InferenceProviderCondition, 0, len(pool.Status.Conditions))
	for _, condition := range pool.Status.Conditions {
		conditions = append(conditions, gatewayapi.InferenceProviderCondition{
			Type:    condition.Type,
			Status:  gatewayapi.InferenceProviderConditionStatus(condition.Status),
			Reason:  condition.Reason,
			Message: condition.Message,
		})
	}
	warnings := make([]gatewayapi.InferencePoolWarning, 0, len(pool.Status.Warnings))
	for _, warning := range pool.Status.Warnings {
		warnings = append(warnings, gatewayapi.InferencePoolWarning{
			Code:    gatewayapi.InferencePoolWarningCode(warning.Code),
			Message: warning.Message,
		})
	}
	statuses := make([]gatewayapi.InferencePoolMemberStatus, 0, len(pool.Status.Members))
	for _, member := range pool.Status.Members {
		statuses = append(statuses, gatewayapi.InferencePoolMemberStatus{
			Scope:    gatewayapi.ResourceScope(member.Scope),
			Provider: member.Provider,
			Model:    member.Model,
			Protocol: gatewayapi.InferenceProtocol(member.Protocol),
			Ready:    member.Ready,
			Reason:   member.Reason,
			Message:  member.Message,
		})
	}
	updatedAt := pool.CreationTimestamp.Time
	if raw := pool.Annotations[poolUpdatedAtAnnotation]; raw != "" {
		if value, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			updatedAt = value
		}
	}
	out := gatewayapi.InferencePool{
		Id:                pool.Name,
		DisplayName:       pool.Spec.DisplayName,
		ResourceVersion:   configuration.Revision(pool),
		AutomaticFailover: pool.Spec.AutomaticFailover,
		Members:           members,
		State:             state,
		Conditions:        conditions,
		Warnings:          warnings,
		MemberStatuses:    statuses,
		UsageCount:        usage,
		CreatedAt:         pool.CreationTimestamp.Time,
		UpdatedAt:         updatedAt,
	}
	creator := pool.Spec.CreatorUserID == access.userID &&
		access.allows(authorization.OperationCreateInferencePool)
	out.CanModify = access.allows(authorization.OperationUpdateInferencePool) || creator
	out.CanDelete = access.allows(authorization.OperationDeleteInferencePool) || creator
	if pool.Status.Protocol != "" {
		protocol := gatewayapi.InferenceProtocol(pool.Status.Protocol)
		out.Protocol = &protocol
	}
	if pool.Status.Contract != nil {
		contract := pool.Status.Contract
		input := make([]gatewayapi.InferenceModelModality, len(contract.Modalities.Input))
		for i, modality := range contract.Modalities.Input {
			input[i] = gatewayapi.InferenceModelModality(modality)
		}
		output := make([]gatewayapi.InferenceModelModality, len(contract.Modalities.Output))
		for i, modality := range contract.Modalities.Output {
			output[i] = gatewayapi.InferenceModelModality(modality)
		}
		out.Contract = &gatewayapi.InferencePoolContract{
			Api: gatewayapi.InferenceModelAPI(contract.API),
			Capabilities: gatewayapi.InferenceModelCapabilities{
				Attachment:  contract.Capabilities.Attachment,
				Reasoning:   contract.Capabilities.Reasoning,
				Temperature: contract.Capabilities.Temperature,
				ToolCall:    contract.Capabilities.ToolCall,
			},
			Modalities: gatewayapi.InferenceModelModalities{Input: input, Output: output},
			Limits: gatewayapi.InferenceModelLimits{
				Context: contract.Limits.Context,
				Input:   contract.Limits.Input,
				Output:  contract.Limits.Output,
			},
		}
	}
	return out
}
