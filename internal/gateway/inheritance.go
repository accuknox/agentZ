package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// inheritedKind names one kind of Organisation resource a Workspace can
// select, in each of the vocabularies that refer to it.
type inheritedKind struct {
	kind     agentzv1alpha1.OrganizationResourceKind
	resource gatewaydb.PermissionResource
	apiType  gatewayapi.InheritedResourceType
	field    string
	object   ctrlclient.Object
}

var inheritedKinds = []inheritedKind{
	{
		kind:     agentzv1alpha1.OrganizationResourceKindGuardrailConnection,
		resource: gatewaydb.PermissionResourceGuardrailConnection,
		apiType:  gatewayapi.InheritedResourceTypeGuardrailConnection,
		field:    "selected_organization_resources.guardrail_connections",
		object:   &agentzv1alpha1.GuardrailConnection{},
	},
	{
		kind:     agentzv1alpha1.OrganizationResourceKindGuardrailPolicy,
		resource: gatewaydb.PermissionResourceGuardrailPolicy,
		apiType:  gatewayapi.InheritedResourceTypeGuardrailPolicy,
		field:    "selected_organization_resources.guardrail_policies",
		object:   &agentzv1alpha1.GuardrailPolicy{},
	},
	{
		kind:     agentzv1alpha1.OrganizationResourceKindSkill,
		resource: gatewaydb.PermissionResourceSkill,
		apiType:  gatewayapi.InheritedResourceTypeSkill,
		field:    "selected_organization_resources.skills",
		object:   &agentzv1alpha1.Skill{},
	},
	{
		kind:     agentzv1alpha1.OrganizationResourceKindSandbox,
		resource: gatewaydb.PermissionResourceSandbox,
		apiType:  gatewayapi.InheritedResourceTypeSandbox,
		field:    "selected_organization_resources.sandboxes",
		object:   &agentzv1alpha1.Sandbox{},
	},
	{
		kind:     agentzv1alpha1.OrganizationResourceKindMCPConnection,
		resource: gatewaydb.PermissionResourceMcpConnection,
		apiType:  gatewayapi.InheritedResourceTypeMCPConnection,
		field:    "selected_organization_resources.mcp_connections",
		object:   &agentzv1alpha1.MCPConnection{},
	},
	{
		kind:     agentzv1alpha1.OrganizationResourceKindInferenceProvider,
		resource: gatewaydb.PermissionResourceInferenceProvider,
		apiType:  gatewayapi.InheritedResourceTypeInferenceProvider,
		field:    "selected_organization_resources.inference_providers",
		object:   &agentzv1alpha1.InferenceProvider{},
	},
}

// ListWorkspaceInheritedResources handles GET
// /api/workspace/{workspaceId}/inherited-resource/{resourceType}.
func (s *Service) ListWorkspaceInheritedResources(w http.ResponseWriter, r *http.Request, workspaceID gatewayapi.WorkspaceIDPath, resourceType gatewayapi.InheritedResourceTypePath, params gatewayapi.ListWorkspaceInheritedResourcesParams) {
	_, workspace, apiErr := s.authorizeWorkspaceInheritance(r.Context(), workspaceID, "read")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	resources, err := s.workspaceInheritedResources(r.Context(), workspace, resourceType)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	byStatus := ptr.Deref(params.SortBy, "") == gatewayapi.ListWorkspaceInheritedResourcesParamsSortByInheritedResourceSortByStatus
	descending := ptr.Deref(params.SortOrder, "") == gatewayapi.ListWorkspaceInheritedResourcesParamsSortOrderInheritedResourceSortOrderDesc
	slices.SortFunc(resources, func(a, b gatewayapi.WorkspaceInheritedResource) int {
		order := cmp.Compare(a.Name, b.Name)
		if byStatus {
			order = cmp.Compare(string(a.Status), string(b.Status))
		}
		if descending {
			order = -order
		}
		if order != 0 {
			return order
		}
		return cmp.Compare(a.Name, b.Name)
	})
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListWorkspaceInheritedResourcesResponse{
		ResourceType: resourceType,
		Resources:    resources,
	})
}

