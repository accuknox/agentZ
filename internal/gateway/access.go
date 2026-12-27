/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	openapi_types "github.com/oapi-codegen/runtime/types"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/networkpolicy"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type resourceAccess struct {
	installationID string
	userID         string
	organizationID string
	effective      authorization.Effective
	namespace      string
	workspaceID    string
	workspaceType  gatewaydb.WorkspaceType
	owner          metav1.OwnerReference
	operation      authorization.Operation
	eventTarget    gatewaydb.EventTrailTarget
	eventAction    string
	authorized     bool
}

type resourceAccessRequest struct {
	configuration   bool
	requireCreator  func(context.Context, resourceAccess, string) *apiutil.APIError
	name            string
	resource        string
	eventTarget     gatewaydb.EventTrailTarget
	workspaceID     string
	operation       authorization.Operation
	creatorFallback authorization.Operation
	isCreator       func(context.Context, string, string) (bool, error)
	// nested authorizes an operation a handler performs besides the one its
	// route declares, so the route's bearer scope names another operation.
	nested bool
}

func (s *Service) resourceActors(ctx context.Context, userIDs ...string) (map[string]gatewayapi.ResourceActor, error) {
	actors := make(map[string]gatewayapi.ResourceActor, len(userIDs))
	for _, userID := range userIDs {
		actors[userID] = gatewayapi.ResourceActor{Id: userID}
	}
	if len(actors) == 0 {
		return actors, nil
	}

	ids := make([]string, 0, len(actors))
	for userID := range actors {
		ids = append(ids, userID)
	}
	rows, err := s.db.queries.GatewayListUsersByID(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list resource actors: %w", err)
	}
	for _, row := range rows {
		name := row.Name
		email := openapi_types.Email(row.Email)
		actor := gatewayapi.ResourceActor{Id: row.ID, Name: &name, Email: &email}
		if row.Image.Valid {
			actor.Image = &row.Image.String
		}
		actors[row.ID] = actor
	}
	return actors, nil
}

func (a resourceAccess) scope() authorization.Scope {
	return authorization.Scope{
		OrganizationID: a.organizationID,
		WorkspaceID:    a.workspaceID,
	}
}

func (a resourceAccess) allows(operation authorization.Operation) bool {
	return a.effective.Allows(a.scope(), operation)
}

// organization is the scope that a Workspace inherits resources from.
func (a resourceAccess) organization() resourceAccess {
	a.workspaceID = ""
	a.namespace = agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, a.organizationID)
	return a
}

// destinations admits private hosts only where the resource runs on a customer
// cluster, which makes the final check.
func (a resourceAccess) destinations() networkpolicy.Destinations {
	return networkpolicy.Destinations{Private: a.installationID != ""}
}

func (a resourceAccess) failureResult() gatewaydb.EventTrailResult {
	if a.authorized {
		return gatewaydb.EventTrailResultFailed
	}
	return gatewaydb.EventTrailResultDenied
}

