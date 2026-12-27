package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/sandboxutil"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// ListSandboxes handles GET /api/sandbox.
func (s *Service) ListSandboxes(w http.ResponseWriter, r *http.Request, params gatewayapi.ListSandboxesParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.sandboxAccess(r.Context(), workspaceID, "", authorization.OperationListSandboxes, false)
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

	refs := map[agentzv1alpha1.ResourceReference]bool{}
	var err error
	if access.installationID == "" {
		refs, err = sandboxutil.AgentReferences(r.Context(), s.kube.client, access.namespace)
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("list sandbox references: %w", err)))
		return
	}
	list := func(scope resourceAccess, selected map[string]struct{}) ([]gatewayapi.Sandbox, error) {
		if scope.installationID != "" {
			return s.listWorkerSandboxes(r.Context(), scope, selected)
		}
		sandboxes := &agentzv1alpha1.SandboxList{}
		err := s.kube.authorityReader().List(r.Context(), sandboxes, ctrlclient.InNamespace(scope.namespace))
		if err != nil {
			return nil, err
		}
		userIDs := make([]string, 0, len(sandboxes.Items)*2)
		visible := sandboxes.Items[:0]
		for _, item := range sandboxes.Items {
			if !configuration.Live(&item) {
				continue
			}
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
		sandboxScope := agentzv1alpha1.ResourceScope(resourceScope(scope.workspaceID))
		items := make([]gatewayapi.Sandbox, len(visible))
		for i, item := range visible {
			ref := agentzv1alpha1.ResourceReference{Scope: sandboxScope, Name: item.Name}
			items[i] = sandboxFromCRD(item, refs[ref], scope, actors)
		}
		return items, nil
	}
	readOnly := func(item *gatewayapi.Sandbox) {
		item.CanDelete = false
		item.CanModify = false
	}
	items, err := listScopedWithInherited(r.Context(), s, access, agentzv1alpha1.OrganizationResourceKindSandbox, list, readOnly)
	if err != nil && access.installationID != "" {
		failure := configurationError(err)
		if failure.Status == http.StatusServiceUnavailable && ptr.Deref(params.AllowSummary, false) {
			s.sandboxSummaries(w, r, access, offset, limit)
			return
		}
		apiutil.WriteError(w, r, failure)
		return
	}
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
	input := gatewayapi.UpdateSandboxRequest{
		Packages:          ptr.Deref(req.Packages, []string{}),
		AllowedHosts:      ptr.Deref(req.AllowedHosts, nil),
		Guardrails:        req.Guardrails,
		McpConnectionRefs: ptr.Deref(req.McpConnectionRefs, nil),
		Inference:         req.Inference,
		Skills:            ptr.Deref(req.Skills, nil),
	}
	s.writeSandbox(w, r, ptr.Deref(params.XAgentZWorkspaceID, ""), strings.TrimSpace(req.Name), params.IdempotencyKey, "", input)
}

// UpdateSandbox handles PUT /api/sandbox/{sandboxName}.
func (s *Service) UpdateSandbox(w http.ResponseWriter, r *http.Request, name gatewayapi.SandboxName, params gatewayapi.UpdateSandboxParams) {
	var req gatewayapi.UpdateSandboxRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if params.IfMatch == "" {
		apiutil.WriteError(w, r, configurationConflict())
		return
	}
	s.writeSandbox(w, r, ptr.Deref(params.XAgentZWorkspaceID, ""), name, params.IdempotencyKey, params.IfMatch, req)
}

func (s *Service) writeSandbox(w http.ResponseWriter, r *http.Request, workspaceID, name string, id uuid.UUID, revision string, req gatewayapi.UpdateSandboxRequest) {
	op := authorization.OperationUpdateSandbox
	code := http.StatusOK
	if revision == "" {
		op = authorization.OperationCreateSandbox
		code = http.StatusCreated
	}
	ctx := r.Context()
	a, apiErr := s.sandboxAccess(ctx, workspaceID, name, op, false)
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	fields := validateSandboxName(name)
	fields = append(fields, validateSandboxInferenceScopes(req.Inference, workspaceID != "")...)
	fields = append(fields, validateMCPConnectionRefList(req.McpConnectionRefs, workspaceID != "")...)
	if len(fields) > 0 {
		s.rejectResource(w, r, a, name, invalidRequest(fields...))
		return
	}
	hosts, apiErr := sandboxAllowedHosts(req.AllowedHosts, a.destinations())
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	spec := agentzv1alpha1.SandboxSpec{
		Packages:          req.Packages,
		AllowedHosts:      hosts,
		MCPConnectionRefs: sandboxMCPConnectionRefs(req.McpConnectionRefs),
		Skills:            resourceReferencesToCRD(req.Skills),
		Inference:         sandboxInferenceFromAPI(req.Inference),
	}
	if req.Guardrails != nil {
		spec.Guardrails = *req.Guardrails
	}
	if a.installationID == "" {
		fields, err := s.validateSkillRefs(ctx, a.namespace, req.Skills)
		if err != nil {
			s.rejectResource(w, r, a, name, apiutil.RequestFailed(err))
			return
		}
		fields = append(fields, s.validateSandboxMCPConnections(ctx, a.namespace, spec.MCPConnectionRefs)...)
		if len(fields) > 0 {
			s.rejectResource(w, r, a, name, invalidRequest(fields...))
			return
		}
	}
	fields, err := s.validateSandboxDependencies(ctx, a, &agentzv1alpha1.Sandbox{Spec: spec})
	if err != nil {
		s.rejectResource(w, r, a, name, apiutil.RequestFailed(err))
		return
	}
	if len(fields) > 0 {
		s.rejectResource(w, r, a, name, invalidRequest(fields...))
		return
	}
	data, err := json.Marshal(spec)
	if err != nil {
		s.rejectResource(w, r, a, name, apiutil.RequestFailed(err))
		return
	}
	write := &pb.SandboxWrite{SpecJson: data, PreserveGuardrails: req.Guardrails == nil}
	result, apiErr := s.saveSandbox(ctx, a, name, id, revision, write)
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	apiutil.WriteJSON(w, code, result)
}