// ReplaceWorkspaceInheritedResources handles PUT
// /api/workspace/{workspaceId}/inherited-resource/{resourceType}.
func (s *Service) ReplaceWorkspaceInheritedResources(w http.ResponseWriter, r *http.Request, workspaceID gatewayapi.WorkspaceIDPath, resourceType gatewayapi.InheritedResourceTypePath) {
	claims, workspace, apiErr := s.authorizeWorkspaceInheritance(r.Context(), workspaceID, "modify")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.ReplaceWorkspaceInheritedResourcesRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	names := slices.Clone(req.Names)
	for i := range names {
		names[i] = strings.TrimSpace(names[i])
	}
	slices.Sort(names)
	invalid := slices.Contains(names, "")
	for i := 1; i < len(names); i++ {
		if names[i-1] == names[i] {
			invalid = true
			break
		}
	}
	if invalid {
		s.recordWorkspaceInheritanceFailure(r, claims, workspaceID, resourceType)
		apiutil.WriteError(w, r, apiutil.BadRequest("resource names must be non-empty and unique", errBadRequest))
		return
	}

	resources, err := s.workspaceInheritedResources(r.Context(), workspace, resourceType)
	if err != nil {
		s.recordWorkspaceInheritanceFailure(r, claims, workspaceID, resourceType)
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	available := make(map[string]gatewayapi.WorkspaceInheritedResource, len(resources))
	for _, resource := range resources {
		available[resource.Name] = resource
	}
	for _, name := range names {
		if _, found := available[name]; found {
			continue
		}
		s.recordWorkspaceInheritanceFailure(r, claims, workspaceID, resourceType)
		field := gatewayapi.FieldError{Field: "names", Message: name + " was not found"}
		apiutil.WriteError(w, r, apiutil.BadRequest("selected Organisation resource was not found", errBadRequest, field))
		return
	}
	for _, resource := range resources {
		deselected := resource.Selected && !slices.Contains(names, resource.Name)
		if !deselected || len(resource.Consumers) == 0 {
			continue
		}
		consumerNames := make([]string, 0, len(resource.Consumers))
		for _, consumer := range resource.Consumers {
			consumerNames = append(consumerNames, fmt.Sprintf("%s %s", consumer.Kind, consumer.Name))
		}
		s.recordWorkspaceInheritanceFailure(r, claims, workspaceID, resourceType)
		message := resource.Name + " is consumed by " + strings.Join(consumerNames, ", ")
		title := "an inherited resource is still consumed"
		apiutil.WriteError(w, r, apiutil.NewFieldError(http.StatusConflict, "resource_consumed", title, errBadRequest, "names", message))
		return
	}

	previous, err := s.workspaceResourceSelection(r.Context(), workspaceID, claims.OrganizationID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	next := previous
	kind, _, mapped := inheritedResourceKind(resourceType)
	if !mapped {
		apiutil.WriteError(w, r, apiutil.BadRequest("unknown inherited resource type", errBadRequest))
		return
	}
	next.Set(kind, names)
	if err := s.updateWorkspaceResourceSelection(r.Context(), workspace, next); err != nil {
		s.recordWorkspaceInheritanceFailure(r, claims, workspaceID, resourceType)
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	err = s.persistWorkspaceResourceSelection(r.Context(), claims, workspaceID, resourceType, names)
	if err != nil {
		compensationErr := s.updateWorkspaceResourceSelection(r.Context(), workspace, previous)
		apiutil.WriteError(w, r, apiutil.RequestFailed(errors.Join(err, compensationErr)))
		return
	}
	resources, err = s.workspaceInheritedResources(r.Context(), workspace, resourceType)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListWorkspaceInheritedResourcesResponse{
		ResourceType: resourceType,
		Resources:    resources,
	})
}

func (s *Service) authorizeWorkspaceInheritance(ctx context.Context, workspaceID, action string) (gatewayClaims, gatewaydb.Workspace, *apiutil.APIError) {
	claims, apiErr := externalWorkspaceClaims(ctx)
	if apiErr != nil {
		return gatewayClaims{}, gatewaydb.Workspace{}, apiErr
	}
	allowed, err := s.db.queries.GatewayIsActiveSuperadmin(ctx, gatewaydb.GatewayIsActiveSuperadminParams{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		return gatewayClaims{}, gatewaydb.Workspace{}, apiutil.RequestFailed(fmt.Errorf("authorize Workspace inheritance: %w", err))
	}
	workspace, getErr := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             workspaceID,
		OrganizationID: claims.OrganizationID,
	})
	if !allowed || getErr != nil {
		if action == "modify" {
			_ = createWorkspaceEventTrail(ctx, s.db.queries, workspaceEventTrail{
				organizationID: claims.OrganizationID,
				workspaceID:    workspaceID,
				actorType:      gatewaydb.EventTrailActorUser,
				actorID:        claims.UserID,
				action:         "workspace.inheritance.modify",
				result:         gatewaydb.EventTrailResultDenied,
			})
		}
		if !allowed {
			return gatewayClaims{}, gatewaydb.Workspace{}, apiutil.Forbidden(
				"Superadmin authority is required",
				errors.New("workspace inheritance requires Superadmin authority"),
			)
		}
		if errors.Is(getErr, pgx.ErrNoRows) {
			return gatewayClaims{}, gatewaydb.Workspace{}, workspaceNotFound(workspaceID)
		}
		return gatewayClaims{}, gatewaydb.Workspace{}, apiutil.RequestFailed(fmt.Errorf("get Workspace inheritance: %w", getErr))
	}
	return claims, workspace, nil
}

func (s *Service) workspaceResourceSelection(ctx context.Context, workspaceID, organizationID string) (agentzv1alpha1.SelectedOrganizationResources, error) {
	rows, err := s.db.queries.GatewayListWorkspaceInheritedResources(ctx, gatewaydb.GatewayListWorkspaceInheritedResourcesParams{
		WorkspaceID:    workspaceID,
		OrganizationID: organizationID,
	})
	if err != nil {
		return agentzv1alpha1.SelectedOrganizationResources{}, fmt.Errorf("list Workspace inheritance: %w", err)
	}
	selected := agentzv1alpha1.SelectedOrganizationResources{}
	for _, row := range rows {
		kind, mapped := databaseOrganizationResourceKind(row.Resource)
		if !mapped {
			return selected, fmt.Errorf("unknown persisted inherited resource type %q", row.Resource)
		}
		selected.Set(kind, append(selected.Names(kind), row.ResourceName))
	}
	return selected, nil
}

// inheritedSelection returns the Organisation resources of kind that the
// Workspace in access selected, with access rescoped to the Organisation.
func (s *Service) inheritedSelection(ctx context.Context, access resourceAccess, kind agentzv1alpha1.OrganizationResourceKind) (map[string]struct{}, resourceAccess, error) {
	selected, err := s.selectedOrganizationResourceNames(ctx, access.workspaceID, access.organizationID, kind)
	access.workspaceID = ""
	access.namespace = agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, access.organizationID)
	return selected, access, err
}

