package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	baoapi "github.com/openbao/openbao/api/v2"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/scope"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// ListGuardrailConnections lists scoped and explicitly inherited connections.
func (s *Service) ListGuardrailConnections(w http.ResponseWriter, r *http.Request, params gatewayapi.ListGuardrailConnectionsParams) {
	operation := authorization.OperationListGuardrailConnections
	access, _, apiErr := s.guardrailConnection(r.Context(), params.XAgentZWorkspaceID, "", operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	list := &api.GuardrailConnectionList{}
	err := s.kube.client.List(r.Context(), list, ctrlclient.InNamespace(access.namespace))
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("list guardrail providers", err))
		return
	}
	items := make([]gatewayapi.GuardrailConnection, 0, len(list.Items))
	for _, item := range list.Items {
		items = append(items, guardrailConnectionView(item, resourceScope(access.workspaceID), access))
	}
	if access.workspaceID != "" {
		workspace := &api.Workspace{}
		err := s.kube.client.Get(r.Context(), ctrlclient.ObjectKey{Name: access.namespace}, workspace)
		if err != nil {
			apiutil.WriteError(w, r, mapKubeHTTPError("get workspace", err))
			return
		}
		org := api.ScopeNamespace(api.ResourceScopeOrganisation, access.organizationID)
		for _, selected := range workspace.Spec.SelectedOrganizationResources.GuardrailConnections {
			item := &api.GuardrailConnection{}
			err := s.kube.client.Get(r.Context(), ctrlclient.ObjectKey{Namespace: org, Name: selected}, item)
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				apiutil.WriteError(w, r, mapKubeHTTPError("get inherited provider", err))
				return
			}
			items = append(items, guardrailConnectionView(*item, gatewayapi.ResourceScopeOrganisation, access))
		}
	}
	apiutil.WriteJSON(w, http.StatusOK, map[string][]gatewayapi.GuardrailConnection{"items": items})
}

// GetGuardrailConnection reads one owned connection.
func (s *Service) GetGuardrailConnection(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.GetGuardrailConnectionParams) {
	operation := authorization.OperationGetGuardrailConnection
	access, item, apiErr := s.guardrailConnection(r.Context(), params.XAgentZWorkspaceID, name, operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, guardrailConnectionView(*item, resourceScope(access.workspaceID), access))
}

