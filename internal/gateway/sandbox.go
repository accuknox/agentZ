package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/sandboxutil"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (s *Service) resolveSandboxAccess(ctx context.Context, workspaceID, sandboxName string, operation authorization.Operation) (resourceAccess, *apiutil.APIError) {
	creatorFallback := authorization.Operation("")
	var isCreator func(context.Context, string, string) (bool, error)
	mutating := operation == authorization.OperationUpdateSandbox || operation == authorization.OperationDeleteSandbox
	if sandboxName != "" && mutating {
		creatorFallback = authorization.OperationCreateSandbox
		isCreator = func(ctx context.Context, namespace, userID string) (bool, error) {
			sandbox := &agentzv1alpha1.Sandbox{}
			sandboxKey := ctrlclient.ObjectKey{Name: sandboxName, Namespace: namespace}
			err := s.k8sClient.Get(ctx, sandboxKey, sandbox)
			return sandbox.Spec.CreatedByUserID == userID, err
		}
	}
	return s.resolveResourceAccess(ctx, resourceAccessRequest{
		resource:        "Sandbox",
		workspaceID:     workspaceID,
		operation:       operation,
		creatorFallback: creatorFallback,
		isCreator:       isCreator,
	})
}

func (s *Service) createSandboxEventTrail(ctx context.Context, access resourceAccess, name string, result gatewaydb.EventTrailResult) error {
	action := "unmapped"
	switch access.operation {
	case authorization.OperationCreateSandbox:
		action = "create"
	case authorization.OperationUpdateSandbox:
		action = "modify"
	case authorization.OperationDeleteSandbox:
		action = "delete"
	}
	return s.createResourceEventTrail(ctx, access, gatewaydb.EventTrailTargetSandbox, name, "sandbox", action, result)
}

// rejectSandbox records a refused Sandbox mutation before writing apiErr. A
// refusal the event trail cannot record becomes an internal error, and a
// request without bearer claims has no organisation to record it under.
func (s *Service) rejectSandbox(w http.ResponseWriter, r *http.Request, access resourceAccess, name string, result gatewaydb.EventTrailResult, apiErr *apiutil.APIError) {
	if access.claims.OrganizationID == "" {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	err := s.createSandboxEventTrail(r.Context(), access, name, result)
	if err != nil {
		apiutil.WriteInternalError(w, r, errors.Join(apiErr.Cause, err))
		return
	}
	apiutil.WriteError(w, r, apiErr)
}

func invalidSandboxRequest(fields ...gatewayapi.FieldError) *apiutil.APIError {
	return apiutil.NewError(http.StatusBadRequest, "invalid_request", "request validation failed", errBadRequest, fields...)
}

func internalSandboxError(err error) *apiutil.APIError {
	return apiutil.NewError(http.StatusInternalServerError, "internal_error", "request failed", err)
}

// ListSandboxes handles GET /api/sandbox.
func (s *Service) ListSandboxes(w http.ResponseWriter, r *http.Request, params gatewayapi.ListSandboxesParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.resolveSandboxAccess(r.Context(), workspaceID, "", authorization.OperationListSandboxes)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit, ok := validLimit(w, r, params.Limit)
	if !ok {
		return
	}
	offset, ok := decodeOffsetPageToken(w, r, params.PageToken)
	if !ok {
		return
	}

	var sandboxList agentzv1alpha1.SandboxList
	err := s.k8sClient.List(r.Context(), &sandboxList, ctrlclient.InNamespace(access.namespace))
	if err != nil {
		apiutil.WriteInternalError(w, r, fmt.Errorf("list sandboxes: %w", err))
		return
	}
	refs, err := sandboxutil.ReferencedNames(r.Context(), s.k8sClient, access.namespace)
	if err != nil {
		apiutil.WriteInternalError(w, r, fmt.Errorf("list sandbox references: %w", err))
		return
	}
	userIDs := make([]string, 0, len(sandboxList.Items)*2)
	for _, sandbox := range sandboxList.Items {
		userIDs = append(userIDs, sandbox.Spec.CreatedByUserID, sandbox.Spec.LastModifiedByUserID)
	}
	actors, err := s.resourceActors(r.Context(), userIDs...)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}

	items := make([]gatewayapi.Sandbox, 0, len(sandboxList.Items))
	for _, sb := range sandboxList.Items {
		items = append(items, sandboxFromCRD(sb, refs[sb.Name], access, actors))
	}
	if workspaceID != "" {
		inherited, err := s.listInheritedSandboxes(r.Context(), access, refs)
		if err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
		items = append(items, inherited...)
	}
	byCreatedAt := params.SortBy != nil && *params.SortBy == gatewayapi.ListSandboxesParamsSortByResourceSortCreatedAt
	descending := params.SortOrder != nil && *params.SortOrder == gatewayapi.ListSandboxesParamsSortOrderDesc
	slices.SortFunc(items, func(a, b gatewayapi.Sandbox) int {
		order := cmp.Compare(a.Name, b.Name)
		if byCreatedAt {
			order = a.CreatedAt.Compare(b.CreatedAt)
		}
		if descending {
			order = -order
		}
		if order != 0 {
			return order
		}
		return cmp.Compare(string(a.Scope), string(b.Scope))
	})

	start := min(offset, len(items))
	end := min(start+limit, len(items))
	var next string
	if end < len(items) {
		next = encodeOffsetToken(end)
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListSandboxesResponse{Sandboxes: items[start:end], NextPageToken: next})
}

