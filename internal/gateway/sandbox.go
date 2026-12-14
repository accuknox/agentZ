package gateway

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/sandboxutil"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// ListSandboxes handles GET /api/sandbox.
func (s *Service) ListSandboxes(w http.ResponseWriter, r *http.Request, params gatewayapi.ListSandboxesParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.resolveScopedAccess(r.Context(), workspaceID, "", authorization.OperationListSandboxes)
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

	refs, err := sandboxutil.ReferencedNames(r.Context(), s.kube.client, access.namespace)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("list sandbox references: %w", err)))
		return
	}
	list := func(scope resourceAccess, selected map[string]struct{}) ([]gatewayapi.Sandbox, error) {
		sandboxes := &agentzv1alpha1.SandboxList{}
		err := s.kube.client.List(r.Context(), sandboxes, ctrlclient.InNamespace(scope.namespace))
		if err != nil {
			return nil, err
		}
		userIDs := make([]string, 0, len(sandboxes.Items)*2)
		visible := sandboxes.Items[:0]
		for _, item := range sandboxes.Items {
			if _, ok := selected[item.Name]; selected != nil && !ok {
				continue
			}
			visible = append(visible, item)
			userIDs = append(userIDs, item.Spec.CreatedByUserID, item.Spec.LastModifiedByUserID)
		}
		actors, err := s.resourceActors(r.Context(), userIDs...)
		if err != nil {
			return nil, err
		}
		items := make([]gatewayapi.Sandbox, len(visible))
		for i, item := range visible {
			items[i] = sandboxFromCRD(item, refs[item.Name], scope, actors)
		}
		return items, nil
	}
	readOnly := func(item *gatewayapi.Sandbox) {
		item.CanDelete = false
		item.CanModify = false
	}
	items, err := listScopedWithInherited(r.Context(), s, access, agentzv1alpha1.OrganizationResourceKindSandbox, list, readOnly)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	byCreatedAt := ptr.Deref(params.SortBy, "") == gatewayapi.ListSandboxesParamsSortByResourceSortCreatedAt
	descending := ptr.Deref(params.SortOrder, "") == gatewayapi.ListSandboxesParamsSortOrderDesc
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

	page, next := offsetPage(items, offset, limit)
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListSandboxesResponse{
		Sandboxes:     page,
		NextPageToken: next,
	})
}

// CreateSandbox handles POST /api/sandbox.
func (s *Service) CreateSandbox(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateSandboxParams) {
	var req gatewayapi.CreateSandboxRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	name, fields := validateCreateSandboxRequest(req, workspaceID != "")
	access, apiErr := s.resolveScopedAccess(r.Context(), workspaceID, "", authorization.OperationCreateSandbox)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	if len(fields) > 0 {
		s.rejectResource(w, r, access, name, invalidRequest(fields...))
		return
	}
	skills, fields, err := s.validateSkillRefs(r.Context(), access.namespace, ptr.Deref(req.Skills, nil))
	if err != nil {
		s.rejectResource(w, r, access, name, apiutil.RequestFailed(err))
		return
	}
	if len(fields) > 0 {
		s.rejectResource(w, r, access, name, invalidRequest(fields...))
		return
	}
	allowedHosts, apiErr := sandboxAllowedHosts(ptr.Deref(req.AllowedHosts, nil))
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	mcpConnectionRefs := sandboxMCPConnectionRefs(ptr.Deref(req.McpConnectionRefs, nil))
	fields = s.validateSandboxMCPConnections(r.Context(), access.namespace, mcpConnectionRefs)
	if len(fields) > 0 {
		s.rejectResource(w, r, access, name, invalidRequest(fields...))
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
				CreatedByUserID:      access.userID,
				LastModifiedByUserID: access.userID,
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
		s.rejectResource(w, r, access, name, apiutil.RequestFailed(err))
		return
	}
	if len(fields) > 0 {
		s.rejectResource(w, r, access, name, invalidRequest(fields...))
		return
	}

	if err := s.kube.client.Create(r.Context(), sandbox); err != nil {
		s.rejectResource(w, r, access, name, mapKubeHTTPError("create sandbox", err))
		return
	}
	if apiErr := s.recordResourceSuccess(r.Context(), access, name); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	actors, err := s.resourceActors(r.Context(), sandbox.Spec.CreatedByUserID, sandbox.Spec.LastModifiedByUserID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusCreated, sandboxFromCRD(*sandbox, false, access, actors))
}