// CreateGuardrailConnection creates a detector transport.
func (s *Service) CreateGuardrailConnection(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateGuardrailConnectionParams) {
	operation := authorization.OperationCreateGuardrailConnection
	access, item, apiErr := s.guardrailConnection(r.Context(), params.XAgentZWorkspaceID, "", operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.saveGuardrailConnection(w, r, access, item, "")
}

// UpdateGuardrailConnection updates a detector transport without exposing credentials.
func (s *Service) UpdateGuardrailConnection(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.UpdateGuardrailConnectionParams) {
	operation := authorization.OperationUpdateGuardrailConnection
	access, item, apiErr := s.guardrailConnection(r.Context(), params.XAgentZWorkspaceID, name, operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.saveGuardrailConnection(w, r, access, item, name)
}

// DeleteGuardrailConnection removes an unreferenced connection.
func (s *Service) DeleteGuardrailConnection(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.DeleteGuardrailConnectionParams) {
	operation := authorization.OperationDeleteGuardrailConnection
	access, item, apiErr := s.guardrailConnection(r.Context(), params.XAgentZWorkspaceID, name, operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	conflict, err := s.selectedOrganizationResourceConflict(r.Context(), access, api.OrganizationResourceKindGuardrailConnection, item.Name)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if conflict != nil {
		apiutil.WriteError(w, r, conflict)
		return
	}
	policies := &api.GuardrailPolicyList{}
	if err := s.kube.client.List(r.Context(), policies); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	for _, policy := range policies.Items {
		for _, check := range policy.Spec.Checks {
			if check.Connection == nil || check.Connection.Name != item.Name {
				continue
			}
			ns, err := scope.Namespace(r.Context(), s.kube.client, policy.Namespace, check.Connection.Scope)
			if err != nil {
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
				return
			}
			if ns == item.Namespace {
				message := "provider is referenced by policy " + policy.Name
				cause := errors.New("referenced guardrail provider")
				apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "resource_in_use", message, cause))
				return
			}
		}
	}
	err = s.kube.client.Delete(r.Context(), item)
	apiErr = s.recordGuardrailMutation(r.Context(), access, gatewaydb.EventTrailTargetGuardrailConnection, item.Name, err)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// guardrailConnection authorizes operation and reads the named connection
// from the API server. Without a name it returns an empty connection.
func (s *Service) guardrailConnection(ctx context.Context, workspaceID *string, name string, operation authorization.Operation) (resourceAccess, *api.GuardrailConnection, *apiutil.APIError) {
	access, apiErr := s.resolveResourceAccess(ctx, resourceAccessRequest{
		resource:    "Guardrail Provider",
		workspaceID: ptr.Deref(workspaceID, ""),
		operation:   operation,
	})
	item := &api.GuardrailConnection{}
	if apiErr != nil || name == "" {
		return access, item, apiErr
	}
	err := s.kube.authorityReader().Get(ctx, ctrlclient.ObjectKey{Namespace: access.namespace, Name: name}, item)
	if err != nil {
		return access, item, mapKubeHTTPError("get guardrail provider", err)
	}
	return access, item, nil
}

// saveGuardrailConnection creates item when name is empty and otherwise
// replaces the named connection.
func (s *Service) saveGuardrailConnection(w http.ResponseWriter, r *http.Request, access resourceAccess, item *api.GuardrailConnection, name string) {
	create := name == ""
	var input gatewayapi.GuardrailConnectionInput
	if apiErr := apiutil.DecodeJSONBody(r, &input, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if len(validation.IsDNS1123Label(input.Name)) > 0 || (!create && input.Name != name) {
		apiutil.WriteError(w, r, apiutil.BadRequest("name must be a valid immutable resource name", errBadRequest))
		return
	}
	spec := api.GuardrailConnectionSpec{
		ResourceAudit:      item.Spec.ResourceAudit,
		DisplayName:        input.DisplayName,
		Description:        ptr.Deref(input.Description, ""),
		Provider:           api.GuardrailProvider(input.Provider),
		Endpoint:           ptr.Deref(input.Endpoint, ""),
		Region:             ptr.Deref(input.Region, ""),
		SecretName:         item.Spec.SecretName,
		CredentialRevision: item.Spec.CredentialRevision,
	}
	if err := guardrails.ValidateConnection(spec); err != nil {
		apiutil.WriteError(w, r, apiutil.BadRequest(err.Error(), err))
		return
	}
	if create {
		existing := &api.GuardrailConnection{}
		err := s.kube.client.Get(r.Context(), ctrlclient.ObjectKey{Namespace: access.namespace, Name: input.Name}, existing)
		if err == nil {
			message := "guardrail provider already exists"
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "already_exists", message, errBadRequest))
			return
		}
		if !apierrors.IsNotFound(err) {
			apiutil.WriteError(w, r, mapKubeHTTPError("check provider name", err))
			return
		}
	}
	if !create && spec.Provider != item.Spec.Provider {
		apiutil.WriteError(w, r, apiutil.BadRequest("provider service is immutable", errBadRequest))
		return
	}
	credentialPath := ""
	if input.Credentials != nil {
		if s.baoKV == nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(errors.New("credential store is unavailable")))
			return
		}
		credentials := input.Credentials
		data := map[string]any{}
		switch spec.Provider {
		case "AccuKnox", "OpenAI", "Webhook":
			if strings.TrimSpace(ptr.Deref(credentials.ApiKey, "")) == "" {
				apiutil.WriteError(w, r, apiutil.BadRequest("a nonempty API key or bearer token is required", errBadRequest))
				return
			}
			data["token"] = *credentials.ApiKey
		case "Bedrock":
			missingAccessKey := strings.TrimSpace(ptr.Deref(credentials.AccessKeyId, "")) == ""
			missingSecretKey := strings.TrimSpace(ptr.Deref(credentials.SecretAccessKey, "")) == ""
			if missingAccessKey || missingSecretKey {
				message := "AWS credentials require both an access key ID and secret access key"
				apiutil.WriteError(w, r, apiutil.BadRequest(message, errBadRequest))
				return
			}
			data["accessKey"] = *credentials.AccessKeyId
			data["secretKey"] = *credentials.SecretAccessKey
			if credentials.SessionToken != nil {
				data["sessionToken"] = *credentials.SessionToken
			}
		case "ModelArmor":
			validJSON := credentials.GoogleCredentialsJson != nil && json.Valid([]byte(*credentials.GoogleCredentialsJson))
			if !validJSON {
				message := "Google credentials must be valid ADC credential JSON on a Model Armor provider"
				apiutil.WriteError(w, r, apiutil.BadRequest(message, errBadRequest))
				return
			}
			data["credentials.json"] = *credentials.GoogleCredentialsJson
		}
		spec.CredentialRevision = uuid.NewString()
		path := access.namespace + "/guardrail-connections/" + input.Name + "/" + spec.CredentialRevision
		_, err := s.baoKV.Put(r.Context(), path, data, baoapi.WithCheckAndSet(0))
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		credentialPath = path
		spec.SecretName = guardrails.ConnectionRuntimeName(&api.GuardrailConnection{
			ObjectMeta: metav1.ObjectMeta{Namespace: access.namespace, Name: input.Name},
		})
	}
	if spec.Provider == "OpenAI" && spec.SecretName == "" {
		apiutil.WriteError(w, r, apiutil.BadRequest("OpenAI moderation requires an API key", errBadRequest))
		return
	}
	if spec.Provider == "AccuKnox" && spec.SecretName == "" {
		apiutil.WriteError(w, r, apiutil.BadRequest("AccuKnox prompt firewall requires a bearer token", errBadRequest))
		return
	}
	spec.LastModifiedByUserID = access.userID
	status := http.StatusOK
	if create {
		spec.CreatedByUserID = access.userID
		item.ObjectMeta = metav1.ObjectMeta{
			Name:            input.Name,
			Namespace:       access.namespace,
			Finalizers:      []string{api.GuardrailConnectionFinalizer},
			OwnerReferences: []metav1.OwnerReference{access.owner},
		}
		status = http.StatusCreated
	}
	item.Spec = spec
	var err error
	switch {
	case create:
		err = s.kube.client.Create(r.Context(), item)
	default:
		err = s.kube.client.Update(r.Context(), item)
	}
	// A transport error can follow a committed Kubernetes write. Only discard
	// credentials after an authoritative rejection. Uncertain revisions remain
	// available, and the connection finalizer removes them on deletion.
	rejected := apierrors.IsConflict(err) || apierrors.IsInvalid(err) || apierrors.IsForbidden(err) ||
		apierrors.IsUnauthorized(err) || apierrors.IsAlreadyExists(err) || apierrors.IsNotFound(err) ||
		apierrors.IsBadRequest(err)
	if rejected && credentialPath != "" {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		cleanupErr := s.baoKV.DeleteMetadata(cleanupCtx, credentialPath)
		cancel()
		if cleanupErr != nil && !errors.Is(cleanupErr, baoapi.ErrSecretNotFound) {
			err = errors.Join(err, cleanupErr)
		}
	}
	apiErr := s.recordGuardrailMutation(r.Context(), access, gatewaydb.EventTrailTargetGuardrailConnection, item.Name, err)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, status, guardrailConnectionView(*item, resourceScope(access.workspaceID), access))
}