func (s *Service) listInheritedSandboxes(ctx context.Context, access resourceAccess, refs map[string]bool) ([]gatewayapi.Sandbox, error) {
	selected, err := s.selectedOrganizationResourceNames(
		ctx, access.workspaceID, access.claims.OrganizationID, agentzv1alpha1.OrganizationResourceKindSandbox,
	)
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return []gatewayapi.Sandbox{}, nil
	}
	organizationNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, access.claims.OrganizationID)
	var sandboxes agentzv1alpha1.SandboxList
	err = s.k8sClient.List(ctx, &sandboxes, ctrlclient.InNamespace(organizationNamespace))
	if err != nil {
		return nil, fmt.Errorf("list inherited Organisation Sandboxes: %w", err)
	}
	organizationAccess := access
	organizationAccess.workspaceID = ""
	userIDs := make([]string, 0, len(sandboxes.Items)*2)
	for _, sandbox := range sandboxes.Items {
		if _, ok := selected[sandbox.Name]; !ok {
			continue
		}
		userIDs = append(userIDs, sandbox.Spec.CreatedByUserID, sandbox.Spec.LastModifiedByUserID)
	}
	actors, err := s.resourceActors(ctx, userIDs...)
	if err != nil {
		return nil, err
	}
	items := make([]gatewayapi.Sandbox, 0, len(sandboxes.Items))
	for _, sb := range sandboxes.Items {
		if _, ok := selected[sb.Name]; !ok {
			continue
		}
		item := sandboxFromCRD(sb, refs[sb.Name], organizationAccess, actors)
		item.CanModify = false
		item.CanDelete = false
		items = append(items, item)
	}
	return items, nil
}

// CreateSandbox handles POST /api/sandbox.
func (s *Service) CreateSandbox(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateSandboxParams) {
	var req gatewayapi.CreateSandboxRequest
	if !decodeJSONBody(w, r, &req, false) {
		return
	}

	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	name, fields := validateCreateSandboxRequest(req, workspaceID != "")
	access, apiErr := s.resolveSandboxAccess(r.Context(), workspaceID, "", authorization.OperationCreateSandbox)
	if apiErr != nil {
		s.rejectSandbox(w, r, access, name, access.failureResult(), apiErr)
		return
	}
	failed := gatewaydb.EventTrailResultFailed
	if len(fields) > 0 {
		s.rejectSandbox(w, r, access, name, failed, invalidSandboxRequest(fields...))
		return
	}
	skills, fields, err := s.validateSkillRefs(r.Context(), access.namespace, ptr.Deref(req.Skills, nil))
	if err != nil {
		s.rejectSandbox(w, r, access, name, failed, internalSandboxError(err))
		return
	}
	if len(fields) > 0 {
		s.rejectSandbox(w, r, access, name, failed, invalidSandboxRequest(fields...))
		return
	}
	allowedHosts, apiErr := sandboxAllowedHosts(ptr.Deref(req.AllowedHosts, nil))
	if apiErr != nil {
		s.rejectSandbox(w, r, access, name, failed, apiErr)
		return
	}
	mcpConnectionRefs := sandboxMCPConnectionRefs(ptr.Deref(req.McpConnectionRefs, nil))
	fields = s.validateSandboxMCPConnections(r.Context(), access.namespace, mcpConnectionRefs)
	if len(fields) > 0 {
		s.rejectSandbox(w, r, access, name, failed, invalidSandboxRequest(fields...))
		return
	}
	access, apiErr = s.resolveSandboxAccess(r.Context(), workspaceID, "", authorization.OperationCreateSandbox)
	if apiErr != nil {
		s.rejectSandbox(w, r, access, name, access.failureResult(), apiErr)
		return
	}

	sandbox := &agentzv1alpha1.Sandbox{
		TypeMeta: metav1.TypeMeta{
			APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
			Kind:       "Sandbox",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       access.namespace,
			OwnerReferences: []metav1.OwnerReference{access.owner},
		},
		Spec: agentzv1alpha1.SandboxSpec{
			ResourceAudit: agentzv1alpha1.ResourceAudit{
				CreatedByUserID:      access.claims.UserID,
				LastModifiedByUserID: access.claims.UserID,
			},
			Packages:          ptr.Deref(req.Packages, []string{}),
			AllowedHosts:      allowedHosts,
			MCPConnectionRefs: mcpConnectionRefs,
			Skills:            resourceReferencesToCRD(skills),
			Inference:         sandboxInferenceFromAPI(req.Inference),
		},
	}
	if req.Guardrails != nil {
		sandbox.Spec.Guardrails = *req.Guardrails
	}
	fields, err = s.validateSandboxDependencies(r.Context(), access, sandbox)
	if err != nil {
		s.rejectSandbox(w, r, access, name, failed, internalSandboxError(err))
		return
	}
	if len(fields) > 0 {
		s.rejectSandbox(w, r, access, name, failed, invalidSandboxRequest(fields...))
		return
	}

	if err := s.k8sClient.Create(r.Context(), sandbox); err != nil {
		s.rejectSandbox(w, r, access, name, failed, mapKubeHTTPError("create sandbox", err))
		return
	}
	err = s.createSandboxEventTrail(r.Context(), access, name, gatewaydb.EventTrailResultSucceeded)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}

	actors, err := s.resourceActors(r.Context(), sandbox.Spec.CreatedByUserID, sandbox.Spec.LastModifiedByUserID)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	apiutil.WriteJSON(w, http.StatusCreated, sandboxFromCRD(*sandbox, false, access, actors))
}

