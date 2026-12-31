package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/guardrails"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (s *Service) guardrailAccess(ctx context.Context, workspaceID *string, kind pb.GuardrailKind, operation authorization.Operation) (resourceAccess, *apiutil.APIError) {
	req := resourceAccessRequest{
		configuration: true,
		resource:      "Guardrail Provider",
		eventTarget:   gatewaydb.EventTrailTargetGuardrailConnection,
		workspaceID:   ptr.Deref(workspaceID, ""),
		operation:     operation,
	}
	if kind == guardrailPolicies {
		req.resource = "Guardrail Policy"
		req.eventTarget = gatewaydb.EventTrailTargetGuardrailPolicy
	}
	return s.resolveResourceAccess(ctx, req)
}

func validGuardrailName(name string) *apiutil.APIError {
	if len(validation.IsDNS1123Label(name)) > 0 {
		return apiutil.BadRequest("name must be a valid resource name", errBadRequest)
	}
	return nil
}

// offlineSummary reports whether a list that failed because a customer cluster
// is unavailable may answer with what the control plane last confirmed.
func offlineSummary(a resourceAccess, apiErr *apiutil.APIError, allowSummary *bool) bool {
	return a.installationID != "" && apiErr.Status == http.StatusServiceUnavailable && ptr.Deref(allowSummary, false)
}