// DeleteSandbox handles DELETE /api/sandbox/{sandboxName}.
func (s *Service) DeleteSandbox(w http.ResponseWriter, r *http.Request, sandboxName gatewayapi.SandboxName, params gatewayapi.DeleteSandboxParams) {
	name := strings.TrimSpace(sandboxName)
	if name == "" {
		apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{Field: "name", Message: "required"}))
		return
	}
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.resolveScopedAccess(r.Context(), workspaceID, name, authorization.OperationDeleteSandbox)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	conflict, err := s.selectedOrganizationResourceConflict(r.Context(), access, agentzv1alpha1.OrganizationResourceKindSandbox, name)
	if err != nil {
		s.rejectResource(w, r, access, name, apiutil.RequestFailed(err))
		return
	}
	if conflict != nil {
		s.rejectResource(w, r, access, name, conflict)
		return
	}

	// Scope resolution needs Namespace and Workspace reads outside the usage cache.
	agentNames, err := sandboxutil.ReferencingAgentNames(r.Context(), s.kube.client, access.namespace, name)
	if err != nil {
		s.rejectResource(w, r, access, name, apiutil.RequestFailed(fmt.Errorf("check sandbox references: %w", err)))
		return
	}
	if len(agentNames) > 0 {
		message := "sandbox is referenced by agent " + agentNames[0]
		referenced := apiutil.NewError(http.StatusConflict, "sandbox_referenced", message, errBadRequest)
		s.rejectResource(w, r, access, name, referenced)
		return
	}
	access, apiErr = s.resolveScopedAccess(r.Context(), workspaceID, name, authorization.OperationDeleteSandbox)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}

	s.deleteScopedResource(w, r, access, name, &agentzv1alpha1.Sandbox{})
}