// DeleteSandbox handles DELETE /api/sandbox/{sandboxName}.
func (s *Service) DeleteSandbox(w http.ResponseWriter, r *http.Request, sandboxName gatewayapi.SandboxName, params gatewayapi.DeleteSandboxParams) {
	name := strings.TrimSpace(sandboxName)
	if name == "" {
		apiutil.WriteError(w, r, invalidSandboxRequest(gatewayapi.FieldError{Field: "name", Message: "required"}))
		return
	}
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.resolveSandboxAccess(r.Context(), workspaceID, name, authorization.OperationDeleteSandbox)
	if apiErr != nil {
		s.rejectSandbox(w, r, access, name, access.failureResult(), apiErr)
		return
	}
	failed := gatewaydb.EventTrailResultFailed
	conflict, err := s.selectedOrganizationResourceConflict(r.Context(), access, agentzv1alpha1.OrganizationResourceKindSandbox, name)
	if err != nil {
		s.rejectSandbox(w, r, access, name, failed, internalSandboxError(err))
		return
	}
	if conflict != nil {
		s.rejectSandbox(w, r, access, name, failed, conflict)
		return
	}

	// Scope resolution needs Namespace and Workspace reads outside the usage cache.
	agentNames, err := sandboxutil.ReferencingAgentNames(r.Context(), s.k8sClient, access.namespace, name)
	if err != nil {
		s.rejectSandbox(w, r, access, name, failed, internalSandboxError(fmt.Errorf("check sandbox references: %w", err)))
		return
	}
	if len(agentNames) > 0 {
		referenced := apiutil.NewError(
			http.StatusConflict, "sandbox_referenced", "sandbox is referenced by agent "+agentNames[0], errBadRequest,
		)
		s.rejectSandbox(w, r, access, name, failed, referenced)
		return
	}
	access, apiErr = s.resolveSandboxAccess(r.Context(), workspaceID, name, authorization.OperationDeleteSandbox)
	if apiErr != nil {
		s.rejectSandbox(w, r, access, name, access.failureResult(), apiErr)
		return
	}

	sandbox := &agentzv1alpha1.Sandbox{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: access.namespace}}
	if err := s.k8sClient.Delete(r.Context(), sandbox); err != nil {
		s.rejectSandbox(w, r, access, name, failed, mapKubeHTTPError("delete sandbox", err))
		return
	}
	err = s.createSandboxEventTrail(r.Context(), access, name, gatewaydb.EventTrailResultSucceeded)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// UpdateSandbox handles PUT /api/sandbox/{sandboxName}.