func guardrailConnectionView(item api.GuardrailConnection, scope gatewayapi.ResourceScope, access resourceAccess) gatewayapi.GuardrailConnection {
	permissionScope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	owned := item.Namespace == access.namespace
	state := item.Status.State
	if state == "" || item.Status.ObservedGeneration != item.Generation {
		state = "Pending"
	}
	canModify := owned && access.effective.Allows(permissionScope, authorization.OperationUpdateGuardrailConnection)
	canDelete := owned && access.effective.Allows(permissionScope, authorization.OperationDeleteGuardrailConnection)
	return gatewayapi.GuardrailConnection{
		Name:                  item.Name,
		DisplayName:           item.Spec.DisplayName,
		Description:           item.Spec.Description,
		Provider:              gatewayapi.GuardrailConnectionProvider(item.Spec.Provider),
		Endpoint:              item.Spec.Endpoint,
		Region:                item.Spec.Region,
		Scope:                 scope,
		CredentialsConfigured: item.Spec.SecretName != "",
		CanModify:             canModify,
		CanDelete:             canDelete,
		Status: gatewayapi.GuardrailStatus{
			State:              gatewayapi.GuardrailStatusState(state),
			Revision:           item.Status.Revision,
			Message:            item.Status.Message,
			ObservedGeneration: item.Status.ObservedGeneration,
		},
	}
}

