package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const poolUpdatedAtAnnotation = "agentz.accuknox.com/inference-pool-updated-at"

// ListInferencePools handles GET /api/inference/pool.
func (s *Service) ListInferencePools(w http.ResponseWriter, r *http.Request, params gatewayapi.ListInferencePoolsParams) {
	access, apiErr := s.resolveScopedAccess(r.Context(), params.XAgentZWorkspaceID, "", authorization.OperationListInferencePools)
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
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	page, next := offsetPage(items, offset, limit)
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListInferencePoolsResponse{Pools: page, NextPageToken: next})
}

// WatchInferencePools handles POST /api/inference/pool/watch.
func (s *Service) WatchInferencePools(w http.ResponseWriter, r *http.Request, params gatewayapi.WatchInferencePoolsParams) {
	s.serveStream(w, r, func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError) {
		access, apiErr := s.resolveScopedAccess(r.Context(), params.XAgentZWorkspaceID, "", authorization.OperationWatchInferencePools)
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
		s.kube.resolver.pools.notify(r.Context(), access.namespace, nil, wake)
		s.kube.resolver.sandboxes.notify(r.Context(), access.namespace, nil, wake)
		list := func(ctx context.Context) ([]gatewayapi.InferencePool, error) {
			return s.listInferencePoolItems(ctx, access, filter)
		}
		event := func(items []gatewayapi.InferencePool) any {
			return gatewayapi.WatchInferencePoolsEvent{Pools: items}
		}
		return &stream{update: snapshots(list, event)}, nil
	})
}

func (s *Service) listInferencePoolItems(ctx context.Context, access resourceAccess, filter map[string]struct{}) ([]gatewayapi.InferencePool, error) {
	pools := &agentzv1alpha1.InferencePoolList{}
	if err := s.kube.client.List(ctx, pools, ctrlclient.InNamespace(access.namespace)); err != nil {
		return nil, fmt.Errorf("list inference pools: %w", err)
	}
	slices.SortFunc(pools.Items, func(a, b agentzv1alpha1.InferencePool) int {
		return strings.Compare(a.Name, b.Name)
	})
	sandboxes := &agentzv1alpha1.SandboxList{}
	err := s.kube.cache.List(ctx, sandboxes, ctrlclient.InNamespace(access.namespace))
	if err != nil {
		return nil, fmt.Errorf("list inference pool usage: %w", err)
	}
	usage := make(map[string]int)
	for _, sandbox := range sandboxes.Items {
		seen := map[string]struct{}{}
		for _, model := range sandbox.Spec.Inference.Models {
			if model.Provider != agentzv1alpha1.InferencePoolProvider {
				continue
			}
			if _, exists := seen[model.Model]; exists {
				continue
			}
			seen[model.Model] = struct{}{}
			usage[model.Model]++
		}
	}
	items := make([]gatewayapi.InferencePool, 0, len(pools.Items))
	for i := range pools.Items {
		if filter != nil {
			if _, exists := filter[pools.Items[i].Name]; !exists {
				continue
			}
		}
		items = append(items, poolToAPI(&pools.Items[i], usage[pools.Items[i].Name], access))
	}
	return items, nil
}

// CreateInferencePool handles POST /api/inference/pool.
func (s *Service) CreateInferencePool(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateInferencePoolParams) {
	var req gatewayapi.CreateInferencePoolRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	name := "ipl-" + strings.ReplaceAll(uuid.NewString()[:13], "-", "")
	access, apiErr := s.resolveScopedAccess(r.Context(), params.XAgentZWorkspaceID, "", authorization.OperationCreateInferencePool)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	var eventRecorded bool
	defer s.recordUnfinishedMutation(r.Context(), &access, name, &eventRecorded)
	pool := poolFromAPI(access.namespace, name, req)
	pool.Spec.CreatorUserID = access.userID
	_, issues, err := inference.ResolvePool(r.Context(), s.kube.client, pool)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if len(issues) > 0 {
		writeInferenceIssues(w, r, issues)
		return
	}
	issues = validateInferencePoolDependencies(access, pool)
	if len(issues) > 0 {
		writeInferenceIssues(w, r, issues)
		return
	}
	pool.OwnerReferences = []metav1.OwnerReference{access.owner}
	if err := s.kube.client.Create(r.Context(), pool); err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("create inference pool", err))
		return
	}
	eventRecorded = true
	if apiErr := s.recordResourceSuccess(r.Context(), access, name); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusCreated, poolToAPI(pool, 0, access))
}