func (s *Service) resolveResourceAccess(ctx context.Context, req resourceAccessRequest) (resourceAccess, *apiutil.APIError) {
	access := resourceAccess{operation: req.operation, eventTarget: req.eventTarget}
	claims, apiErr := externalWorkspaceClaims(ctx)
	if apiErr != nil {
		return access, apiErr
	}
	access.userID = claims.UserID
	access.organizationID = claims.OrganizationID
	if claims.WorkspaceID != req.workspaceID {
		return access, resourceForbidden(errors.New("selected Workspace does not match bearer claims"))
	}
	access.workspaceID = req.workspaceID

	expectedScope, mapped := req.operation.BearerScope()
	if !mapped {
		return access, resourceForbidden(fmt.Errorf("%s operation %q is unknown", req.resource, req.operation))
	}
	scopes, ok := ctx.Value(gatewayapi.GatewayBearerScopes).([]string)
	if !req.nested && (!ok || len(scopes) != 1 || scopes[0] != expectedScope) {
		return access, resourceForbidden(fmt.Errorf("%s operation mapping is missing, ambiguous, or unknown", req.resource))
	}

	subject := authorization.Subject{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	}
	effective, err := authorization.New(s.db.queries).Resolve(ctx, subject)
	if err != nil {
		return access, apiutil.Internal("unexpected server error", fmt.Errorf("resolve %s permissions: %w", req.resource, err))
	}
	access.effective = effective
	scope := authorization.Scope{
		OrganizationID: claims.OrganizationID,
		WorkspaceID:    req.workspaceID,
	}
	allowed := effective.Allows(scope, req.operation)
	creatorOnly := !allowed && req.creatorFallback != "" && req.isCreator != nil &&
		effective.Allows(scope, req.creatorFallback)
	if !allowed && !creatorOnly {
		return access, resourceForbidden(fmt.Errorf("effective %s permission is missing", req.resource))
	}

	auth, _ := requestAuthState(ctx)
	switch {
	case req.workspaceID == "" && auth.targetID != "":
		if !req.configuration {
			return access, targetUnsupported(fmt.Errorf("%s has no runtime on customer clusters", req.resource))
		}
		access.installationID = auth.targetID
		access.owner.UID = types.UID(auth.targetID)
	case req.workspaceID != "" && req.configuration:
		if _, apiErr := s.configurationPlacement(ctx, &access); apiErr != nil {
			return access, apiErr
		}
	}
	if access.installationID != "" {
		if creatorOnly {
			if req.requireCreator == nil {
				return access, resourceForbidden(errors.New("creator check unavailable"))
			}
			if apiErr := req.requireCreator(ctx, access, req.name); apiErr != nil {
				return access, apiErr
			}
		}
		access.authorized = true
		return access, nil
	}
	namespace, owner, apiErr := s.resolveResourceScope(ctx, claims.OrganizationID, req.workspaceID, req.resource)
	if apiErr != nil {
		return access, apiErr
	}
	access.namespace = namespace
	access.owner = owner

	if creatorOnly {
		creator, err := req.isCreator(ctx, access.namespace, claims.UserID)
		if err != nil {
			return access, mapKubeHTTPError(req.resource, err)
		}
		if !creator {
			return access, resourceForbidden(fmt.Errorf("%s creator privilege is missing", req.resource))
		}
	}

	access.authorized = true
	return access, nil
}

func (s *Service) resolveResourceScope(ctx context.Context, organizationID, workspaceID, resource string) (string, metav1.OwnerReference, *apiutil.APIError) {
	if workspaceID == "" {
		tenant, err := tenantObject(ctx)
		if err != nil {
			return "", metav1.OwnerReference{}, apiutil.Internal(
				"unexpected server error",
				fmt.Errorf("resolve Organisation %s scope: %w", resource, err),
			)
		}
		if tenant.Spec.OrganizationID != organizationID {
			err := errors.New("organisation identity does not match bearer claims")
			return "", metav1.OwnerReference{}, resourceForbidden(err)
		}
		return tenant.Status.Namespace, *metav1.NewControllerRef(tenant, agentzv1alpha1.SchemeGroupVersion.WithKind("Tenant")), nil
	}

	row, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             workspaceID,
		OrganizationID: organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", metav1.OwnerReference{}, workspaceNotFound(workspaceID)
	}
	if err != nil {
		err = fmt.Errorf("resolve Workspace %s scope: %w", resource, err)
		return "", metav1.OwnerReference{}, apiutil.Internal("unexpected server error", err)
	}
	return s.workspaceScope(ctx, row, resource)
}