// ListGuardrailPolicies lists optional and mandatory scoped policies.
func (s *Service) ListGuardrailPolicies(w http.ResponseWriter, r *http.Request, params gatewayapi.ListGuardrailPoliciesParams) {
	operation := authorization.OperationListGuardrailPolicies
	access, tenant, _, apiErr := s.guardrailPolicy(r.Context(), params.XAgentZWorkspaceID, "", operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	list := &api.GuardrailPolicyList{}
	err := s.kube.client.List(r.Context(), list, ctrlclient.InNamespace(access.namespace))
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("list guardrail policies", err))
		return
	}
	items := make([]gatewayapi.GuardrailPolicy, 0, len(list.Items))
	for _, item := range list.Items {
		items = append(items, guardrailPolicyView(item, resourceScope(access.workspaceID), access, tenant.Spec.Guardrails))
	}
	if access.workspaceID != "" {
		workspace := &api.Workspace{}
		err := s.kube.client.Get(r.Context(), ctrlclient.ObjectKey{Name: access.namespace}, workspace)
		if err != nil {
			apiutil.WriteError(w, r, mapKubeHTTPError("get workspace", err))
			return
		}
		names := slices.Clone(tenant.Spec.Guardrails.MandatoryPolicies)
		for _, selected := range workspace.Spec.SelectedOrganizationResources.GuardrailPolicies {
			if !slices.Contains(names, selected) {
				names = append(names, selected)
			}
		}
		org := api.ScopeNamespace(api.ResourceScopeOrganisation, access.organizationID)
		for _, selected := range names {
			item := &api.GuardrailPolicy{}
			err := s.kube.client.Get(r.Context(), ctrlclient.ObjectKey{Namespace: org, Name: selected}, item)
			if apierrors.IsNotFound(err) {
				continue
			}
			if err != nil {
				apiutil.WriteError(w, r, mapKubeHTTPError("get inherited policy", err))
				return
			}
			items = append(items, guardrailPolicyView(*item, gatewayapi.ResourceScopeOrganisation, access, tenant.Spec.Guardrails))
		}
	}
	apiutil.WriteJSON(w, http.StatusOK, map[string][]gatewayapi.GuardrailPolicy{"items": items})
}

// GetGuardrailPolicy reads one policy.
func (s *Service) GetGuardrailPolicy(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.GetGuardrailPolicyParams) {
	operation := authorization.OperationGetGuardrailPolicy
	access, tenant, item, apiErr := s.guardrailPolicy(r.Context(), params.XAgentZWorkspaceID, name, operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, guardrailPolicyView(*item, resourceScope(access.workspaceID), access, tenant.Spec.Guardrails))
}

// CreateGuardrailPolicy saves a reusable ordered policy.
func (s *Service) CreateGuardrailPolicy(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateGuardrailPolicyParams) {
	operation := authorization.OperationCreateGuardrailPolicy
	access, tenant, item, apiErr := s.guardrailPolicy(r.Context(), params.XAgentZWorkspaceID, "", operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.saveGuardrailPolicy(w, r, access, tenant, item, "")
}

// UpdateGuardrailPolicy updates an owned policy.
func (s *Service) UpdateGuardrailPolicy(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.UpdateGuardrailPolicyParams) {
	operation := authorization.OperationUpdateGuardrailPolicy
	access, tenant, item, apiErr := s.guardrailPolicy(r.Context(), params.XAgentZWorkspaceID, name, operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.saveGuardrailPolicy(w, r, access, tenant, item, name)
}

// DeleteGuardrailPolicy deletes an unreferenced policy.
func (s *Service) DeleteGuardrailPolicy(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.DeleteGuardrailPolicyParams) {
	operation := authorization.OperationDeleteGuardrailPolicy
	access, tenant, item, apiErr := s.guardrailPolicy(r.Context(), params.XAgentZWorkspaceID, name, operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	conflict, err := s.selectedOrganizationResourceConflict(r.Context(), access, api.OrganizationResourceKindGuardrailPolicy, item.Name)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if conflict != nil {
		apiutil.WriteError(w, r, conflict)
		return
	}
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, access.organizationID)
	mandatory := item.Namespace == org && slices.Contains(tenant.Spec.Guardrails.MandatoryPolicies, item.Name)
	if mandatory {
		message := "policy is in the mandatory organization baseline"
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "resource_in_use", message, errBadRequest))
		return
	}
	sandboxes := &api.SandboxList{}
	if err := s.kube.client.List(r.Context(), sandboxes); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	for _, sandbox := range sandboxes.Items {
		for _, ref := range sandbox.Spec.Guardrails.Policies {
			if ref.Name != item.Name {
				continue
			}
			ns, err := scope.Namespace(r.Context(), s.kube.client, sandbox.Namespace, ref.Scope)
			if err != nil {
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
				return
			}
			if ns == item.Namespace {
				message := "policy is assigned to Sandbox " + sandbox.Name
				apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "resource_in_use", message, errBadRequest))
				return
			}
		}
	}
	assignments, err := s.db.queries.GatewayListOrganizationClientGuardrails(r.Context(), access.organizationID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	for _, assignment := range assignments {
		for _, ref := range assignment.Policies {
			if ref.Name != item.Name {
				continue
			}
			ns := org
			if ref.Scope == api.ResourceScopeWorkspace {
				ns = api.ScopeNamespace(api.ResourceScopeWorkspace, assignment.WorkspaceID)
			}
			if ns == item.Namespace {
				message := "policy is assigned to an external agent or application"
				apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "resource_in_use", message, errBadRequest))
				return
			}
		}
	}
	err = s.kube.client.Delete(r.Context(), item)
	apiErr = s.recordGuardrailMutation(r.Context(), access, gatewaydb.EventTrailTargetGuardrailPolicy, item.Name, err)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// guardrailPolicy authorizes operation, reads the Organisation's guardrail