// writeGuardrailListError falls back to dated summaries when the caller accepts them.
func (s *Service) writeGuardrailListError(w http.ResponseWriter, r *http.Request, a resourceAccess, kind pb.GuardrailKind, allowSummary *bool, err error) {
	apiErr := configurationError(err)
	if !offlineSummary(a, apiErr, allowSummary) {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	rows, err := s.confirmedConfigurations(r.Context(), a, guardrailKinds[kind])
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	summaries := confirmedSummaries[gatewayapi.GuardrailSummary](rows)
	apiutil.WriteJSON(w, http.StatusOK, map[string]any{"items": []any{}, "summaries": summaries})
}

// ListGuardrailConnections lists scoped and explicitly inherited connections.
func (s *Service) ListGuardrailConnections(w http.ResponseWriter, r *http.Request, params gatewayapi.ListGuardrailConnectionsParams) {
	access, apiErr := s.guardrailAccess(
		r.Context(), params.XAgentZWorkspaceID, guardrailConnections, authorization.OperationListGuardrailConnections,
	)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	list := func(a resourceAccess, selected map[string]struct{}) ([]gatewayapi.GuardrailConnection, error) {
		return s.guardrailConnectionViews(r.Context(), a, selected)
	}
	readOnly := func(item *gatewayapi.GuardrailConnection) { item.CanModify, item.CanDelete = false, false }
	items, err := listScopedWithInherited(r.Context(), s, access, api.OrganizationResourceKindGuardrailConnection, list, readOnly)
	if err != nil {
		s.writeGuardrailListError(w, r, access, guardrailConnections, params.AllowSummary, err)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, map[string][]gatewayapi.GuardrailConnection{"items": items})
}

// guardrailConnectionViews includes connections that wait for their first credential.
func (s *Service) guardrailConnectionViews(ctx context.Context, a resourceAccess, selected map[string]struct{}) ([]gatewayapi.GuardrailConnection, error) {
	pending, err := s.listPendingCredentials(ctx, a, custody.KindGuardrailConnection)
	if err != nil {
		return nil, err
	}
	records, err := s.listGuardrails(ctx, a, guardrailConnections, "")
	if err != nil {
		return nil, err
	}
	if err := s.observeGuardrails(ctx, a, guardrailConnections, records); err != nil {
		return nil, err
	}
	items := make([]gatewayapi.GuardrailConnection, 0, len(records)+len(pending))
	for _, record := range records {
		if _, ok := selected[record.Name]; selected != nil && !ok {
			continue
		}
		view, err := guardrailConnectionView(record, a)
		if err != nil {
			return nil, err
		}
		if row, ok := pending[record.ResourceId]; ok {
			view.Credential = new(listedCredentialView(row))
			delete(pending, record.ResourceId)
		}
		items = append(items, view)
	}
	if selected != nil {
		return items, nil
	}
	for _, row := range pending {
		cfg, err := runtime.ParseGuardrailConfiguration(row.Configuration)
		if err != nil {
			return nil, err
		}
		if !cfg.New || row.State == gatewaydb.CredentialStateRemoving {
			continue
		}
		credential := listedCredentialView(row)
		items = append(items, gatewayapi.GuardrailConnection{
			Name:        cfg.Name,
			DisplayName: cfg.DisplayName,
			Description: cfg.Description,
			Provider:    gatewayapi.GuardrailConnectionProvider(cfg.Provider),
			Endpoint:    cfg.Endpoint,
			Region:      cfg.Region,
			Scope:       resourceScope(a.workspaceID),
			Credential:  &credential,
			Status:      gatewayapi.GuardrailStatus{State: "Pending", Message: credential.Message},
		})
	}
	slices.SortStableFunc(items, func(x, y gatewayapi.GuardrailConnection) int { return cmp.Compare(x.Name, y.Name) })
	return items, nil
}

// GetGuardrailConnection reads one owned connection.
func (s *Service) GetGuardrailConnection(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.GetGuardrailConnectionParams) {
	access, apiErr := s.guardrailAccess(
		r.Context(), params.XAgentZWorkspaceID, guardrailConnections, authorization.OperationGetGuardrailConnection,
	)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	record, apiErr := s.getGuardrail(r.Context(), access, guardrailConnections, name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.writeGuardrailConnection(w, r, access, http.StatusOK, record)
}

func (s *Service) writeGuardrailConnection(w http.ResponseWriter, r *http.Request, a resourceAccess, code int, record *pb.GuardrailRecord) {
	view, err := guardrailConnectionView(record, a)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, code, view)
}

// CreateGuardrailConnection creates a detector transport.
func (s *Service) CreateGuardrailConnection(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateGuardrailConnectionParams) {
	access, apiErr := s.guardrailAccess(
		r.Context(), params.XAgentZWorkspaceID, guardrailConnections, authorization.OperationCreateGuardrailConnection,
	)
	s.writeConnection(w, r, access, apiErr, "", params.IdempotencyKey, "")
}

// UpdateGuardrailConnection updates a detector transport without exposing credentials.
func (s *Service) UpdateGuardrailConnection(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.UpdateGuardrailConnectionParams) {
	access, apiErr := s.guardrailAccess(
		r.Context(), params.XAgentZWorkspaceID, guardrailConnections, authorization.OperationUpdateGuardrailConnection,
	)
	s.writeConnection(w, r, access, apiErr, name, params.IdempotencyKey, params.IfMatch)
}

func (s *Service) writeConnection(w http.ResponseWriter, r *http.Request, access resourceAccess, apiErr *apiutil.APIError, name string, id uuid.UUID, revision string) {
	var input gatewayapi.GuardrailConnectionInput
	if apiErr == nil {
		apiErr = apiutil.DecodeJSONBody(r, &input, false)
	}
	if apiErr == nil {
		apiErr = validGuardrailName(input.Name)
	}
	if apiErr == nil && name != "" && input.Name != name {
		apiErr = apiutil.BadRequest("name cannot be changed", errBadRequest)
	}
	write := guardrailWrite{
		kind:     guardrailConnections,
		name:     input.Name,
		id:       id,
		revision: revision,
		spec: api.GuardrailConnectionSpec{
			DisplayName: input.DisplayName,
			Description: ptr.Deref(input.Description, ""),
			Provider:    api.GuardrailProvider(input.Provider),
			Endpoint:    ptr.Deref(input.Endpoint, ""),
			Region:      ptr.Deref(input.Region, ""),
		},
	}
	if apiErr == nil && input.Credentials != nil && access.installationID != "" {
		apiErr = apiutil.NewError(
			http.StatusConflict,
			"encryption_required",
			"This provider is on your own cluster. Encrypt its credentials before you submit them",
			errors.New("plaintext guardrail credential submitted for a customer cluster"),
		)
	}
	if apiErr == nil && input.Credentials != nil {
		var err error
		write.credentials, err = guardrails.CredentialData(api.GuardrailProvider(input.Provider), *input.Credentials)
		if err != nil {
			apiErr = apiutil.BadRequest(err.Error(), err)
		}
	}
	var record *pb.GuardrailRecord
	if apiErr == nil {
		record, apiErr = s.saveGuardrail(r.Context(), access, write)
	}
	if apiErr != nil {
		s.rejectResource(w, r, access, write.name, apiErr)
		return
	}
	code := http.StatusOK
	if revision == "" {
		code = http.StatusCreated
	}
	s.writeGuardrailConnection(w, r, access, code, record)
}

// DeleteGuardrailConnection removes an unreferenced connection.
func (s *Service) DeleteGuardrailConnection(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.DeleteGuardrailConnectionParams) {
	access, apiErr := s.guardrailAccess(
		r.Context(), params.XAgentZWorkspaceID, guardrailConnections, authorization.OperationDeleteGuardrailConnection,
	)
	s.deleteGuardrail(w, r, access, apiErr, guardrailConnections, name, params.IdempotencyKey, params.IfMatch)
}

func (s *Service) deleteGuardrail(w http.ResponseWriter, r *http.Request, access resourceAccess, apiErr *apiutil.APIError, kind pb.GuardrailKind, name string, id uuid.UUID, revision string) {
	if apiErr == nil && kind == guardrailPolicies {
		apiErr = s.guardrailClientConflict(r.Context(), access, name)
	}
	var row gatewaydb.ConfigurationChange
	if apiErr == nil {
		row, apiErr = s.reserveConfigurationDelete(r.Context(), access, guardrailKinds[kind], name, id, revision)
	}
	if apiErr == nil {
		apiErr = s.removeGuardrail(r.Context(), access, row)
		if apiErr != nil && apiErr.Status == http.StatusServiceUnavailable {
			w.WriteHeader(http.StatusAccepted)
			return
		}
	}
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func guardrailConnectionView(record *pb.GuardrailRecord, a resourceAccess) (gatewayapi.GuardrailConnection, error) {
	var item api.GuardrailConnection
	err := decodeConfiguration(record, "", &item.ObjectMeta, &item.Spec, &item.Status)
	if err != nil {
		return gatewayapi.GuardrailConnection{}, err
	}
	return gatewayapi.GuardrailConnection{
		Name:                  item.Name,
		DisplayName:           item.Spec.DisplayName,
		Description:           item.Spec.Description,
		Provider:              gatewayapi.GuardrailConnectionProvider(item.Spec.Provider),
		Endpoint:              item.Spec.Endpoint,
		Region:                item.Spec.Region,
		Scope:                 resourceScope(a.workspaceID),
		CredentialsConfigured: item.Spec.SecretName != "",
		CanModify:             a.allows(authorization.OperationUpdateGuardrailConnection),
		CanDelete:             a.allows(authorization.OperationDeleteGuardrailConnection),
		Status:                guardrailStatusView(item.Status, item.Generation),
		Revision:              configuration.Revision(&item),
	}, nil
}

func guardrailStatusView(observed api.GuardrailResourceStatus, generation int64) gatewayapi.GuardrailStatus {
	return gatewayapi.GuardrailStatus{
		State:    gatewayapi.GuardrailStatusState(currentGuardrailState(observed, generation)),
		Revision: observed.Revision,
		Message:  observed.Message,
	}
}

// ListGuardrailPolicies lists optional and mandatory scoped policies.
func (s *Service) ListGuardrailPolicies(w http.ResponseWriter, r *http.Request, params gatewayapi.ListGuardrailPoliciesParams) {
	ctx := r.Context()
	access, apiErr := s.guardrailAccess(ctx, params.XAgentZWorkspaceID, guardrailPolicies, authorization.OperationListGuardrailPolicies)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	settings, apiErr := s.guardrailBaseline(ctx, access)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	list := func(a resourceAccess, selected map[string]struct{}) ([]gatewayapi.GuardrailPolicy, error) {
		records, err := s.listGuardrails(ctx, a, guardrailPolicies, "")
		if err != nil {
			return nil, err
		}
		if err := s.observeGuardrails(ctx, a, guardrailPolicies, records); err != nil {
			return nil, err
		}
		items := make([]gatewayapi.GuardrailPolicy, 0, len(records))
		for _, record := range records {
			if _, ok := selected[record.Name]; selected != nil && !ok {
				continue
			}
			view, err := guardrailPolicyView(record, a, settings)
			if err != nil {
				return nil, err
			}
			items = append(items, view)
		}
		return items, nil
	}
	readOnly := func(item *gatewayapi.GuardrailPolicy) { item.CanModify, item.CanDelete = false, false }
	items, err := listScopedWithInherited(ctx, s, access, api.OrganizationResourceKindGuardrailPolicy, list, readOnly)
	if err == nil && access.workspaceID != "" {
		// The baseline applies without being selected.
		required := map[string]struct{}{}
		for _, name := range settings.MandatoryPolicies {
			listed := slices.ContainsFunc(items, func(item gatewayapi.GuardrailPolicy) bool { return item.Mandatory && item.Name == name })
			if !listed {
				required[name] = struct{}{}
			}
		}
		if len(required) > 0 {
			var baseline []gatewayapi.GuardrailPolicy
			baseline, err = list(access.organization(), required)
			for i := range baseline {
				readOnly(&baseline[i])
			}
			items = append(items, baseline...)
		}
	}
	if err != nil {
		s.writeGuardrailListError(w, r, access, guardrailPolicies, params.AllowSummary, err)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, map[string][]gatewayapi.GuardrailPolicy{"items": items})
}

// guardrailBaseline returns the baseline that applies where access points.
// Customer clusters have none.
func (s *Service) guardrailBaseline(ctx context.Context, access resourceAccess) (api.GuardrailSettings, *apiutil.APIError) {
	if access.installationID != "" {
		return api.GuardrailSettings{}, nil
	}
	tenant := &api.Tenant{}
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, access.organizationID)
	if err := s.kube.client.Get(ctx, ctrlclient.ObjectKey{Name: org}, tenant); err != nil {
		return api.GuardrailSettings{}, mapKubeHTTPError("get organization settings", err)
	}
	return tenant.Spec.Guardrails, nil
}

// GetGuardrailPolicy reads one policy.
func (s *Service) GetGuardrailPolicy(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.GetGuardrailPolicyParams) {
	access, apiErr := s.guardrailAccess(
		r.Context(), params.XAgentZWorkspaceID, guardrailPolicies, authorization.OperationGetGuardrailPolicy,
	)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	record, apiErr := s.getGuardrail(r.Context(), access, guardrailPolicies, name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.writeGuardrailPolicy(w, r, access, http.StatusOK, record)
}

func (s *Service) writeGuardrailPolicy(w http.ResponseWriter, r *http.Request, a resourceAccess, code int, record *pb.GuardrailRecord) {
	settings, apiErr := s.guardrailBaseline(r.Context(), a)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	view, err := guardrailPolicyView(record, a, settings)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, code, view)
}

// CreateGuardrailPolicy saves a reusable ordered policy.
func (s *Service) CreateGuardrailPolicy(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateGuardrailPolicyParams) {
	access, apiErr := s.guardrailAccess(
		r.Context(), params.XAgentZWorkspaceID, guardrailPolicies, authorization.OperationCreateGuardrailPolicy,
	)
	s.writePolicy(w, r, access, apiErr, "", params.IdempotencyKey, "")
}

// UpdateGuardrailPolicy updates an owned policy.
func (s *Service) UpdateGuardrailPolicy(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.UpdateGuardrailPolicyParams) {
	access, apiErr := s.guardrailAccess(
		r.Context(), params.XAgentZWorkspaceID, guardrailPolicies, authorization.OperationUpdateGuardrailPolicy,
	)
	s.writePolicy(w, r, access, apiErr, name, params.IdempotencyKey, params.IfMatch)
}

func (s *Service) writePolicy(w http.ResponseWriter, r *http.Request, access resourceAccess, apiErr *apiutil.APIError, name string, id uuid.UUID, revision string) {
	var input gatewayapi.GuardrailPolicyInput
	if apiErr == nil {
		apiErr = apiutil.DecodeJSONBody(r, &input, false)
	}
	if apiErr == nil {
		apiErr = validGuardrailName(input.Name)
	}
	if apiErr == nil && name != "" && input.Name != name {
		apiErr = apiutil.BadRequest("name cannot be changed", errBadRequest)
	}
	spec := api.GuardrailPolicySpec{
		DisplayName: input.DisplayName,
		Description: ptr.Deref(input.Description, ""),
		Checks:      input.Checks,
	}
	if apiErr == nil && access.installationID == "" {
		apiErr = s.validateHostedClients(r.Context(), access, &api.GuardrailPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: input.Name, Namespace: access.namespace},
			Spec:       spec,
		})
	}
	var record *pb.GuardrailRecord
	if apiErr == nil {
		record, apiErr = s.saveGuardrail(r.Context(), access, guardrailWrite{
			kind:     guardrailPolicies,
			name:     input.Name,
			id:       id,
			revision: revision,
			spec:     spec,
		})
	}
	if apiErr != nil {
		s.rejectResource(w, r, access, input.Name, apiErr)
		return
	}
	code := http.StatusOK
	if revision == "" {
		code = http.StatusCreated
	}
	s.writeGuardrailPolicy(w, r, access, code, record)
}