// workspaceScope resolves a Hosted workspace to its namespace and owner.
func (s *Service) workspaceScope(ctx context.Context, row gatewaydb.Workspace, resource string) (string, metav1.OwnerReference, *apiutil.APIError) {
	notReady := func(cause error) (string, metav1.OwnerReference, *apiutil.APIError) {
		return "", metav1.OwnerReference{}, apiutil.NewError(http.StatusConflict, "workspace_not_ready", "Workspace is not ready", cause)
	}
	if row.InstallationID.Valid || row.DeletedAt.Valid || row.State != gatewaydb.WorkspaceStateReady {
		return notReady(fmt.Errorf("workspace %q state is %q", row.ID, row.State))
	}
	workspace := &agentzv1alpha1.Workspace{}
	err := s.kube.client.Get(ctx, ctrlclient.ObjectKey{Name: row.Namespace}, workspace)
	if err != nil {
		return notReady(fmt.Errorf("get Workspace %s scope: %w", resource, err))
	}
	valid := workspace.Spec.WorkspaceID == row.ID &&
		workspace.Spec.OrganizationID == row.OrganizationID &&
		workspace.Status.Namespace == row.Namespace
	if !valid {
		return notReady(fmt.Errorf("workspace %s scope identity is inconsistent", resource))
	}
	return row.Namespace, *metav1.NewControllerRef(workspace, agentzv1alpha1.SchemeGroupVersion.WithKind("Workspace")), nil
}

type resourceCapabilitySet struct {
	guardrailConnection gatewayapi.ResourceCapabilities
	guardrailPolicy     gatewayapi.ResourceCapabilities
	guardrailEvent      gatewayapi.ResourceCapabilities
	skill               gatewayapi.ResourceCapabilities
	mcp                 gatewayapi.ResourceCapabilities
	sandbox             gatewayapi.ResourceCapabilities
	inferenceProvider   gatewayapi.ResourceCapabilities
	inferencePool       gatewayapi.ResourceCapabilities
	apiKey              gatewayapi.ResourceCapabilities
	observability       gatewayapi.ResourceCapabilities
	externalAgent       gatewayapi.ResourceCapabilities
	canAuthorAgents     bool
}

func resourceScope(workspaceID string) gatewayapi.ResourceScope {
	if workspaceID == "" {
		return gatewayapi.ResourceScopeOrganisation
	}
	return gatewayapi.ResourceScopeWorkspace
}

func (s *Service) resolveResourceCapabilities(ctx context.Context, claims gatewayClaims, workspaceID string) (resourceCapabilitySet, error) {
	subject := authorization.Subject{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	}
	effective, err := authorization.New(s.db.queries).Resolve(ctx, subject)
	if err != nil {
		return resourceCapabilitySet{}, fmt.Errorf("resolve resource capabilities: %w", err)
	}
	return resourceCapabilities(effective, claims.OrganizationID, workspaceID), nil
}