// settings and reads the named policy from the API server. Without a name it
// returns an empty policy.
func (s *Service) guardrailPolicy(ctx context.Context, workspaceID *string, name string, operation authorization.Operation) (resourceAccess, *api.Tenant, *api.GuardrailPolicy, *apiutil.APIError) {
	access, apiErr := s.resolveResourceAccess(ctx, resourceAccessRequest{
		resource:    "Guardrail Policy",
		workspaceID: ptr.Deref(workspaceID, ""),
		operation:   operation,
	})
	if apiErr != nil {
		return access, nil, nil, apiErr
	}
	tenant := &api.Tenant{}
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, access.organizationID)
	if err := s.kube.client.Get(ctx, ctrlclient.ObjectKey{Name: org}, tenant); err != nil {
		return access, nil, nil, mapKubeHTTPError("get organization settings", err)
	}
	item := &api.GuardrailPolicy{}
	if name == "" {
		return access, tenant, item, nil
	}
	err := s.kube.authorityReader().Get(ctx, ctrlclient.ObjectKey{Namespace: access.namespace, Name: name}, item)
	if err != nil {
		return access, nil, nil, mapKubeHTTPError("get guardrail policy", err)
	}
	return access, tenant, item, nil
}

// saveGuardrailPolicy creates item when name is empty and otherwise replaces
// the named policy.
func (s *Service) saveGuardrailPolicy(w http.ResponseWriter, r *http.Request, access resourceAccess, tenant *api.Tenant, item *api.GuardrailPolicy, name string) {
	create := name == ""
	var input gatewayapi.GuardrailPolicyInput
	if apiErr := apiutil.DecodeJSONBody(r, &input, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if len(validation.IsDNS1123Label(input.Name)) > 0 || (!create && input.Name != name) {
		apiutil.WriteError(w, r, apiutil.BadRequest("name must be a valid immutable resource name", errBadRequest))
		return
	}
	spec := api.GuardrailPolicySpec{
		ResourceAudit: item.Spec.ResourceAudit,
		DisplayName:   input.DisplayName,
		Description:   ptr.Deref(input.Description, ""),
		Checks:        input.Checks,
	}
	proposed := &api.GuardrailPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: input.Name, Namespace: access.namespace},
		Spec:       spec,
	}
	_, err := guardrails.CompilePolicy(r.Context(), s.kube.client, access.namespace, proposed)
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, access.organizationID)
	mandatory := access.namespace == org && slices.Contains(tenant.Spec.Guardrails.MandatoryPolicies, input.Name)
	if err == nil && (!create || mandatory) {
		err = s.validateGuardrailChange(r.Context(), access, tenant, proposed)
	}
	if err != nil {
		var status apierrors.APIStatus
		if errors.As(err, &status) {
			apiutil.WriteError(w, r, mapKubeHTTPError("get detector provider", err))
			return
		}
		apiutil.WriteError(w, r, apiutil.BadRequest(err.Error(), err))
		return
	}
	spec.LastModifiedByUserID = access.userID
	status := http.StatusOK
	if create {
		spec.CreatedByUserID = access.userID
		item.ObjectMeta = metav1.ObjectMeta{
			Name:            input.Name,
			Namespace:       access.namespace,
			OwnerReferences: []metav1.OwnerReference{access.owner},
		}
		status = http.StatusCreated
	}
	item.Spec = spec
	switch {
	case create:
		err = s.kube.client.Create(r.Context(), item)
	default:
		err = s.kube.client.Update(r.Context(), item)
	}
	apiErr := s.recordGuardrailMutation(r.Context(), access, gatewaydb.EventTrailTargetGuardrailPolicy, item.Name, err)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, status, guardrailPolicyView(*item, resourceScope(access.workspaceID), access, tenant.Spec.Guardrails))
}