func (s *Service) UpdateSandbox(w http.ResponseWriter, r *http.Request, sandboxName gatewayapi.SandboxName, params gatewayapi.UpdateSandboxParams) {
	var req gatewayapi.UpdateSandboxRequest
	if !decodeJSONBody(w, r, &req, false) {
		return
	}

	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	name := strings.TrimSpace(sandboxName)
	access, apiErr := s.resolveSandboxAccess(r.Context(), workspaceID, name, authorization.OperationUpdateSandbox)
	if apiErr != nil {
		s.rejectSandbox(w, r, access, name, access.failureResult(), apiErr)
		return
	}
	failed := gatewaydb.EventTrailResultFailed
	fields := validateUpdateSandboxRequest(req, workspaceID != "")
	if len(fields) > 0 {
		s.rejectSandbox(w, r, access, name, failed, invalidSandboxRequest(fields...))
		return
	}
	allowedHosts, apiErr := sandboxAllowedHosts(req.AllowedHosts)
	if apiErr != nil {
		s.rejectSandbox(w, r, access, name, failed, apiErr)
		return
	}
	mcpConnectionRefs := sandboxMCPConnectionRefs(req.McpConnectionRefs)
	skills, fields, err := s.validateSkillRefs(r.Context(), access.namespace, req.Skills)
	if err != nil {
		s.rejectSandbox(w, r, access, name, failed, internalSandboxError(err))
		return
	}
	fields = append(fields, s.validateSandboxMCPConnections(r.Context(), access.namespace, mcpConnectionRefs)...)
	if len(fields) > 0 {
		s.rejectSandbox(w, r, access, name, failed, invalidSandboxRequest(fields...))
		return
	}
	access, apiErr = s.resolveSandboxAccess(r.Context(), workspaceID, name, authorization.OperationUpdateSandbox)
	if apiErr != nil {
		s.rejectSandbox(w, r, access, name, access.failureResult(), apiErr)
		return
	}
	assignment := req.Guardrails
	if assignment == nil {
		current := &agentzv1alpha1.Sandbox{}
		key := ctrlclient.ObjectKey{Name: name, Namespace: access.namespace}
		if err := s.k8sClient.Get(r.Context(), key, current); err != nil {
			apiutil.WriteError(w, r, mapKubeHTTPError("get sandbox", err))
			return
		}
		assignment = &current.Spec.Guardrails
	}
	inference := sandboxInferenceFromAPI(req.Inference)
	dependencies := &agentzv1alpha1.Sandbox{
		ObjectMeta: metav1.ObjectMeta{Namespace: access.namespace},
		Spec: agentzv1alpha1.SandboxSpec{
			Guardrails:        *assignment,
			MCPConnectionRefs: mcpConnectionRefs,
			Skills:            resourceReferencesToCRD(skills),
			Inference:         inference,
		},
	}
	fields, err = s.validateSandboxDependencies(r.Context(), access, dependencies)
	if err != nil {
		s.rejectSandbox(w, r, access, name, failed, internalSandboxError(err))
		return
	}
	if len(fields) > 0 {
		s.rejectSandbox(w, r, access, name, failed, invalidSandboxRequest(fields...))
		return
	}

	var updated *agentzv1alpha1.Sandbox
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		sandbox := &agentzv1alpha1.Sandbox{}
		key := ctrlclient.ObjectKey{Name: name, Namespace: access.namespace}
		if err := s.k8sClient.Get(r.Context(), key, sandbox); err != nil {
			return err
		}
		sandbox.Spec.Packages = req.Packages
		sandbox.Spec.AllowedHosts = allowedHosts
		sandbox.Spec.MCPConnectionRefs = mcpConnectionRefs
		sandbox.Spec.Skills = resourceReferencesToCRD(skills)
		sandbox.Spec.Inference = inference
		if req.Guardrails != nil {
			sandbox.Spec.Guardrails = *req.Guardrails
		}
		sandbox.Spec.LastModifiedByUserID = access.claims.UserID
		if err := s.k8sClient.Update(r.Context(), sandbox); err != nil {
			return err
		}
		updated = sandbox
		return nil
	})
	if err != nil {
		s.rejectSandbox(w, r, access, name, failed, mapKubeHTTPError("update sandbox", err))
		return
	}

	// Scope resolution needs Namespace and Workspace reads outside the usage cache.
	agentNames, err := sandboxutil.ReferencingAgentNames(r.Context(), s.k8sClient, access.namespace, updated.Name)
	if err != nil {
		s.rejectSandbox(w, r, access, name, failed, internalSandboxError(fmt.Errorf("check sandbox references: %w", err)))
		return
	}
	err = s.createSandboxEventTrail(r.Context(), access, name, gatewaydb.EventTrailResultSucceeded)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	actors, err := s.resourceActors(r.Context(), updated.Spec.CreatedByUserID, updated.Spec.LastModifiedByUserID)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, sandboxFromCRD(*updated, len(agentNames) > 0, access, actors))
}