// DeleteSandbox handles DELETE /api/sandbox/{sandboxName}.
func (s *Service) DeleteSandbox(w http.ResponseWriter, r *http.Request, name gatewayapi.SandboxName, params gatewayapi.DeleteSandboxParams) {
	ctx := r.Context()
	a, apiErr := s.sandboxAccess(ctx, ptr.Deref(params.XAgentZWorkspaceID, ""), name, authorization.OperationDeleteSandbox, false)
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	if fields := validateSandboxName(name); len(fields) > 0 {
		s.rejectResource(w, r, a, name, invalidRequest(fields...))
		return
	}
	row, apiErr := s.reserveConfigurationDelete(ctx, a, "Sandbox", name, params.IdempotencyKey, params.IfMatch)
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	apiErr = s.removeSandbox(ctx, a, row)
	if apiErr != nil && apiErr.Status == 503 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// sandboxAllowedHosts canonicalises egress hosts and drops duplicates.
func sandboxAllowedHosts(entries []string, allowed networkpolicy.Destinations) ([]string, *apiutil.APIError) {
	hosts := make([]string, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	var fields []gatewayapi.FieldError
	for _, entry := range entries {
		host, err := sandboxutil.ParseHost(entry, allowed)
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
		Revision:          configuration.Revision(&sb),
		State:             gatewayapi.SandboxSaved,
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
	creator := sb.Spec.CreatedByUserID == access.userID &&
		access.allows(authorization.OperationCreateSandbox)
	out.CanModify = access.allows(authorization.OperationUpdateSandbox) || creator
	out.CanDelete = access.allows(authorization.OperationDeleteSandbox) || creator
	out.Metadata.PackageCount = int32(len(packages))
	out.Metadata.AllowedHostCount = int32(len(allowedHosts))
	out.Metadata.SkillCount = int32(len(sb.Spec.Skills))
	out.Metadata.ReferencedByAgent = referenced
	out.Environment.State = gatewayapi.SandboxEnvironmentBuilding
	condition := apimeta.FindStatusCondition(sb.Status.Conditions, agentzv1alpha1.SandboxConditionEnvironmentReady)
	if condition != nil && condition.ObservedGeneration == sb.Generation {
		out.State = gatewayapi.SandboxApplying
		out.Environment.Message = condition.Message
		switch condition.Reason {
		case agentzv1alpha1.SandboxReasonEnvironmentBuilt:
			out.Environment.State = gatewayapi.SandboxEnvironmentReady
			if sb.Status.InferenceReady {
				out.State = gatewayapi.SandboxReady
			}
		case agentzv1alpha1.SandboxReasonEnvironmentBuildFailed:
			out.Environment.State = gatewayapi.SandboxEnvironmentFailed
			out.State = gatewayapi.SandboxFailed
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

func validateSandboxInferenceScopes(inference gatewayapi.SandboxInference, workspace bool) []gatewayapi.FieldError {
	fields := []gatewayapi.FieldError{}
	if workspace {
		return fields
	}
	check := func(field string, scope gatewayapi.ResourceScope) {
		if scope == gatewayapi.ResourceScopeOrganisation {
			return
		}
		fields = append(fields, gatewayapi.FieldError{
			Field:   field,
			Message: "workspace scope is not available in Organisation scope",
		})
	}
	for i, model := range inference.Models {
		check(fmt.Sprintf("inference.models[%d].scope", i), model.Scope)
	}
	check("inference.default_model.scope", inference.DefaultModel.Scope)
	if inference.SmallModel != nil {
		check("inference.small_model.scope", inference.SmallModel.Scope)
	}
	if inference.AttachmentModel != nil {
		check("inference.attachment_model.scope", inference.AttachmentModel.Scope)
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
	fields := []gatewayapi.FieldError{}
	organizationScope := authorization.Scope{OrganizationID: access.organizationID}
	allowsRead := func(scope agentzv1alpha1.ResourceScope, operation authorization.Operation) bool {
		if scope == agentzv1alpha1.ResourceScopeWorkspace {
			return access.workspaceID != "" && access.allows(operation)
		}
		return access.allows(operation) || access.effective.Allows(organizationScope, operation)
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
		if access.installationID != "" {
			allowed := allowsRead(ref.Scope, authorization.OperationGetInferenceProvider)
			if ref.Provider == agentzv1alpha1.InferencePoolProvider {
				allowed = ref.Scope == agentzv1alpha1.ResourceScopeWorkspace && access.allows(authorization.OperationGetInferencePool)
			}
			if !allowed {
				fields = append(fields, gatewayapi.FieldError{
					Field:   fmt.Sprintf("inference.models[%d]", i),
					Message: "Read permission is required in the referenced scope",
				})
			}
			continue
		}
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
				poolScope = access.scope()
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