func guardrailPolicyView(item api.GuardrailPolicy, scope gatewayapi.ResourceScope, access resourceAccess, settings api.GuardrailSettings) gatewayapi.GuardrailPolicy {
	permissionScope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	owned := item.Namespace == access.namespace
	state := item.Status.State
	if state == "" || item.Status.ObservedGeneration != item.Generation {
		state = "Pending"
	}
	mandatory := scope == gatewayapi.ResourceScopeOrganisation && slices.Contains(settings.MandatoryPolicies, item.Name)
	canModify := owned && access.effective.Allows(permissionScope, authorization.OperationUpdateGuardrailPolicy)
	canDelete := owned && access.effective.Allows(permissionScope, authorization.OperationDeleteGuardrailPolicy)
	return gatewayapi.GuardrailPolicy{
		Name:        item.Name,
		DisplayName: item.Spec.DisplayName,
		Description: item.Spec.Description,
		Checks:      item.Spec.Checks,
		Scope:       scope,
		Mandatory:   mandatory,
		CanModify:   canModify,
		CanDelete:   canDelete,
		Status: gatewayapi.GuardrailStatus{
			State:              gatewayapi.GuardrailStatusState(state),
			Revision:           item.Status.Revision,
			Message:            item.Status.Message,
			ObservedGeneration: item.Status.ObservedGeneration,
		},
	}
}

// GetGuardrailSettings reads organization-owned settings from either scope.
func (s *Service) GetGuardrailSettings(w http.ResponseWriter, r *http.Request, params gatewayapi.GetGuardrailSettingsParams) {
	operation := authorization.OperationGetGuardrailSettings
	_, tenant, apiErr := s.guardrailSettings(r.Context(), params.XAgentZWorkspaceID, operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, guardrailSettingsView(tenant.Spec.Guardrails))
}

// UpdateGuardrailSettings changes the mandatory organization baseline.
func (s *Service) UpdateGuardrailSettings(w http.ResponseWriter, r *http.Request, params gatewayapi.UpdateGuardrailSettingsParams) {
	if ptr.Deref(params.XAgentZWorkspaceID, "") != "" {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("only organization administrators can change guardrail settings")))
		return
	}
	operation := authorization.OperationUpdateGuardrailSettings
	access, tenant, apiErr := s.guardrailSettings(r.Context(), params.XAgentZWorkspaceID, operation)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	allowed, err := s.db.queries.GatewayIsActiveSuperadmin(r.Context(), gatewaydb.GatewayIsActiveSuperadminParams{
		OrganizationID: access.organizationID,
		UserID:         access.userID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if !allowed {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("organization administrator authority is required")))
		return
	}
	var input gatewayapi.GuardrailSettings
	if apiErr := apiutil.DecodeJSONBody(r, &input, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	seen := make(map[string]bool, len(input.MandatoryPolicies))
	for _, name := range input.MandatoryPolicies {
		if seen[name] {
			apiutil.WriteError(w, r, apiutil.BadRequest("mandatory policy references must be unique", errBadRequest))
			return
		}
		seen[name] = true
	}
	tenant.Spec.Guardrails = api.GuardrailSettings{MandatoryPolicies: input.MandatoryPolicies}
	err = s.validateGuardrailChange(r.Context(), access, tenant, nil)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.BadRequest(err.Error(), err))
		return
	}
	err = s.kube.client.Update(r.Context(), tenant)
	apiErr = s.recordGuardrailMutation(r.Context(), access, gatewaydb.EventTrailTargetGuardrailSettings, tenant.Name, err)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, guardrailSettingsView(tenant.Spec.Guardrails))
}