// sandboxAllowedHosts canonicalises egress hosts and drops duplicates.
func sandboxAllowedHosts(entries []string) ([]string, *apiutil.APIError) {
	hosts := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for i, entry := range entries {
		host, err := sandboxutil.ParseHost(entry)
		if err != nil {
			message := fmt.Sprintf("allowedHosts[%d]: %v", i, err)
			return nil, invalidSandboxRequest(gatewayapi.FieldError{Field: "allowed_hosts", Message: message})
		}
		if _, ok := seen[host.Value]; ok {
			continue
		}
		seen[host.Value] = struct{}{}
		hosts = append(hosts, host.Value)
	}
	return hosts, nil
}

func sandboxMCPConnectionRefs(refs []gatewayapi.MCPConnectionRef) []agentzv1alpha1.MCPConnectionRef {
	out := make([]agentzv1alpha1.MCPConnectionRef, 0, len(refs))
	for _, ref := range refs {
		tools := make([]agentzv1alpha1.SandboxMCPTool, 0, len(ref.Tools))
		for _, tool := range ref.Tools {
			tools = append(tools, agentzv1alpha1.SandboxMCPTool{Name: tool.Name, RequireConsent: tool.RequireConsent})
		}
		out = append(out, agentzv1alpha1.MCPConnectionRef{
			ResourceReference: agentzv1alpha1.ResourceReference{
				Scope: agentzv1alpha1.ResourceScope(ref.Scope),
				Name:  ref.Name,
			},
			Tools: tools,
		})
	}
	return out
}

func sandboxFromCRD(sb agentzv1alpha1.Sandbox, referenced bool, access resourceAccess, actors map[string]gatewayapi.ResourceActor) gatewayapi.Sandbox {
	packages := []string{}
	if sb.Spec.Packages != nil {
		packages = sb.Spec.Packages
	}
	allowedHosts := []string{}
	if sb.Spec.AllowedHosts != nil {
		allowedHosts = sb.Spec.AllowedHosts
	}
	mcpConnectionRefs := make([]gatewayapi.MCPConnectionRef, 0, len(sb.Spec.MCPConnectionRefs))
	for _, ref := range sb.Spec.MCPConnectionRefs {
		tools := make([]gatewayapi.MCPConnectionToolRef, 0, len(ref.Tools))
		for _, tool := range ref.Tools {
			tools = append(tools, gatewayapi.MCPConnectionToolRef{Name: tool.Name, RequireConsent: tool.RequireConsent})
		}
		mcpConnectionRefs = append(mcpConnectionRefs, gatewayapi.MCPConnectionRef{
			Scope: gatewayapi.ResourceScope(ref.Scope),
			Name:  ref.Name,
			Tools: tools,
		})
	}
	out := gatewayapi.Sandbox{
		Scope:             resourceScope(access.workspaceID),
		Name:              sb.Name,
		Guardrails:        &sb.Spec.Guardrails,
		CreatedBy:         actors[sb.Spec.CreatedByUserID],
		LastModifiedBy:    actors[sb.Spec.LastModifiedByUserID],
		Packages:          packages,
		AllowedHosts:      allowedHosts,
		McpConnectionRefs: mcpConnectionRefs,
		Skills:            resourceReferencesFromCRD(sb.Spec.Skills),
		CreatedAt:         sb.CreationTimestamp.Time,
		Inference:         sandboxInferenceToAPI(sb.Spec.Inference),
	}
	scope := authorization.Scope{
		OrganizationID: access.claims.OrganizationID,
		WorkspaceID:    access.workspaceID,
	}
	creator := sb.Spec.CreatedByUserID == access.claims.UserID &&
		access.effective.Allows(scope, authorization.OperationCreateSandbox)
	out.CanModify = access.effective.Allows(scope, authorization.OperationUpdateSandbox) || creator
	out.CanDelete = access.effective.Allows(scope, authorization.OperationDeleteSandbox) || creator
	out.Metadata.PackageCount = int32(len(packages))
	out.Metadata.AllowedHostCount = int32(len(allowedHosts))
	out.Metadata.SkillCount = int32(len(sb.Spec.Skills))
	out.Metadata.ReferencedByAgent = referenced
	out.Environment.State = gatewayapi.SandboxEnvironmentBuilding
	condition := apimeta.FindStatusCondition(sb.Status.Conditions, agentzv1alpha1.SandboxConditionEnvironmentReady)
	if condition != nil && condition.ObservedGeneration == sb.Generation {
		out.Environment.Message = condition.Message
		switch condition.Reason {
		case agentzv1alpha1.SandboxReasonEnvironmentBuilt:
			out.Environment.State = gatewayapi.SandboxEnvironmentReady
		case agentzv1alpha1.SandboxReasonEnvironmentBuildFailed:
			out.Environment.State = gatewayapi.SandboxEnvironmentFailed
		}
	}
	return out
}