// DeleteGuardrailPolicy deletes an unreferenced policy.
func (s *Service) DeleteGuardrailPolicy(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.DeleteGuardrailPolicyParams) {
	access, apiErr := s.guardrailAccess(
		r.Context(), params.XAgentZWorkspaceID, guardrailPolicies, authorization.OperationDeleteGuardrailPolicy,
	)
	s.deleteGuardrail(w, r, access, apiErr, guardrailPolicies, name, params.IdempotencyKey, params.IfMatch)
}

// guardrailClientConflict protects policies assigned to external agents and
// applications, which only the control plane knows. An organization policy on a
// customer cluster reaches them through a workspace that selected it.
func (s *Service) guardrailClientConflict(ctx context.Context, access resourceAccess, name string) *apiutil.APIError {
	assignments, err := s.db.queries.GatewayListOrganizationClientGuardrails(ctx, gatewaydb.GatewayListOrganizationClientGuardrailsParams{
		OrganizationID: access.organizationID,
		InstallationID: access.installationID,
	})
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	for _, assignment := range assignments {
		for _, ref := range assignment.Policies {
			owner := ""
			if ref.Scope == api.ResourceScopeWorkspace {
				owner = assignment.WorkspaceID
			}
			if ref.Name == name && owner == access.workspaceID {
				return apiutil.NewError(
					http.StatusConflict,
					"resource_in_use",
					"policy is assigned to an external agent or application",
					errBadRequest,
				)
			}
		}
	}
	return nil
}