func (s *Service) selectedOrganizationResourceNames(ctx context.Context, workspaceID, organizationID string, kind agentzv1alpha1.OrganizationResourceKind) (map[string]struct{}, error) {
	selected, err := s.workspaceResourceSelection(ctx, workspaceID, organizationID)
	if err != nil {
		return nil, err
	}
	names := selected.Names(kind)
	out := make(map[string]struct{}, len(names))
	for _, name := range names {
		out[name] = struct{}{}
	}
	return out, nil
}

func inheritedResourceKind(resourceType gatewayapi.InheritedResourceType) (agentzv1alpha1.OrganizationResourceKind, gatewaydb.PermissionResource, bool) {
	for _, item := range inheritedKinds {
		if resourceType == item.apiType {
			return item.kind, item.resource, true
		}
	}
	return "", "", false
}

func databaseOrganizationResourceKind(resource gatewaydb.PermissionResource) (agentzv1alpha1.OrganizationResourceKind, bool) {
	for _, item := range inheritedKinds {
		if resource == item.resource {
			return item.kind, true
		}
	}
	return "", false
}

func (s *Service) updateWorkspaceResourceSelection(ctx context.Context, row gatewaydb.Workspace, selected agentzv1alpha1.SelectedOrganizationResources) error {
	workspace := &agentzv1alpha1.Workspace{}
	err := s.kube.authorityReader().Get(ctx, ctrlclient.ObjectKey{Name: row.Namespace}, workspace)
	if err != nil {
		return fmt.Errorf("get Workspace resource selection: %w", err)
	}
	workspace.Spec.SelectedOrganizationResources = selected
	if err := s.kube.client.Update(ctx, workspace); err != nil {
		return fmt.Errorf("update Workspace resource selection: %w", err)
	}
	return nil
}