func sandboxInferenceFromAPI(value gatewayapi.SandboxInference) agentzv1alpha1.SandboxInference {
	ref := func(model gatewayapi.SandboxInferenceModelRef) agentzv1alpha1.InferenceModelRef {
		return agentzv1alpha1.InferenceModelRef{
			Scope:    agentzv1alpha1.ResourceScope(model.Scope),
			Provider: model.Provider,
			Model:    model.Model,
		}
	}
	out := agentzv1alpha1.SandboxInference{
		Models:       make([]agentzv1alpha1.InferenceModelRef, 0, len(value.Models)),
		DefaultModel: ref(value.DefaultModel),
	}
	for _, model := range value.Models {
		out.Models = append(out.Models, ref(model))
	}
	if value.SmallModel != nil {
		out.SmallModel = new(ref(*value.SmallModel))
	}
	if value.AttachmentModel != nil {
		out.AttachmentModel = new(ref(*value.AttachmentModel))
	}
	return out
}

func sandboxInferenceToAPI(value agentzv1alpha1.SandboxInference) gatewayapi.SandboxInference {
	ref := func(model agentzv1alpha1.InferenceModelRef) gatewayapi.SandboxInferenceModelRef {
		return gatewayapi.SandboxInferenceModelRef{
			Scope:    gatewayapi.ResourceScope(model.Scope),
			Provider: model.Provider,
			Model:    model.Model,
		}
	}
	out := gatewayapi.SandboxInference{
		Models:       make([]gatewayapi.SandboxInferenceModelRef, 0, len(value.Models)),
		DefaultModel: ref(value.DefaultModel),
	}
	for _, model := range value.Models {
		out.Models = append(out.Models, ref(model))
	}
	if value.SmallModel != nil {
		out.SmallModel = new(ref(*value.SmallModel))
	}
	if value.AttachmentModel != nil {
		out.AttachmentModel = new(ref(*value.AttachmentModel))
	}
	return out
}

func validateCreateSandboxRequest(req gatewayapi.CreateSandboxRequest, workspace bool) (string, []gatewayapi.FieldError) {
	name := strings.TrimSpace(req.Name)
	fields := validateSandboxName(name)
	fields = append(fields, validateSandboxInferenceScopes(req.Inference, workspace)...)
	if req.McpConnectionRefs != nil {
		fields = append(fields, validateMCPConnectionRefList(*req.McpConnectionRefs, workspace)...)
	}
	return name, fields
}

func validateUpdateSandboxRequest(req gatewayapi.UpdateSandboxRequest, workspace bool) []gatewayapi.FieldError {
	fields := validateSandboxInferenceScopes(req.Inference, workspace)
	return append(fields, validateMCPConnectionRefList(req.McpConnectionRefs, workspace)...)
}

func validateSandboxInferenceScopes(inference gatewayapi.SandboxInference, workspace bool) []gatewayapi.FieldError {
	if workspace {
		return []gatewayapi.FieldError{}
	}

	fields := []gatewayapi.FieldError{}
	for i, model := range inference.Models {
		if model.Scope == gatewayapi.ResourceScopeOrganisation {
			continue
		}
		fields = append(fields, gatewayapi.FieldError{
			Field:   fmt.Sprintf("inference.models[%d].scope", i),
			Message: "workspace scope is not available in Organisation scope",
		})
	}
	if inference.DefaultModel.Scope != gatewayapi.ResourceScopeOrganisation {
		fields = append(fields, gatewayapi.FieldError{
			Field:   "inference.default_model.scope",
			Message: "workspace scope is not available in Organisation scope",
		})
	}
	invalidSmallModel := inference.SmallModel != nil &&
		inference.SmallModel.Scope != gatewayapi.ResourceScopeOrganisation
	if invalidSmallModel {
		fields = append(fields, gatewayapi.FieldError{
			Field:   "inference.small_model.scope",
			Message: "workspace scope is not available in Organisation scope",
		})
	}
	invalidAttachmentModel := inference.AttachmentModel != nil &&
		inference.AttachmentModel.Scope != gatewayapi.ResourceScopeOrganisation
	if invalidAttachmentModel {
		fields = append(fields, gatewayapi.FieldError{
			Field:   "inference.attachment_model.scope",
			Message: "workspace scope is not available in Organisation scope",
		})
	}
	return fields
}

func validateSandboxName(name string) []gatewayapi.FieldError {
	fields := []gatewayapi.FieldError{}
	if name == "" {
		fields = append(fields, gatewayapi.FieldError{Field: "name", Message: "required"})
	}
	if len(name) > 32 {
		fields = append(fields, gatewayapi.FieldError{Field: "name", Message: "must be at most 32 characters"})
	}
	if errs := validation.IsDNS1123Label(name); name != "" && len(errs) > 0 {
		fields = append(fields, gatewayapi.FieldError{Field: "name", Message: "must be a valid DNS label"})
	}
	return fields
}