func guardrailPolicyView(record *pb.GuardrailRecord, a resourceAccess, settings api.GuardrailSettings) (gatewayapi.GuardrailPolicy, error) {
	var item api.GuardrailPolicy
	err := decodeConfiguration(record, "", &item.ObjectMeta, &item.Spec, &item.Status)
	if err != nil {
		return gatewayapi.GuardrailPolicy{}, err
	}
	return gatewayapi.GuardrailPolicy{
		Name:        item.Name,
		DisplayName: item.Spec.DisplayName,
		Description: item.Spec.Description,
		Checks:      item.Spec.Checks,
		Scope:       resourceScope(a.workspaceID),
		Mandatory:   a.workspaceID == "" && slices.Contains(settings.MandatoryPolicies, item.Name),
		CanModify:   a.allows(authorization.OperationUpdateGuardrailPolicy),
		CanDelete:   a.allows(authorization.OperationDeleteGuardrailPolicy),
		Status:      guardrailStatusView(item.Status, item.Generation),
		Revision:    configuration.Revision(&item),
	}, nil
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
	if err := guardrails.ValidateConsumers(r.Context(), s.kube.client, tenant, nil); err != nil {
		apiutil.WriteError(w, r, guardrailPolicyError(err))
		return
	}
	if apiErr := s.validateClientGuardrails(r.Context(), access, tenant, nil); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	err = s.kube.client.Update(r.Context(), tenant)
	if err != nil {
		s.rejectResource(w, r, access, tenant.Name, mapKubeHTTPError("update guardrail settings", err))
		return
	}
	if apiErr := s.recordResourceSuccess(r.Context(), access, tenant.Name); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, guardrailSettingsView(tenant.Spec.Guardrails))
}