func (s *Service) persistWorkspaceResourceSelection(ctx context.Context, claims gatewayClaims, workspaceID string, resourceType gatewayapi.InheritedResourceType, names []string) error {
	tx, err := s.db.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin Workspace inheritance update: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := gatewaydb.New(tx)
	_, err = q.GatewayLockActiveWorkspace(ctx, gatewaydb.GatewayLockActiveWorkspaceParams{
		ID:             workspaceID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		return fmt.Errorf("lock Workspace inheritance: %w", err)
	}
	_, resource, mapped := inheritedResourceKind(resourceType)
	if !mapped {
		return fmt.Errorf("unknown inherited resource type %q", resourceType)
	}
	_, err = q.GatewayDeleteWorkspaceInheritedResources(ctx, gatewaydb.GatewayDeleteWorkspaceInheritedResourcesParams{
		WorkspaceID:    workspaceID,
		OrganizationID: claims.OrganizationID,
		Resource:       resource,
	})
	if err != nil {
		return fmt.Errorf("replace Workspace inheritance: %w", err)
	}
	_, err = q.GatewayInsertWorkspaceInheritedResources(ctx, gatewaydb.GatewayInsertWorkspaceInheritedResourcesParams{
		WorkspaceID:    workspaceID,
		OrganizationID: claims.OrganizationID,
		Resource:       resource,
		ResourceNames:  names,
	})
	if err != nil {
		return fmt.Errorf("replace Workspace inheritance: %w", err)
	}
	err = createWorkspaceEventTrail(ctx, q, workspaceEventTrail{
		organizationID: claims.OrganizationID,
		workspaceID:    workspaceID,
		actorType:      gatewaydb.EventTrailActorUser,
		actorID:        claims.UserID,
		action:         "workspace.inheritance.modify",
		result:         gatewaydb.EventTrailResultSucceeded,
		after: []gatewayapi.EventTrailField{
			{Field: gatewayapi.EventTrailFieldName, Value: string(resourceType)},
		},
	})
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit Workspace inheritance update: %w", err)
	}
	return nil
}

func (s *Service) recordWorkspaceInheritanceFailure(r *http.Request, claims gatewayClaims, workspaceID string, resourceType gatewayapi.InheritedResourceType) {
	err := createWorkspaceEventTrail(context.WithoutCancel(r.Context()), s.db.queries, workspaceEventTrail{
		organizationID: claims.OrganizationID,
		workspaceID:    workspaceID,
		actorType:      gatewaydb.EventTrailActorUser,
		actorID:        claims.UserID,
		action:         "workspace.inheritance.modify",
		result:         gatewaydb.EventTrailResultFailed,
		after: []gatewayapi.EventTrailField{
			{Field: gatewayapi.EventTrailFieldName, Value: string(resourceType)},
		},
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "event trail failed Workspace inheritance mutation", slog.Any("err", err))
	}
}

func (s *Service) validateOrganizationResourceSelection(ctx context.Context, organizationID string, selected agentzv1alpha1.SelectedOrganizationResources) ([]gatewayapi.FieldError, error) {
	namespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID)
	fields := []gatewayapi.FieldError{}
	for _, item := range inheritedKinds {
		seen := map[string]struct{}{}
		for i, name := range selected.Names(item.kind) {
			if strings.TrimSpace(name) == "" {
				fields = append(fields, gatewayapi.FieldError{
					Field:   fmt.Sprintf("%s[%d]", item.field, i),
					Message: "must not be blank",
				})
				continue
			}
			if _, duplicate := seen[name]; duplicate {
				fields = append(fields, gatewayapi.FieldError{
					Field:   fmt.Sprintf("%s[%d]", item.field, i),
					Message: "must be unique",
				})
				continue
			}
			seen[name] = struct{}{}
			key := ctrlclient.ObjectKey{Namespace: namespace, Name: name}
			err := s.kube.client.Get(ctx, key, item.object.DeepCopyObject().(ctrlclient.Object))
			if ctrlclient.IgnoreNotFound(err) != nil {
				return nil, fmt.Errorf("validate selected Organisation resource: %w", err)
			}
			if err != nil {
				fields = append(fields, gatewayapi.FieldError{
					Field:   fmt.Sprintf("%s[%d]", item.field, i),
					Message: "was not found",
				})
			}
		}
	}
	return fields, nil
}