func resourceCapabilities(effective authorization.Effective, organizationID, workspaceID string) resourceCapabilitySet {
	scope := authorization.Scope{OrganizationID: organizationID, WorkspaceID: workspaceID}
	capabilities := resourceCapabilitySet{}
	capabilities.guardrailConnection = gatewayapi.ResourceCapabilities{
		Read:   effective.Allows(scope, authorization.OperationListGuardrailConnections),
		Create: effective.Allows(scope, authorization.OperationCreateGuardrailConnection),
		Modify: effective.Allows(scope, authorization.OperationUpdateGuardrailConnection),
		Delete: effective.Allows(scope, authorization.OperationDeleteGuardrailConnection),
	}
	capabilities.guardrailPolicy = gatewayapi.ResourceCapabilities{
		Read:   effective.Allows(scope, authorization.OperationListGuardrailPolicies),
		Create: effective.Allows(scope, authorization.OperationCreateGuardrailPolicy),
		Modify: effective.Allows(scope, authorization.OperationUpdateGuardrailPolicy),
		Delete: effective.Allows(scope, authorization.OperationDeleteGuardrailPolicy),
	}
	capabilities.guardrailEvent = gatewayapi.ResourceCapabilities{
		Read: effective.Allows(scope, authorization.OperationListGuardrailEvents),
	}

	capabilities.skill = gatewayapi.ResourceCapabilities{
		Read:   effective.Allows(scope, authorization.OperationListSkills),
		Create: effective.Allows(scope, authorization.OperationCreateSkill),
		Modify: effective.Allows(scope, authorization.OperationUpdateSkill),
		Delete: effective.Allows(scope, authorization.OperationDeleteSkill),
	}
	capabilities.mcp = gatewayapi.ResourceCapabilities{
		Read:   effective.Allows(scope, authorization.OperationListMCPConnections),
		Create: effective.Allows(scope, authorization.OperationCreateMCPConnection),
		Delete: effective.Allows(scope, authorization.OperationDeleteMCPConnection),
	}
	capabilities.sandbox = gatewayapi.ResourceCapabilities{
		Read:   effective.Allows(scope, authorization.OperationListSandboxes),
		Create: effective.Allows(scope, authorization.OperationCreateSandbox),
		Modify: effective.Allows(scope, authorization.OperationUpdateSandbox),
		Delete: effective.Allows(scope, authorization.OperationDeleteSandbox),
	}
	capabilities.inferenceProvider = gatewayapi.ResourceCapabilities{
		Read:   effective.Allows(scope, authorization.OperationListInferenceProviders),
		Create: effective.Allows(scope, authorization.OperationCreateInferenceProvider),
		Modify: effective.Allows(scope, authorization.OperationUpdateInferenceProvider),
		Delete: effective.Allows(scope, authorization.OperationDeleteInferenceProvider),
	}
	if workspaceID != "" {
		delegate := effective.CanDelegate(scope, gatewaydb.PermissionResourceInferenceProvider) ||
			effective.CanDelegate(scope, gatewaydb.PermissionResourceMcpConnection)
		capabilities.externalAgent = gatewayapi.ResourceCapabilities{
			Read:   delegate,
			Create: delegate,
			Modify: delegate,
			Delete: delegate,
		}
		capabilities.canAuthorAgents = effective.Allows(scope, authorization.OperationCreateAgent)
		capabilities.inferencePool = gatewayapi.ResourceCapabilities{
			Read:   effective.Allows(scope, authorization.OperationListInferencePools),
			Create: effective.Allows(scope, authorization.OperationCreateInferencePool),
			Modify: effective.Allows(scope, authorization.OperationUpdateInferencePool),
			Delete: effective.Allows(scope, authorization.OperationDeleteInferencePool),
		}
		capabilities.observability = gatewayapi.ResourceCapabilities{
			Read: effective.Allows(scope, authorization.OperationReadObservability),
		}
		capabilities.apiKey = gatewayapi.ResourceCapabilities{
			Read:   effective.Allows(scope, authorization.OperationListAPIKeys),
			Create: effective.Allows(scope, authorization.OperationCreateAPIKey),
			Delete: effective.Allows(scope, authorization.OperationDeleteAPIKey),
		}
	}
	return capabilities
}

func resourceForbidden(cause error) *apiutil.APIError {
	return apiutil.Forbidden("request is not authorized for the selected scope", cause)
}

type scopedResource struct {
	name    string
	target  gatewaydb.EventTrailTarget
	create  authorization.Operation
	creator func(context.Context, ctrlclient.Reader, ctrlclient.ObjectKey) (string, error)
}

func creatorOf[T any, P interface {
	*T
	ctrlclient.Object
}](creator func(P) string) func(context.Context, ctrlclient.Reader, ctrlclient.ObjectKey) (string, error) {
	return func(ctx context.Context, reader ctrlclient.Reader, key ctrlclient.ObjectKey) (string, error) {
		obj := P(new(T))
		err := reader.Get(ctx, key, obj)
		return creator(obj), err
	}
}