// guardrailSettings authorizes operation and reads the Organisation's
// guardrail settings from the API server.
func (s *Service) guardrailSettings(ctx context.Context, workspaceID *string, operation authorization.Operation) (resourceAccess, *api.Tenant, *apiutil.APIError) {
	access, apiErr := s.resolveResourceAccess(ctx, resourceAccessRequest{
		configuration: true,
		resource:      "Guardrail Settings",
		eventTarget:   gatewaydb.EventTrailTargetGuardrailSettings,
		workspaceID:   ptr.Deref(workspaceID, ""),
		operation:     operation,
	})
	if apiErr != nil {
		return access, nil, apiErr
	}
	tenant := &api.Tenant{}
	// The baseline protects hosted workspaces only.
	if access.installationID != "" {
		return access, tenant, nil
	}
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

// GetEffectiveGuardrails reports what the target resolves and whether it is enforced yet.
func (s *Service) GetEffectiveGuardrails(w http.ResponseWriter, r *http.Request, params gatewayapi.GetEffectiveGuardrailsParams) {
	ctx := r.Context()
	access, apiErr := s.guardrailAccess(ctx, params.XAgentZWorkspaceID, guardrailPolicies, authorization.OperationGetEffectiveGuardrails)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var input gatewayapi.GuardrailEffectiveInput
	if apiErr := apiutil.DecodeJSONBody(r, &input, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if apiErr := s.checkGuardrailClient(ctx, access, input); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	assignment, err := json.Marshal(input.Assignment)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	target, err := s.guardrailTarget(access)
	if err != nil {
		apiutil.WriteError(w, r, configurationError(err))
		return
	}
	result, err := target.Effective(ctx, &pb.EffectiveGuardrailsRequest{
		Scope:          access.configurationScope(),
		AssignmentJson: assignment,
		Sandbox:        ptr.Deref(input.Sandbox, ""),
		SandboxScope:   string(ptr.Deref(input.SandboxScope, resourceScope(access.workspaceID))),
	})
	if err != nil {
		apiutil.WriteError(w, r, configurationError(err))
		return
	}
	checks := make([]gatewayapi.GuardrailEffectiveCheck, 0, len(result.Checks))
	for _, item := range result.Checks {
		view := gatewayapi.GuardrailEffectiveCheck{
			Mandatory:  item.Mandatory,
			PolicyId:   item.PolicyUid,
			PolicyName: item.PolicyName,
		}
		if err := json.Unmarshal(item.CheckJson, &view.Check); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		checks = append(checks, view)
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.GuardrailEffective{
		Revision: result.Revision,
		Checks:   checks,
		Applied:  result.Applied,
	})
}

// checkGuardrailClient applies the limits of the external agent a preview is for.
func (s *Service) checkGuardrailClient(ctx context.Context, access resourceAccess, input gatewayapi.GuardrailEffectiveInput) *apiutil.APIError {
	if input.ClientId == nil {
		return nil
	}
	agent, err := s.db.queries.GatewayGetExternalAgent(ctx, *input.ClientId)
	if err != nil {
		return mapGatewayStoreError("get external agent", err)
	}
	if agent.OrganizationID != access.organizationID || agent.WorkspaceID != access.workspaceID {
		return resourceForbidden(errors.New("agent belongs to another workspace"))
	}
	if agent.Kind != gatewaydb.ExternalAgentKindMicrosoftCopilotStudio {
		return nil
	}
	if access.installationID != "" {
		return targetUnsupported(errors.New("workspace must be Hosted to use Copilot Studio"))
	}
	bundle, err := guardrails.Resolve(ctx, s.kube.client, access.namespace, input.Assignment)
	if err == nil {
		err = copilotStudioPolicyCompatibility(bundle)
	}
	if err != nil {
		return apiutil.BadRequest(err.Error(), err)
	}
	return nil
}

// DiscoverGuardrailConnectionResources browses a single page using an authorized
// saved connection. It never accepts credentials or arbitrary provider URLs.
func (s *Service) DiscoverGuardrailConnectionResources(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.DiscoverGuardrailConnectionResourcesParams) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	access, apiErr := s.guardrailAccess(
		ctx, params.XAgentZWorkspaceID, guardrailConnections,
		authorization.OperationDiscoverGuardrailConnectionResources,
	)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var input gatewayapi.GuardrailResourceDiscoveryInput
	if apiErr := apiutil.DecodeJSONBody(r, &input, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	raw, err := json.Marshal(input)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	target, err := s.guardrailTarget(access)
	if err != nil {
		apiutil.WriteError(w, r, configurationError(err))
		return
	}
	response, err := target.Browse(ctx, &pb.BrowseGuardrailsRequest{
		Scope:      access.configurationScope(),
		Connection: name,
		InputJson:  raw,
	})
	if err != nil {
		apiutil.WriteError(w, r, configurationError(err))
		return
	}
	if failure := response.Failure; failure != nil {
		apiutil.WriteError(w, r, apiutil.NewError(int(failure.HttpStatus), failure.Code, failure.Message, nil))
		return
	}
	var result gatewayapi.GuardrailResourceDiscovery
	if err := json.Unmarshal(response.ResultJson, &result); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	apiutil.WriteJSON(w, http.StatusOK, result)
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

func (s *Service) validateHostedClients(ctx context.Context, access resourceAccess, policy *api.GuardrailPolicy) *apiutil.APIError {
	settings, apiErr := s.guardrailBaseline(ctx, access)
	if apiErr != nil {
		return apiErr
	}
	tenant := &api.Tenant{
		ObjectMeta: metav1.ObjectMeta{
			Name: api.ScopeNamespace(api.ResourceScopeOrganisation, access.organizationID),
		},
		Spec: api.TenantSpec{Guardrails: settings},
	}
	return s.validateClientGuardrails(ctx, access, tenant, policy)
}

// guardrailPolicyError explains a policy that cannot take effect. A cluster that
// could not answer is not the policy's fault, and its error stays in the log.
func guardrailPolicyError(err error) *apiutil.APIError {
	if cluster := apierrors.APIStatus(nil); errors.As(err, &cluster) {
		if apierrors.IsNotFound(err) {
			return apiutil.BadRequest("A policy or provider this configuration needs no longer exists", err)
		}
		return apiutil.RequestFailed(err)
	}
	return apiutil.BadRequest(err.Error(), err)
}

// validateClientGuardrails checks a policy change, or a baseline change when
// policy is nil, against every external agent and application on Hosted.
func (s *Service) validateClientGuardrails(ctx context.Context, access resourceAccess, tenant *api.Tenant, policy *api.GuardrailPolicy) *apiutil.APIError {
	assignments, err := s.db.queries.GatewayListOrganizationClientGuardrails(ctx, gatewaydb.GatewayListOrganizationClientGuardrailsParams{
		OrganizationID: access.organizationID,
		InstallationID: access.installationID,
	})
	if err != nil {
		return apiutil.RequestFailed(fmt.Errorf("list client guardrails: %w", err))
	}
	mandatory := policy == nil ||
		policy.Namespace == tenant.Name && slices.Contains(tenant.Spec.Guardrails.MandatoryPolicies, policy.Name)
	for _, selected := range assignments {
		assignment := api.GuardrailAssignment{Policies: selected.Policies}
		// Applications have no Workspace and take only organization policies.
		namespace := tenant.Name
		if selected.WorkspaceID != "" {
			namespace = api.ScopeNamespace(api.ResourceScopeWorkspace, selected.WorkspaceID)
		}
		if !mandatory && !guardrails.Uses(assignment, namespace, tenant.Name, policy) {
			continue
		}
		err := guardrails.ValidateConfiguration(ctx, s.kube.client, namespace, tenant.Spec.Guardrails, assignment, policy)
		if err != nil {
			return guardrailPolicyError(fmt.Errorf("external agent or application assignment: %w", err))
		}
	}
	return nil
}