func validateMCPConnectionRefList(refs []gatewayapi.MCPConnectionRef, workspace bool) []gatewayapi.FieldError {
	fields := []gatewayapi.FieldError{}
	seen := map[gatewayapi.ResourceReference]int{}
	for i, ref := range refs {
		if !workspace && ref.Scope != gatewayapi.ResourceScopeOrganisation {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("mcp_connection_refs[%d].scope", i),
				Message: "workspace scope is not available in Organisation scope",
			})
			continue
		}
		if ref.Name == "" {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("mcp_connection_refs[%d].name", i),
				Message: "must not be empty",
			})
			continue
		}
		key := gatewayapi.ResourceReference{Scope: ref.Scope, Name: ref.Name}
		if first, ok := seen[key]; ok {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("mcp_connection_refs[%d].name", i),
				Message: fmt.Sprintf("duplicate value %q first seen at index %d", ref.Name, first),
			})
			continue
		}
		seen[key] = i

		if len(ref.Tools) == 0 {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("mcp_connection_refs[%d].tools", i),
				Message: "must contain at least one tool",
			})
			continue
		}

		seenTools := map[string]int{}
		for toolIndex, tool := range ref.Tools {
			if tool.Name == "" {
				fields = append(fields, gatewayapi.FieldError{
					Field:   fmt.Sprintf("mcp_connection_refs[%d].tools[%d].name", i, toolIndex),
					Message: "must not be empty",
				})
				continue
			}
			if firstToolIndex, ok := seenTools[tool.Name]; ok {
				fields = append(fields, gatewayapi.FieldError{
					Field:   fmt.Sprintf("mcp_connection_refs[%d].tools[%d].name", i, toolIndex),
					Message: fmt.Sprintf("duplicate value %q first seen at index %d", tool.Name, firstToolIndex),
				})
				continue
			}
			seenTools[tool.Name] = toolIndex
		}
	}
	return fields
}

func (s *Service) validateSandboxMCPConnections(ctx context.Context, current string, refs []agentzv1alpha1.MCPConnectionRef) []gatewayapi.FieldError {
	fields := []gatewayapi.FieldError{}
	for i, ref := range refs {
		ns, err := scope.SelectedNamespace(ctx, s.k8sClient, current, scope.Selection{
			Scope: ref.Scope,
			Kind:  agentzv1alpha1.OrganizationResourceKindMCPConnection,
			Name:  ref.Name,
		})
		if err != nil {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("mcp_connection_refs[%d].scope", i),
				Message: "scope is not available from the selected Sandbox scope",
			})
			continue
		}
		conn := &agentzv1alpha1.MCPConnection{}
		key := ctrlclient.ObjectKey{Namespace: ns, Name: ref.Name}
		err = s.k8sClient.Get(ctx, key, conn)
		if apierrors.IsNotFound(err) {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("mcp_connection_refs[%d].name", i),
				Message: fmt.Sprintf("mcp connection %q was not found", ref.Name),
			})
			continue
		}
		if err != nil {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("mcp_connection_refs[%d].name", i),
				Message: fmt.Sprintf("failed to load mcp connection %q", ref.Name),
			})
			continue
		}
		if !conn.Status.ToolCatalogReady {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("mcp_connection_refs[%d].tools", i),
				Message: fmt.Sprintf("mcp connection %q tool catalog is not ready", ref.Name),
			})
			continue
		}

		toolNames := make(map[string]struct{}, len(conn.Status.Tools))
		for _, tool := range conn.Status.Tools {
			toolName := strings.TrimSpace(tool.Name)
			if toolName == "" {
				continue
			}
			toolNames[toolName] = struct{}{}
		}
		for toolIndex, tool := range ref.Tools {
			if _, ok := toolNames[tool.Name]; ok {
				continue
			}
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("mcp_connection_refs[%d].tools[%d].name", i, toolIndex),
				Message: fmt.Sprintf("tool %q is not exposed by mcp connection %q", tool.Name, ref.Name),
			})
		}
	}
	return fields
}