var scopedResources = map[gatewaydb.PermissionResource]scopedResource{
	gatewaydb.PermissionResourceSandbox: {
		name:    "Sandbox",
		target:  gatewaydb.EventTrailTargetSandbox,
		create:  authorization.OperationCreateSandbox,
		creator: creatorOf(func(o *agentzv1alpha1.Sandbox) string { return o.Spec.CreatedByUserID }),
	},
	gatewaydb.PermissionResourceSkill: {
		name:    "Skill",
		target:  gatewaydb.EventTrailTargetSkill,
		create:  authorization.OperationCreateSkill,
		creator: creatorOf(func(o *agentzv1alpha1.Skill) string { return o.Spec.CreatedByUserID }),
	},
	gatewaydb.PermissionResourceInferenceProvider: {
		name:    "Inference Provider",
		target:  gatewaydb.EventTrailTargetInferenceProvider,
		create:  authorization.OperationCreateInferenceProvider,
		creator: creatorOf(func(o *agentzv1alpha1.InferenceProvider) string { return o.Spec.CreatedByUserID }),
	},
	gatewaydb.PermissionResourceInferencePool: {
		name:    "Inference Pool",
		target:  gatewaydb.EventTrailTargetInferencePool,
		create:  authorization.OperationCreateInferencePool,
		creator: creatorOf(func(o *agentzv1alpha1.InferencePool) string { return o.Spec.CreatorUserID }),
	},
	gatewaydb.PermissionResourceMcpConnection: {
		name:    "MCP Connection",
		target:  gatewaydb.EventTrailTargetMcpConnection,
		create:  authorization.OperationCreateMCPConnection,
		creator: creatorOf(func(o *agentzv1alpha1.MCPConnection) string { return o.Spec.CreatedByUserID }),
	},
}

// configurationAccess authorizes work on a resource that can also run on a
// customer cluster, where requireCreator identifies who created it.
func (s *Service) configurationAccess(ctx context.Context, workspaceID, name string, operation authorization.Operation, nested bool, requireCreator func(context.Context, resourceAccess, string) *apiutil.APIError) (resourceAccess, *apiutil.APIError) {
	req, apiErr := s.scopedAccessRequest(workspaceID, name, operation)
	if apiErr != nil {
		return resourceAccess{operation: operation}, apiErr
	}
	req.configuration = true
	req.name = name
	req.nested = nested
	req.requireCreator = requireCreator
	return s.resolveResourceAccess(ctx, req)
}

func (s *Service) scopedAccessRequest(workspaceID, name string, operation authorization.Operation) (resourceAccessRequest, *apiutil.APIError) {
	resource, action, _ := operation.Permission()
	spec, ok := scopedResources[resource]
	organisationPool := resource == gatewaydb.PermissionResourceInferencePool && workspaceID == ""
	if !ok || organisationPool {
		return resourceAccessRequest{}, resourceForbidden(fmt.Errorf("invalid scope for %q", operation))
	}
	req := resourceAccessRequest{
		resource:    spec.name,
		eventTarget: spec.target,
		workspaceID: workspaceID,
		operation:   operation,
	}
	mutation := action == gatewaydb.PermissionActionModify || action == gatewaydb.PermissionActionDelete
	if name != "" && mutation {
		req.creatorFallback = spec.create
		req.isCreator = func(ctx context.Context, namespace, user string) (bool, error) {
			creator, err := spec.creator(ctx, s.kube.client, ctrlclient.ObjectKey{Namespace: namespace, Name: name})
			return creator == user, err
		}
	}
	return req, nil
}

// auditAction names the operation in the event trail.
func (access resourceAccess) auditAction() string {
	_, action, _ := access.operation.Permission()
	switch access.operation {
	case authorization.OperationReauthenticateMCPConnection:
		action = "reauthenticate"
	case authorization.OperationUpdateAgent:
		action = gatewaydb.PermissionActionModify
	case authorization.OperationDeleteAgent:
		action = gatewaydb.PermissionActionDelete
	}
	return cmp.Or(access.eventAction, string(action), "unmapped")
}