func insertWorkspaceResourceSelection(ctx context.Context, q gatewaydb.Querier, workspaceID, organizationID string, selected agentzv1alpha1.SelectedOrganizationResources) error {
	for _, item := range inheritedKinds {
		names := selected.Names(item.kind)
		inserted, err := q.GatewayInsertWorkspaceInheritedResources(ctx, gatewaydb.GatewayInsertWorkspaceInheritedResourcesParams{
			WorkspaceID:    workspaceID,
			OrganizationID: organizationID,
			Resource:       item.resource,
			ResourceNames:  names,
		})
		if err != nil {
			return fmt.Errorf("insert Workspace inherited %s: %w", item.resource, err)
		}
		if inserted != int64(len(names)) {
			return fmt.Errorf("insert Workspace inherited %s: selection changed", item.resource)
		}
	}
	return nil
}

func (s *Service) selectedOrganizationResourceConflict(ctx context.Context, access resourceAccess, kind agentzv1alpha1.OrganizationResourceKind, name string) (*apiutil.APIError, error) {
	if access.workspaceID != "" {
		return nil, nil
	}
	var resource gatewaydb.PermissionResource
	for _, item := range inheritedKinds {
		if item.kind == kind {
			resource = item.resource
			break
		}
	}
	if resource == "" {
		return nil, fmt.Errorf("unknown Organisation resource kind %q", kind)
	}
	rows, err := s.db.queries.GatewayListWorkspacesSelectingOrganizationResource(
		ctx,
		gatewaydb.GatewayListWorkspacesSelectingOrganizationResourceParams{
			OrganizationID: access.organizationID,
			Resource:       resource,
			ResourceName:   name,
		},
	)
	if err != nil {
		return nil, fmt.Errorf("list Workspaces selecting Organisation resource: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	workspaces := make([]string, 0, len(rows))
	for _, row := range rows {
		workspaces = append(workspaces, row.Name+" ("+row.ID+")")
	}
	field := gatewayapi.FieldError{
		Field:   "name",
		Message: "selected by Workspaces: " + strings.Join(workspaces, ", "),
	}
	message := "Organisation resource is selected by one or more Workspaces"
	return apiutil.NewError(http.StatusConflict, "resource_inherited", message, errBadRequest, field), nil
}

func (s *Service) workspaceInheritedResources(ctx context.Context, workspace gatewaydb.Workspace, resourceType gatewayapi.InheritedResourceType) ([]gatewayapi.WorkspaceInheritedResource, error) {
	selected, err := s.workspaceResourceSelection(ctx, workspace.ID, workspace.OrganizationID)
	if err != nil {
		return nil, err
	}
	kind, _, mapped := inheritedResourceKind(resourceType)
	if !mapped {
		return nil, fmt.Errorf("unknown inherited resource type %q", resourceType)
	}
	selectedNames := selected.Names(kind)
	organizationNamespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, workspace.OrganizationID)
	inOrganization := ctrlclient.InNamespace(organizationNamespace)
	resources := []gatewayapi.WorkspaceInheritedResource{}
	appendResource := func(name string, status gatewayapi.ResourceLifecycle, message string) {
		resource := gatewayapi.WorkspaceInheritedResource{
			Name:      name,
			Status:    status,
			Selected:  slices.Contains(selectedNames, name),
			Consumers: []gatewayapi.InheritedResourceConsumer{},
		}
		if message != "" {
			resource.Message = &message
		}
		resources = append(resources, resource)
	}
	switch resourceType {
	case gatewayapi.InheritedResourceTypeGuardrailConnection:
		list := &agentzv1alpha1.GuardrailConnectionList{}
		if err := s.kube.client.List(ctx, list, inOrganization); err != nil {
			return nil, err
		}
		for _, item := range list.Items {
			state := gatewayapi.ResourceLifecycleAccepted
			if item.Status.State == "Error" {
				state = gatewayapi.ResourceLifecycleError
			}
			appendResource(item.Name, state, item.Status.Message)
		}
	case gatewayapi.InheritedResourceTypeGuardrailPolicy:
		list := &agentzv1alpha1.GuardrailPolicyList{}
		if err := s.kube.client.List(ctx, list, inOrganization); err != nil {
			return nil, err
		}
		for _, item := range list.Items {
			state := gatewayapi.ResourceLifecycleAccepted
			if item.Status.State == "Error" {
				state = gatewayapi.ResourceLifecycleError
			}
			appendResource(item.Name, state, item.Status.Message)
		}
	case gatewayapi.InheritedResourceTypeSkill:
		var list agentzv1alpha1.SkillList
		err := s.kube.client.List(ctx, &list, inOrganization)
		if err != nil {
			return nil, fmt.Errorf("list Organisation Skills: %w", err)
		}
		for _, item := range list.Items {
			appendResource(item.Name, gatewayapi.ResourceLifecycleReady, "")
		}
	case gatewayapi.InheritedResourceTypeSandbox:
		var list agentzv1alpha1.SandboxList
		err := s.kube.client.List(ctx, &list, inOrganization)
		if err != nil {
			return nil, fmt.Errorf("list Organisation Sandboxes: %w", err)
		}
		for _, item := range list.Items {
			status := gatewayapi.ResourceLifecycleNotReady
			if item.Status.InferenceReady {
				status = gatewayapi.ResourceLifecycleReady
			}
			appendResource(item.Name, status, "")
		}
	case gatewayapi.InheritedResourceTypeMCPConnection:
		var list agentzv1alpha1.MCPConnectionList
		err := s.kube.client.List(ctx, &list, inOrganization)
		if err != nil {
			return nil, fmt.Errorf("list Organisation MCP Connections: %w", err)
		}
		for _, item := range list.Items {
			mcpStatus, _, message := s.mcpConnectionStatus(item)
			var status gatewayapi.ResourceLifecycle
			switch mcpStatus {
			case gatewayapi.MCPConnectionLifecycleAccepted:
				status = gatewayapi.ResourceLifecycleAccepted
			case gatewayapi.MCPConnectionLifecycleReady:
				status = gatewayapi.ResourceLifecycleReady
			case gatewayapi.MCPConnectionLifecycleError:
				status = gatewayapi.ResourceLifecycleError
			default:
				return nil, fmt.Errorf("unknown MCP connection lifecycle %q", mcpStatus)
			}
			appendResource(item.Name, status, message)
		}
	case gatewayapi.InheritedResourceTypeInferenceProvider:
		var list agentzv1alpha1.InferenceProviderList
		err := s.kube.client.List(ctx, &list, inOrganization)
		if err != nil {
			return nil, fmt.Errorf("list Organisation Inference Providers: %w", err)
		}
		for _, item := range list.Items {
			status := gatewayapi.ResourceLifecycleNotReady
			switch item.Status.State {
			case agentzv1alpha1.InferenceProviderStateAccepted:
				status = gatewayapi.ResourceLifecycleAccepted
			case agentzv1alpha1.InferenceProviderStateReady:
				status = gatewayapi.ResourceLifecycleReady
			case agentzv1alpha1.InferenceProviderStateDegraded:
				status = gatewayapi.ResourceLifecycleDegraded
			}
			var message string
			if status == gatewayapi.ResourceLifecycleDegraded {
				for _, condition := range item.Status.Conditions {
					if condition.Status == metav1.ConditionFalse {
						message = strings.TrimSpace(condition.Message)
						break
					}
				}
			}
			appendResource(item.Name, status, message)
		}
	default:
		return nil, fmt.Errorf("unknown inherited resource type %q", resourceType)
	}

	consumers, err := s.inheritedResourceConsumers(ctx, workspace, resourceType)
	if err != nil {
		return nil, err
	}
	for i := range resources {
		if resourceConsumers, ok := consumers[resources[i].Name]; ok {
			resources[i].Consumers = resourceConsumers
		}
		if len(resources[i].Consumers) > 0 {
			reason := "Unselecting is blocked while this resource has consumers"
			resources[i].DisabledReason = &reason
		}
	}
	return resources, nil
}

func (s *Service) inheritedResourceConsumers(ctx context.Context, workspace gatewaydb.Workspace, resourceType gatewayapi.InheritedResourceType) (map[string][]gatewayapi.InheritedResourceConsumer, error) {
	consumers := map[string][]gatewayapi.InheritedResourceConsumer{}
	add := func(name string, kind gatewayapi.InheritedResourceConsumerKind, consumerName string) {
		consumer := gatewayapi.InheritedResourceConsumer{Kind: kind, Name: consumerName}
		if !slices.Contains(consumers[name], consumer) {
			consumers[name] = append(consumers[name], consumer)
		}
	}
	var agents agentzv1alpha1.AgentList
	err := s.kube.client.List(ctx, &agents, ctrlclient.InNamespace(workspace.Namespace))
	if err != nil {
		return nil, fmt.Errorf("list inherited resource Agent consumers: %w", err)
	}
	var sandboxes agentzv1alpha1.SandboxList
	err = s.kube.client.List(ctx, &sandboxes, ctrlclient.InNamespace(workspace.Namespace))
	if err != nil {
		return nil, fmt.Errorf("list inherited resource Sandbox consumers: %w", err)
	}
	for _, agent := range agents.Items {
		isSandbox := resourceType == gatewayapi.InheritedResourceTypeSandbox
		usesOrganizationSandbox := agent.Spec.SandboxRef.Scope == agentzv1alpha1.ResourceScopeOrganisation
		if isSandbox && usesOrganizationSandbox {
			add(agent.Spec.SandboxRef.Name, "Agent", agent.Name)
		}
		if resourceType == gatewayapi.InheritedResourceTypeSkill {
			for _, ref := range agent.Spec.Skills {
				if ref.Scope == agentzv1alpha1.ResourceScopeOrganisation {
					add(ref.Name, "Agent", agent.Name)
				}
			}
		}
	}
	for _, sandbox := range sandboxes.Items {
		switch resourceType {
		case gatewayapi.InheritedResourceTypeGuardrailPolicy:
			for _, ref := range sandbox.Spec.Guardrails.Policies {
				if ref.Scope == agentzv1alpha1.ResourceScopeOrganisation {
					add(ref.Name, "Sandbox", sandbox.Name)
				}
			}
		case gatewayapi.InheritedResourceTypeSkill:
			for _, ref := range sandbox.Spec.Skills {
				if ref.Scope == agentzv1alpha1.ResourceScopeOrganisation {
					add(ref.Name, "Sandbox", sandbox.Name)
				}
			}
		case gatewayapi.InheritedResourceTypeMCPConnection:
			for _, ref := range sandbox.Spec.MCPConnectionRefs {
				if ref.Scope == agentzv1alpha1.ResourceScopeOrganisation {
					add(ref.Name, "Sandbox", sandbox.Name)
				}
			}
		case gatewayapi.InheritedResourceTypeInferenceProvider:
			for _, ref := range sandbox.Spec.Inference.Models {
				if ref.Scope == agentzv1alpha1.ResourceScopeOrganisation {
					add(ref.Provider, "Sandbox", sandbox.Name)
				}
			}
		}
	}
	if resourceType == gatewayapi.InheritedResourceTypeGuardrailConnection {
		policies := &agentzv1alpha1.GuardrailPolicyList{}
		err := s.kube.client.List(ctx, policies, ctrlclient.InNamespace(workspace.Namespace))
		if err != nil {
			return nil, err
		}
		for _, policy := range policies.Items {
			for _, check := range policy.Spec.Checks {
				inherited := check.Connection != nil && check.Connection.Scope == agentzv1alpha1.ResourceScopeOrganisation
				if inherited {
					add(check.Connection.Name, "Guardrail Policy", policy.Name)
				}
			}
		}
	}
	if resourceType == gatewayapi.InheritedResourceTypeGuardrailPolicy {
		params := gatewaydb.GatewayListExternalAgentGuardrailsParams{
			OrganizationID: workspace.OrganizationID,
			WorkspaceID:    workspace.ID,
		}
		assignments, err := s.db.queries.GatewayListExternalAgentGuardrails(ctx, params)
		if err != nil {
			return nil, err
		}
		for _, assignment := range assignments {
			for _, ref := range assignment.Policies {
				if ref.Scope == agentzv1alpha1.ResourceScopeOrganisation {
					add(ref.Name, gatewayapi.InheritedResourceConsumerKindExternalAgent, assignment.ClientID)
				}
			}
		}
	}
	if resourceType == gatewayapi.InheritedResourceTypeInferenceProvider {
		var pools agentzv1alpha1.InferencePoolList
		err := s.kube.client.List(ctx, &pools, ctrlclient.InNamespace(workspace.Namespace))
		if err != nil {
			return nil, fmt.Errorf("list inherited resource Pool consumers: %w", err)
		}
		for _, pool := range pools.Items {
			for _, ref := range pool.Spec.Members {
				if ref.Scope == agentzv1alpha1.ResourceScopeOrganisation {
					add(ref.Provider, "Inference Pool", pool.Name)
				}
			}
		}
	}
	return consumers, nil
}