func (s *Service) validateSandboxDependencies(ctx context.Context, access resourceAccess, sandbox *agentzv1alpha1.Sandbox) ([]gatewayapi.FieldError, error) {
	_, err := guardrails.Resolve(ctx, s.k8sClient, access.namespace, sandbox.Spec.Guardrails)
	if err != nil {
		return []gatewayapi.FieldError{{Field: "guardrails", Message: err.Error()}}, nil
	}
	fields := []gatewayapi.FieldError{}
	workspaceScope := authorization.Scope{
		OrganizationID: access.claims.OrganizationID,
		WorkspaceID:    access.workspaceID,
	}
	organizationScope := authorization.Scope{OrganizationID: access.claims.OrganizationID}
	allowsRead := func(scope agentzv1alpha1.ResourceScope, operation authorization.Operation) bool {
		if scope == agentzv1alpha1.ResourceScopeWorkspace {
			return access.workspaceID != "" && access.effective.Allows(workspaceScope, operation)
		}
		return access.effective.Allows(workspaceScope, operation) ||
			access.effective.Allows(organizationScope, operation)
	}
	for i, ref := range sandbox.Spec.Skills {
		if allowsRead(ref.Scope, authorization.OperationListSkills) {
			continue
		}
		fields = append(fields, gatewayapi.FieldError{
			Field:   fmt.Sprintf("skills[%d]", i),
			Message: "effective Skill read permission is required in the referenced scope",
		})
	}
	for i, ref := range sandbox.Spec.MCPConnectionRefs {
		if allowsRead(ref.Scope, authorization.OperationGetMCPConnection) {
			continue
		}
		fields = append(fields, gatewayapi.FieldError{
			Field:   fmt.Sprintf("mcp_connection_refs[%d]", i),
			Message: "effective MCP Connection read permission is required in the referenced scope",
		})
	}
	for i, ref := range sandbox.Spec.Inference.Models {
		ns, err := scope.Namespace(ctx, s.k8sClient, access.namespace, ref.Scope)
		if err != nil {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("inference.models[%d].scope", i),
				Message: "scope is not available from the selected Sandbox scope",
			})
			continue
		}
		if ref.Provider == agentzv1alpha1.InferencePoolProvider {
			poolScope := organizationScope
			if ref.Scope == agentzv1alpha1.ResourceScopeWorkspace {
				poolScope = workspaceScope
			}
			if !access.effective.Allows(poolScope, authorization.OperationGetInferencePool) {
				fields = append(fields, gatewayapi.FieldError{
					Field:   fmt.Sprintf("inference.models[%d]", i),
					Message: "effective Inference Pool read permission is required in the referenced scope",
				})
				continue
			}
			pool := &agentzv1alpha1.InferencePool{}
			err = s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Namespace: ns, Name: ref.Model}, pool)
			if apierrors.IsNotFound(err) {
				fields = append(fields, gatewayapi.FieldError{
					Field:   fmt.Sprintf("inference.models[%d].model", i),
					Message: fmt.Sprintf("inference pool %q was not found", ref.Model),
				})
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("get inference pool %q: %w", ref.Model, err)
			}
			if !pool.DeletionTimestamp.IsZero() {
				fields = append(fields, gatewayapi.FieldError{
					Field:   fmt.Sprintf("inference.models[%d].model", i),
					Message: fmt.Sprintf("inference pool %q is being deleted", ref.Model),
				})
			}
			continue
		}
		ns, err = scope.SelectedNamespace(ctx, s.k8sClient, access.namespace, scope.Selection{
			Scope: ref.Scope,
			Kind:  agentzv1alpha1.OrganizationResourceKindInferenceProvider,
			Name:  ref.Provider,
		})
		if err != nil {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("inference.models[%d].scope", i),
				Message: "inference provider is not selected in the referenced scope",
			})
			continue
		}
		if !allowsRead(ref.Scope, authorization.OperationGetInferenceProvider) {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("inference.models[%d]", i),
				Message: "effective Inference Provider read permission is required in the referenced scope",
			})
			continue
		}
		provider := &agentzv1alpha1.InferenceProvider{}
		err = s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Namespace: ns, Name: ref.Provider}, provider)
		if apierrors.IsNotFound(err) {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("inference.models[%d].provider", i),
				Message: fmt.Sprintf("inference provider %q was not found", ref.Provider),
			})
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("get inference provider %q: %w", ref.Provider, err)
		}
		if !provider.DeletionTimestamp.IsZero() {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("inference.models[%d].provider", i),
				Message: fmt.Sprintf("inference provider %q is being deleted", ref.Provider),
			})
			continue
		}
		if provider.Spec.Kind == agentzv1alpha1.InferenceProviderKindClaudeSubscription {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("inference.models[%d].provider", i),
				Message: "Claude subscriptions are only available to external Claude agents",
			})
			continue
		}
		modelFound := slices.ContainsFunc(provider.Spec.Models, func(model agentzv1alpha1.InferenceModel) bool {
			return model.ID == ref.Model
		})
		if !modelFound {
			fields = append(fields, gatewayapi.FieldError{
				Field:   fmt.Sprintf("inference.models[%d].model", i),
				Message: fmt.Sprintf("model %q is not enabled by inference provider %q", ref.Model, ref.Provider),
			})
		}
	}
	return fields, nil
}