func (s *Service) recordResourceEvent(ctx context.Context, access resourceAccess, id string, result gatewaydb.EventTrailResult) error {
	return s.createResourceEventTrail(ctx, access, access.eventTarget, id, access.auditAction(), result)
}

func listScopedWithInherited[T any](ctx context.Context, s *Service, access resourceAccess, kind agentzv1alpha1.OrganizationResourceKind, list func(resourceAccess, map[string]struct{}) ([]T, error), readOnly func(*T)) ([]T, error) {
	local, err := list(access, nil)
	if err != nil || access.workspaceID == "" {
		return local, err
	}
	selected, err := s.selectedOrganizationResourceNames(ctx, access.workspaceID, access.organizationID, kind)
	if err != nil || len(selected) == 0 {
		return local, err
	}
	inherited, err := list(access.organization(), selected)
	if err != nil {
		return nil, err
	}
	for i := range inherited {
		readOnly(&inherited[i])
	}
	return append(local, inherited...), nil
}

func (s *Service) rejectResource(w http.ResponseWriter, r *http.Request, access resourceAccess, id string, apiErr *apiutil.APIError) {
	apiutil.WriteError(w, r, s.recordRejection(r.Context(), access, id, apiErr))
}

// recordRejection records a refused resource mutation and returns the error to
// write. A refusal the event trail cannot record becomes an internal error, and
// a request without bearer claims has no organisation to record it under.
func (s *Service) recordRejection(ctx context.Context, access resourceAccess, id string, apiErr *apiutil.APIError) *apiutil.APIError {
	if access.organizationID == "" {
		return apiErr
	}
	if err := s.recordResourceEvent(ctx, access, id, access.failureResult()); err != nil {
		return apiutil.RequestFailed(errors.Join(apiErr.Cause, err))
	}
	return apiErr
}

func (s *Service) recordResourceSuccess(ctx context.Context, access resourceAccess, id string) *apiutil.APIError {
	err := s.recordResourceEvent(ctx, access, id, gatewaydb.EventTrailResultSucceeded)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	return nil
}

func (s *Service) createResourceEventTrail(ctx context.Context, access resourceAccess, target gatewaydb.EventTrailTarget, id, action string, result gatewaydb.EventTrailResult) error {
	params, err := resourceEvent(access, target, id, "", action, result)
	if err != nil {
		return err
	}
	if _, err := s.db.queries.GatewayCreateEventTrailEvent(ctx, params); err != nil {
		return fmt.Errorf("create %s event trail event: %w", target, err)
	}
	return nil
}

// resourceEvent describes a change to one resource. resourceID tells it apart
// from a later resource with the same name.
func resourceEvent(access resourceAccess, target gatewaydb.EventTrailTarget, id, resourceID, action string, result gatewaydb.EventTrailResult) (gatewaydb.GatewayCreateEventTrailEventParams, error) {
	category := string(target)
	identity := []gatewayapi.EventTrailField{{Field: gatewayapi.EventTrailFieldName, Value: id}}
	if resourceID != "" {
		identity = append(identity, gatewayapi.EventTrailField{
			Field: gatewayapi.EventTrailFieldResourceID,
			Value: resourceID,
		})
	}
	fields, err := json.Marshal(identity)
	if err != nil {
		return gatewaydb.GatewayCreateEventTrailEventParams{}, fmt.Errorf("encode %s event trail summary: %w", category, err)
	}
	return gatewaydb.GatewayCreateEventTrailEventParams{
		ID:             "event-trail-" + uuid.NewString(),
		OrganizationID: access.organizationID,
		WorkspaceID:    pgtype.Text{String: access.workspaceID, Valid: access.workspaceID != ""},
		ActorType:      gatewaydb.EventTrailActorUser,
		ActorID:        pgtype.Text{String: access.userID, Valid: true},
		TargetType:     target,
		TargetID:       id,
		Category:       category,
		Action:         category + "." + action,
		Result:         result,
		After:          fields,
	}, nil
}