// guardrailSettings authorizes operation and reads the Organisation's
// guardrail settings from the API server.
func (s *Service) guardrailSettings(ctx context.Context, workspaceID *string, operation authorization.Operation) (resourceAccess, *api.Tenant, *apiutil.APIError) {
	access, apiErr := s.resolveResourceAccess(ctx, resourceAccessRequest{
		resource:    "Guardrail Settings",
		workspaceID: ptr.Deref(workspaceID, ""),
		operation:   operation,
	})
	if apiErr != nil {
		return access, nil, apiErr
	}
	tenant := &api.Tenant{}
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, access.organizationID)
	if err := s.kube.authorityReader().Get(ctx, ctrlclient.ObjectKey{Name: org}, tenant); err != nil {
		return access, nil, mapKubeHTTPError("get organization settings", err)
	}
	return access, tenant, nil
}

func guardrailSettingsView(settings api.GuardrailSettings) gatewayapi.GuardrailSettings {
	view := gatewayapi.GuardrailSettings{MandatoryPolicies: settings.MandatoryPolicies}
	if view.MandatoryPolicies == nil {
		view.MandatoryPolicies = []string{}
	}
	return view
}

// GetEffectiveGuardrails previews the authoritative baseline plus applicable additions.
func (s *Service) GetEffectiveGuardrails(w http.ResponseWriter, r *http.Request, params gatewayapi.GetEffectiveGuardrailsParams) {
	access, apiErr := s.resolveResourceAccess(r.Context(), resourceAccessRequest{
		resource:    "Guardrail Policy",
		workspaceID: ptr.Deref(params.XAgentZWorkspaceID, ""),
		operation:   authorization.OperationGetEffectiveGuardrails,
	})
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var input gatewayapi.GuardrailEffectiveInput
	if apiErr := apiutil.DecodeJSONBody(r, &input, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	assignment := input.Assignment
	contextNamespace := access.namespace
	if input.Sandbox != nil {
		selectedScope := api.ResourceScope(ptr.Deref(input.SandboxScope, resourceScope(access.workspaceID)))
		namespace, err := scope.SelectedNamespace(r.Context(), s.kube.client, access.namespace, scope.Selection{
			Scope: selectedScope,
			Kind:  api.OrganizationResourceKindSandbox,
			Name:  *input.Sandbox,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.BadRequest(err.Error(), err))
			return
		}
		sandbox := &api.Sandbox{}
		err = s.kube.client.Get(r.Context(), ctrlclient.ObjectKey{Namespace: namespace, Name: *input.Sandbox}, sandbox)
		if err != nil {
			apiutil.WriteError(w, r, mapKubeHTTPError("get sandbox", err))
			return
		}
		assignment = sandbox.Spec.Guardrails
		contextNamespace = sandbox.Namespace
	}
	bundle, err := guardrails.Resolve(r.Context(), s.kube.client, contextNamespace, assignment)
	if err == nil && input.ClientId != nil {
		agent, getErr := s.db.queries.GatewayGetExternalAgent(r.Context(), *input.ClientId)
		if getErr != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("get external agent", getErr))
			return
		}
		foreign := agent.OrganizationID != access.organizationID || agent.WorkspaceID != access.workspaceID
		if foreign {
			apiutil.WriteError(w, r, resourceForbidden(errors.New("agent belongs to another workspace")))
			return
		}
		if agent.Kind == gatewaydb.ExternalAgentKindMicrosoftCopilotStudio {
			err = copilotStudioPolicyCompatibility(bundle)
		}
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.BadRequest(err.Error(), err))
		return
	}
	checks := make([]gatewayapi.GuardrailEffectiveCheck, 0, len(bundle.Checks))
	for _, resolved := range bundle.Checks {
		checks = append(checks, gatewayapi.GuardrailEffectiveCheck{
			Check:      resolved.Check,
			Mandatory:  resolved.Mandatory,
			PolicyId:   string(resolved.Policy.UID),
			PolicyName: resolved.Policy.Spec.DisplayName,
		})
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.GuardrailEffective{
		Revision: bundle.Revision,
		Checks:   checks,
	})
}