// UpdateSandbox handles PUT /api/sandbox/{sandboxName}.
func (s *Service) UpdateSandbox(w http.ResponseWriter, r *http.Request, sandboxName gatewayapi.SandboxName, params gatewayapi.UpdateSandboxParams) {
	var req gatewayapi.UpdateSandboxRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	name := strings.TrimSpace(sandboxName)
	access, apiErr := s.resolveScopedAccess(r.Context(), workspaceID, name, authorization.OperationUpdateSandbox)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	fields := validateUpdateSandboxRequest(req, workspaceID != "")
	if len(fields) > 0 {
		s.rejectResource(w, r, access, name, invalidRequest(fields...))
		return
	}
	allowedHosts, apiErr := sandboxAllowedHosts(req.AllowedHosts)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	mcpConnectionRefs := sandboxMCPConnectionRefs(req.McpConnectionRefs)
	skills, fields, err := s.validateSkillRefs(r.Context(), access.namespace, req.Skills)
	if err != nil {
		s.rejectResource(w, r, access, name, apiutil.RequestFailed(err))
		return
	}
	fields = append(fields, s.validateSandboxMCPConnections(r.Context(), access.namespace, mcpConnectionRefs)...)
	if len(fields) > 0 {
		s.rejectResource(w, r, access, name, invalidRequest(fields...))
		return
	}
	access, apiErr = s.resolveScopedAccess(r.Context(), workspaceID, name, authorization.OperationUpdateSandbox)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	assignment := req.Guardrails
	if assignment == nil {
		current := &agentzv1alpha1.Sandbox{}
		key := ctrlclient.ObjectKey{Name: name, Namespace: access.namespace}
		if err := s.kube.client.Get(r.Context(), key, current); err != nil {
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
		s.rejectResource(w, r, access, name, apiutil.RequestFailed(err))
		return
	}
	if len(fields) > 0 {
		s.rejectResource(w, r, access, name, invalidRequest(fields...))
		return
	}

	updated, err := patchScopedResource(r.Context(), &s.kube, access, name, func(sandbox *agentzv1alpha1.Sandbox) {
		sandbox.Spec.Packages = req.Packages
		sandbox.Spec.AllowedHosts = allowedHosts
		sandbox.Spec.MCPConnectionRefs = mcpConnectionRefs
		sandbox.Spec.Skills = resourceReferencesToCRD(skills)
		sandbox.Spec.Inference = inference
		if req.Guardrails != nil {
			sandbox.Spec.Guardrails = *req.Guardrails
		}
		sandbox.Spec.LastModifiedByUserID = access.userID
	})
	if err != nil {
		s.rejectResource(w, r, access, name, mapKubeHTTPError("update sandbox", err))
		return
	}

	// Scope resolution needs Namespace and Workspace reads outside the usage cache.
	agentNames, err := sandboxutil.ReferencingAgentNames(r.Context(), s.kube.client, access.namespace, updated.Name)
	if err != nil {
		s.rejectResource(w, r, access, name, apiutil.RequestFailed(fmt.Errorf("check sandbox references: %w", err)))
		return
	}
	if apiErr := s.recordResourceSuccess(r.Context(), access, name); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	actors, err := s.resourceActors(r.Context(), updated.Spec.CreatedByUserID, updated.Spec.LastModifiedByUserID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, sandboxFromCRD(*updated, len(agentNames) > 0, access, actors))
}

// sandboxAllowedHosts canonicalises egress hosts and drops duplicates.
func sandboxAllowedHosts(entries []string) ([]string, *apiutil.APIError) {
	hosts := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	var fields []gatewayapi.FieldError
	for _, entry := range entries {
		host, err := sandboxutil.ParseHost(entry)
		if err != nil {
			message := fmt.Sprintf("%s: %v", strings.TrimSpace(entry), err)
			fields = append(fields, gatewayapi.FieldError{Field: "allowed_hosts", Message: message})
			continue
		}
		if _, ok := seen[host.Value]; ok {
			continue
		}
		seen[host.Value] = struct{}{}
		hosts = append(hosts, host.Value)
	}
	if len(fields) > 0 {
		return nil, invalidRequest(fields...)
	}
	return hosts, nil
}

func sandboxMCPConnectionRefs(refs []gatewayapi.MCPConnectionRef) []agentzv1alpha1.MCPConnectionRef {
	out := make([]agentzv1alpha1.MCPConnectionRef, 0, len(refs))
	for _, ref := range refs {
		tools := make([]agentzv1alpha1.SandboxMCPTool, 0, len(ref.Tools))
		for _, tool := range ref.Tools {
			tools = append(tools, agentzv1alpha1.SandboxMCPTool{
				Name:           tool.Name,
				RequireConsent: tool.RequireConsent,
			})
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
			tools = append(tools, gatewayapi.MCPConnectionToolRef{
				Name:           tool.Name,
				RequireConsent: tool.RequireConsent,
			})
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
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	creator := sb.Spec.CreatedByUserID == access.userID &&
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
		ns, err := scope.SelectedNamespace(ctx, s.kube.client, current, scope.Selection{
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
		err = s.kube.client.Get(ctx, key, conn)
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
	_, err := guardrails.Resolve(ctx, s.kube.client, access.namespace, sandbox.Spec.Guardrails)
	if err != nil {
		return []gatewayapi.FieldError{{Field: "guardrails", Message: err.Error()}}, nil
	}
	fields := []gatewayapi.FieldError{}
	workspaceScope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	organizationScope := authorization.Scope{OrganizationID: access.organizationID}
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
		ns, err := scope.Namespace(ctx, s.kube.client, access.namespace, ref.Scope)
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
			err = s.kube.client.Get(ctx, ctrlclient.ObjectKey{Namespace: ns, Name: ref.Model}, pool)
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
		ns, err = scope.SelectedNamespace(ctx, s.kube.client, access.namespace, scope.Selection{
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
		err = s.kube.client.Get(ctx, ctrlclient.ObjectKey{Namespace: ns, Name: ref.Provider}, provider)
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