// GetInferencePool handles GET /api/inference/pool/{poolName}.
func (s *Service) GetInferencePool(w http.ResponseWriter, r *http.Request, poolName gatewayapi.InferencePoolNamePath, params gatewayapi.GetInferencePoolParams) {
	access, apiErr := s.resolveScopedAccess(r.Context(), params.XAgentZWorkspaceID, "", authorization.OperationGetInferencePool)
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
	access, apiErr := s.resolveScopedAccess(r.Context(), params.XAgentZWorkspaceID, poolName, authorization.OperationUpdateInferencePool)
	if apiErr != nil {
		s.rejectResource(w, r, access, poolName, apiErr)
		return
	}
	var eventRecorded bool
	defer s.recordUnfinishedMutation(r.Context(), &access, poolName, &eventRecorded)
	var req gatewayapi.UpdateInferencePoolRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	current := &agentzv1alpha1.InferencePool{}
	key := ctrlclient.ObjectKey{Namespace: access.namespace, Name: poolName}
	if err := s.kube.authorityReader().Get(r.Context(), key, current); err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get inference pool", err))
		return
	}
	if inferenceVersion(current) != req.ResourceVersion {
		mismatch := errors.New("resource version does not match")
		conflict := apierrors.NewConflict(agentzv1alpha1.Resource("inferencepools"), current.Name, mismatch)
		apiutil.WriteError(w, r, apiutil.Conflict("pool changed since it was loaded", conflict))
		return
	}
	desired := poolFromAPI(access.namespace, current.Name, req.Pool)
	desired.Spec.CreatorUserID = current.Spec.CreatorUserID
	_, issues, err := inference.ResolvePool(r.Context(), s.kube.client, desired)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if len(issues) > 0 {
		writeInferenceIssues(w, r, issues)
		return
	}
	issues = validateInferencePoolDependencies(access, desired)
	if len(issues) > 0 {
		writeInferenceIssues(w, r, issues)
		return
	}
	err = updateInferenceSpec(r.Context(), &s.kube, current, req.ResourceVersion, func(pool *agentzv1alpha1.InferencePool) {
		pool.Spec = desired.Spec
		if pool.Annotations == nil {
			pool.Annotations = map[string]string{}
		}
		pool.Annotations[poolUpdatedAtAnnotation] = time.Now().UTC().Format(time.RFC3339Nano)
	})
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("update inference pool", err))
		return
	}
	eventRecorded = true
	if apiErr := s.recordResourceSuccess(r.Context(), access, poolName); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	_, usage, apiErr := s.poolAndUsage(r.Context(), access, current.Name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, poolToAPI(current, len(usage), access))
}

// DeleteInferencePool handles DELETE /api/inference/pool/{poolName}.
func (s *Service) DeleteInferencePool(w http.ResponseWriter, r *http.Request, poolName gatewayapi.InferencePoolNamePath, params gatewayapi.DeleteInferencePoolParams) {
	access, apiErr := s.resolveScopedAccess(r.Context(), params.XAgentZWorkspaceID, poolName, authorization.OperationDeleteInferencePool)
	if apiErr != nil {
		s.rejectResource(w, r, access, poolName, apiErr)
		return
	}
	var eventRecorded bool
	defer s.recordUnfinishedMutation(r.Context(), &access, poolName, &eventRecorded)
	pool, usage, apiErr := s.poolAndUsage(r.Context(), access, poolName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if len(usage) > 0 {
		fields := make([]gatewayapi.FieldError, 0, len(usage))
		for _, sandbox := range usage {
			fields = append(fields, gatewayapi.FieldError{Field: "sandboxes", Message: sandbox})
		}
		message := "pool is referenced by one or more sandboxes"
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "pool_referenced", message, errBadRequest, fields...))
		return
	}
	if err := s.kube.client.Delete(r.Context(), pool); err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("delete inference pool", err))
		return
	}
	eventRecorded = true
	if apiErr := s.recordResourceSuccess(r.Context(), access, poolName); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GetInferencePoolUsage handles GET /api/inference/pool/{poolName}/usage.
func (s *Service) GetInferencePoolUsage(w http.ResponseWriter, r *http.Request, poolName gatewayapi.InferencePoolNamePath, params gatewayapi.GetInferencePoolUsageParams) {
	access, apiErr := s.resolveScopedAccess(r.Context(), params.XAgentZWorkspaceID, "", authorization.OperationGetInferencePoolUsage)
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

func (s *Service) poolAndUsage(ctx context.Context, access resourceAccess, poolName string) (*agentzv1alpha1.InferencePool, []string, *apiutil.APIError) {
	pool := &agentzv1alpha1.InferencePool{}
	key := ctrlclient.ObjectKey{
		Namespace: access.namespace,
		Name:      strings.TrimSpace(poolName),
	}
	if err := s.kube.client.Get(ctx, key, pool); err != nil {
		return nil, nil, mapKubeHTTPError("get inference pool", err)
	}
	sandboxes := &agentzv1alpha1.SandboxList{}
	err := s.kube.cache.List(
		ctx,
		sandboxes,
		ctrlclient.InNamespace(access.namespace),
		ctrlclient.MatchingFields{inference.SandboxByPoolIndex: pool.Name},
	)
	if err != nil {
		return nil, nil, apiutil.RequestFailed(fmt.Errorf("list inference pool usage: %w", err))
	}
	usage := make([]string, 0, len(sandboxes.Items))
	for _, sandbox := range sandboxes.Items {
		usage = append(usage, sandbox.Name)
	}
	slices.Sort(usage)
	return pool, usage, nil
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
		ResourceVersion:   inferenceVersion(pool),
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
	scope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	creator := pool.Spec.CreatorUserID == access.userID &&
		access.effective.Allows(scope, authorization.OperationCreateInferencePool)
	out.CanModify = access.effective.Allows(scope, authorization.OperationUpdateInferencePool) || creator
	out.CanDelete = access.effective.Allows(scope, authorization.OperationDeleteInferencePool) || creator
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