// resolveClientGuardrails resolves the baseline plus a registered external agent's or
// application's additions for one Workspace.
func (s *Service) resolveClientGuardrails(ctx context.Context, reader ctrlclient.Reader, organizationID, workspaceID, clientID string) (*guardrails.Bundle, error) {
	row, err := s.db.queries.GatewayGetClientGuardrails(ctx, gatewaydb.GatewayGetClientGuardrailsParams{
		OrganizationID: organizationID,
		WorkspaceID:    workspaceID,
		ClientID:       clientID,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, errors.Join(errDelegationLookup, err)
	}
	return clientGuardrails(ctx, reader, organizationID, workspaceID, row.Policies, err == nil && row.WorkspaceID == "")
}

func clientGuardrails(ctx context.Context, reader ctrlclient.Reader, organizationID, workspaceID string, policies []api.ResourceReference, application bool) (*guardrails.Bundle, error) {
	namespace := api.ScopeNamespace(api.ResourceScopeWorkspace, workspaceID)
	// A superadmin assigns an application's organization policies for every
	// Workspace, so they resolve without each Workspace selecting them.
	if application {
		namespace = api.ScopeNamespace(api.ResourceScopeOrganisation, organizationID)
	}
	return guardrails.Resolve(ctx, reader, namespace, api.GuardrailAssignment{Policies: policies})
}

// recordGuardrailMutation records the persistence result without storing policy content or credentials.
func (s *Service) recordGuardrailMutation(ctx context.Context, access resourceAccess, target gatewaydb.EventTrailTarget, name string, mutationErr error) *apiutil.APIError {
	action := "modify"
	switch access.operation {
	case authorization.OperationCreateGuardrailConnection, authorization.OperationCreateGuardrailPolicy:
		action = "create"
	case authorization.OperationDeleteGuardrailConnection, authorization.OperationDeleteGuardrailPolicy:
		action = "delete"
	}
	result := gatewaydb.EventTrailResultSucceeded
	if mutationErr != nil {
		result = gatewaydb.EventTrailResultFailed
	}
	auditErr := s.createResourceEventTrail(ctx, access, target, name, action, result)
	if auditErr != nil {
		return apiutil.RequestFailed(errors.Join(mutationErr, auditErr))
	}
	if mutationErr != nil {
		return mapKubeHTTPError(action+" "+string(target), mutationErr)
	}
	return nil
}

func (s *Service) validateGuardrailChange(ctx context.Context, access resourceAccess, tenant *api.Tenant, policy *api.GuardrailPolicy) error {
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, access.organizationID)
	settings := tenant.Spec.Guardrails
	mandatory := policy == nil
	if policy != nil {
		mandatory = policy.Namespace == org && slices.Contains(settings.MandatoryPolicies, policy.Name)
	}
	if mandatory {
		err := guardrails.ValidateConfiguration(ctx, s.kube.client, org, settings, api.GuardrailAssignment{}, policy)
		if err != nil {
			return err
		}
	}
	sandboxes := &api.SandboxList{}
	options := []ctrlclient.ListOption{}
	if access.workspaceID != "" {
		options = append(options, ctrlclient.InNamespace(access.namespace))
	}
	if err := s.kube.client.List(ctx, sandboxes, options...); err != nil {
		return err
	}
	for _, sandbox := range sandboxes.Items {
		affected := mandatory
		for _, ref := range sandbox.Spec.Guardrails.Policies {
			namespace := org
			if ref.Scope == api.ResourceScopeWorkspace {
				namespace = sandbox.Namespace
			}
			if policy != nil && ref.Name == policy.Name && namespace == policy.Namespace {
				affected = true
			}
		}
		if !affected {
			continue
		}
		owner, err := scope.Namespace(ctx, s.kube.client, sandbox.Namespace, api.ResourceScopeOrganisation)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if owner != org {
			continue
		}
		err = guardrails.ValidateConfiguration(ctx, s.kube.client, sandbox.Namespace, settings, sandbox.Spec.Guardrails, policy)
		if err != nil {
			return fmt.Errorf("sandbox %q: %w", sandbox.Name, err)
		}
	}
	assignments, err := s.db.queries.GatewayListOrganizationClientGuardrails(ctx, access.organizationID)
	if err != nil {
		return err
	}
	for _, selected := range assignments {
		assignment := api.GuardrailAssignment{Policies: selected.Policies}
		// Applications have no Workspace and take only organization policies.
		namespace := org
		if selected.WorkspaceID != "" {
			namespace = api.ScopeNamespace(api.ResourceScopeWorkspace, selected.WorkspaceID)
		}
		affected := mandatory
		for _, ref := range assignment.Policies {
			source := org
			if ref.Scope == api.ResourceScopeWorkspace {
				source = namespace
			}
			if policy != nil && ref.Name == policy.Name && source == policy.Namespace {
				affected = true
			}
		}
		if !affected {
			continue
		}
		err := guardrails.ValidateConfiguration(ctx, s.kube.client, namespace, settings, assignment, policy)
		if err != nil {
			return fmt.Errorf("external agent or application assignment: %w", err)
		}
	}
	return nil
}
