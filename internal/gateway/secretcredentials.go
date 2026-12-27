package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/networkpolicy"
	"github.com/accuknox/agentz/internal/runtime/runtimepb"
	secretstore "github.com/accuknox/agentz/internal/secret"
	secretwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// secretStatusTimeout keeps a slow cluster from holding up the list.
	secretStatusTimeout = 3 * time.Second
	secretStatusRefresh = 5 * time.Second
)

var errEncryptionRequired = apiutil.NewError(http.StatusConflict, "encryption_required",
	"This agent runs on your own cluster. Encrypt its secrets before you submit them",
	errors.New("plaintext secret submitted for a customer cluster"))

func onCustomerCluster(ctx context.Context) bool {
	auth, ok := requestAuthState(ctx)
	return ok && auth.installationID != ""
}

// agentSecretScope returns the secrets of an Agent on a customer cluster.
func (s *Service) agentSecretScope(ctx context.Context, name string) (credentialScope, *apiutil.APIError) {
	auth, ok := requestAuthState(ctx)
	if !ok || auth.claims == nil {
		return credentialScope{}, apiutil.RequestFailed(errors.New("missing request authentication"))
	}
	if auth.installationID == "" {
		return credentialScope{}, apiutil.Conflict("This agent runs on Hosted, which does not use encrypted submissions",
			errors.New("encrypted secret submitted for a hosted agent"))
	}
	installationID, err := uuid.Parse(auth.installationID)
	if err != nil {
		return credentialScope{}, apiutil.RequestFailed(fmt.Errorf("parse installation ID: %w", err))
	}
	uid, apiErr := s.secretAgentUID(ctx, auth.tenantNamespace, name)
	if apiErr != nil {
		return credentialScope{}, apiErr
	}
	return credentialScope{
		installationID: installationID,
		organizationID: auth.claims.OrganizationID,
		workspaceID:    auth.workspaceID,
		kind:           custody.KindAgentSecret,
		agentUID:       string(uid),
	}, nil
}

// PrepareSecretCredential handles POST /api/secret/{agentName}/credential.
func (s *Service) PrepareSecretCredential(w http.ResponseWriter, r *http.Request, name gatewayapi.AgentNamePath) {
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.PrepareSecretCredentialRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	scope, apiErr := s.agentSecretScope(r.Context(), name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	intent := credentialIntent{
		credentialScope: scope,
		id:              req.Id,
		actorID:         claims.UserID,
		purpose:         gatewaydb.CredentialPurpose(req.Purpose),
		resourceName:    req.Key,
		agentName:       name,
	}
	creates := req.Purpose == gatewayapi.CredentialPurposeCreate
	var hosts []string
	switch {
	case creates && req.ExpectedRevision != nil:
		apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{
			Field:   "expected_revision",
			Message: "a new secret replaces nothing",
		}))
		return
	case creates:
		hosts, apiErr = validAgentSecret(name, req.Key, ptr.Deref(req.Hosts, nil))
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		intent.configuration = secretstore.Configuration{
			Agent:    name,
			AgentUID: types.UID(scope.agentUID),
			Key:      req.Key,
			Hosts:    hosts,
		}
	case req.Hosts != nil:
		apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{Field: "hosts", Message: "cannot change with a new value"}))
		return
	case req.ExpectedRevision == nil:
		apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{
			Field:   "expected_revision",
			Message: "required for a new value",
		}))
		return
	default:
		intent.expectedRevision = req.ExpectedRevision
	}

	prepared, apiErr := s.prepareCredential(r.Context(), intent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if creates && ptr.Deref(req.UpdateSandbox, false) {
		prepared.Warning, apiErr = s.allowSecretHosts(r.Context(), scope, req.Id, hosts)
		if apiErr != nil {
			if _, cancelErr := s.cancelCredential(r.Context(), scope, req.Id); cancelErr != nil {
				slog.WarnContext(r.Context(), "cancel secret reservation", slog.Any("err", cancelErr.Cause))
			}
			apiutil.WriteError(w, r, apiErr)
			return
		}
	}
	apiutil.WriteJSON(w, http.StatusOK, prepared)
}

func validAgentSecret(agentName, key string, hosts []string) ([]string, *apiutil.APIError) {
	// The cluster also rejects its own protected namespaces.
	allowed := networkpolicy.Destinations{Private: true}
	if apiErr := validSecretHosts(hosts, allowed); apiErr != nil {
		return nil, apiErr
	}
	secret := &agentzv1alpha1.Secret{
		TypeMeta: metav1.TypeMeta{
			APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
			Kind:       "Secret",
		},
		ObjectMeta: metav1.ObjectMeta{Name: agentName},
		Spec: agentzv1alpha1.SecretSpec{
			AgentRef: agentzv1alpha1.SecretAgentRef{Name: agentName},
			Type:     agentzv1alpha1.SecretTypeStatic,
			Key:      key,
			Hosts:    slices.Clone(hosts),
		},
	}
	secretwebhook.ApplyDefaults(&secret.Spec, allowed)
	if err := secretwebhook.Validate(secret, allowed); err != nil {
		return nil, mapKubeHTTPError("prepare secret", err)
	}
	return secret.Spec.Hosts, nil
}

func (s *Service) allowSecretHosts(ctx context.Context, scope credentialScope, id uuid.UUID, hosts []string) (*gatewayapi.SecretWarning, *apiutil.APIError) {
	op, err := s.db.queries.GatewayGetCredential(ctx, id)
	if err != nil {
		return nil, apiutil.RequestFailed(fmt.Errorf("read secret credential: %w", err))
	}
	call, cancel := context.WithTimeout(ctx, credentialCallTimeout)
	defer cancel()
	reserved, err := s.callReserveAgentSecret(call, op)
	if err != nil {
		return nil, credentialStoreError(err)
	}
	if reserved.OrganizationSandbox {
		return inheritedSandboxWarning(reserved.Sandbox), nil
	}
	return nil, s.addSandboxHosts(ctx, scope.workspaceID, reserved.Sandbox, hosts, id)
}

// SubmitSecretCredential handles PUT /api/secret/{agentName}/credential/{credentialId}.
func (s *Service) SubmitSecretCredential(w http.ResponseWriter, r *http.Request, name gatewayapi.AgentNamePath, id gatewayapi.CredentialIDPath) {
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, custody.MaxEnvelope+1<<10)
	var req gatewayapi.SubmitCredentialRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.respondCredential(w, r, name, func(ctx context.Context, scope credentialScope) (gatewayapi.Credential, *apiutil.APIError) {
		return s.submitCredential(ctx, scope, id, claims.UserID, req.Envelope)
	}, http.StatusAccepted)
}

// GetSecretCredential handles GET /api/secret/{agentName}/credential/{credentialId}.
func (s *Service) GetSecretCredential(w http.ResponseWriter, r *http.Request, name gatewayapi.AgentNamePath, id gatewayapi.CredentialIDPath) {
	s.respondCredential(w, r, name, func(ctx context.Context, scope credentialScope) (gatewayapi.Credential, *apiutil.APIError) {
		return s.credentialStatus(ctx, scope, id)
	}, http.StatusOK)
}

// CancelSecretCredential handles POST /api/secret/{agentName}/credential/{credentialId}/cancel.
func (s *Service) CancelSecretCredential(w http.ResponseWriter, r *http.Request, name gatewayapi.AgentNamePath, id gatewayapi.CredentialIDPath) {
	s.respondCredential(w, r, name, func(ctx context.Context, scope credentialScope) (gatewayapi.Credential, *apiutil.APIError) {
		return s.cancelCredential(ctx, scope, id)
	}, http.StatusAccepted)
}

func (s *Service) respondCredential(w http.ResponseWriter, r *http.Request, name string, act func(context.Context, credentialScope) (gatewayapi.Credential, *apiutil.APIError), code int) {
	scope, apiErr := s.agentSecretScope(r.Context(), name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	credential, apiErr := act(r.Context(), scope)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, code, credential)
}

// agentSecretAuthorized checks the author again, since a value can wait for
// its cluster long after they lost access.
func (s *Service) agentSecretAuthorized(ctx context.Context, op gatewaydb.CredentialOperation) (bool, error) {
	workspace, err := s.credentialWorkspace(ctx, op)
	if err != nil {
		return false, err
	}
	if workspace.DeletedAt.Valid || workspace.InstallationID.Bytes != op.InstallationID {
		return false, nil
	}
	agent, err := s.db.queries.GatewayGetAgentForDeletion(ctx, gatewaydb.GatewayGetAgentForDeletionParams{
		TenantNamespace: workspace.Namespace,
		AgentName:       op.AgentName,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read agent: %w", err)
	}
	if agent.DeletingAt.Valid || agent.KubernetesUid != op.AgentUid {
		return false, nil
	}
	effective, err := authorization.New(s.db.queries).Resolve(ctx, authorization.Subject{
		UserID:         op.ActorID,
		OrganizationID: op.OrganizationID,
	})
	if err != nil {
		return false, err
	}
	access := resourceAccess{
		userID:         op.ActorID,
		organizationID: op.OrganizationID,
		workspaceID:    op.WorkspaceID.String,
		operation:      authorization.OperationWriteSharedSecret,
		effective:      effective,
	}
	return s.agentOperationAllowed(ctx, access, op.AgentName, authorization.OperationWriteSharedSecret)
}

func (s *Service) reserveAgentSecret(ctx context.Context, op gatewaydb.CredentialOperation) (string, error) {
	reserved, err := s.callReserveAgentSecret(ctx, op)
	return reserved.GetUid(), err
}

func (s *Service) callReserveAgentSecret(ctx context.Context, op gatewaydb.CredentialOperation) (*runtimepb.ReserveAgentSecretResponse, error) {
	workspace, err := s.credentialWorkspace(ctx, op)
	if err != nil {
		return nil, err
	}
	configuration, err := secretstore.ParseConfiguration(op.Configuration)
	if err != nil {
		return nil, err
	}
	var signIn []byte
	if configuration.OAuth != nil {
		if signIn, err = json.Marshal(configuration.OAuth); err != nil {
			return nil, fmt.Errorf("encode secret OAuth settings: %w", err)
		}
	}
	reserved, err := runtimepb.NewAgentSecretsClient(s.clusters.Conn(op.InstallationID)).Reserve(ctx, &runtimepb.ReserveAgentSecretRequest{
		Workspace:  workerWorkspaceRef(workspace),
		Agent:      op.AgentName,
		AgentUid:   op.AgentUid,
		ResourceId: op.ResourceID.String(),
		Key:        op.ResourceName,
		Hosts:      configuration.Hosts,
		ActorId:    op.ActorID,
		OauthJson:  signIn,
	})
	if status.Code(err) == codes.NotFound {
		return nil, errCredentialOwnerGone
	}
	return reserved, err
}

// customerSecrets lists an Agent's secrets from the control plane's records
// and adds what the cluster reports, if it can be reached.
func (s *Service) customerSecrets(ctx context.Context, scope credentialScope, agentName string) ([]gatewayapi.SecretListItem, error) {
	rows, err := s.listCredentials(ctx, scope, false)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             scope.workspaceID,
		OrganizationID: scope.organizationID,
	})
	if err != nil {
		return nil, err
	}
	call, cancel := context.WithTimeout(ctx, secretStatusTimeout)
	defer cancel()
	reported, err := runtimepb.NewAgentSecretsClient(s.clusters.Conn(scope.installationID)).List(call, &runtimepb.ListAgentSecretsRequest{
		Workspace: workerWorkspaceRef(workspace),
		Agent:     agentName,
	})
	reachable := err == nil
	inCluster := map[string]*runtimepb.AgentSecretStatus{}
	for _, secret := range reported.GetSecrets() {
		inCluster[secret.ResourceId] = secret
	}

	userIDs := make([]string, 0, len(rows)*2)
	for _, row := range rows {
		userIDs = append(userIDs, row.CreatedBy, row.ActorID)
	}
	actors, err := s.resourceActors(ctx, userIDs...)
	if err != nil {
		return nil, err
	}
	var items []gatewayapi.SecretListItem
	for start := 0; start < len(rows); {
		end := start + 1
		for end < len(rows) && rows[end].ResourceID == rows[start].ResourceID {
			end++
		}
		item, err := customerSecret(rows[start:end], inCluster[rows[start].ResourceID.String()], reachable, actors)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
		start = end
	}
	return items, nil
}

func (s *Service) listCustomerSecrets(w http.ResponseWriter, r *http.Request, name string, params gatewayapi.ListSecretsParams) {
	scope, apiErr := s.agentSecretScope(r.Context(), name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	offset, apiErr := decodeOffsetPageToken(params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	items, err := s.customerSecrets(r.Context(), scope, name)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("list secrets: %w", err)))
		return
	}
	// The rows are already sorted by key.
	if ptr.Deref(params.SortBy, "") == gatewayapi.ListSecretsParamsSortBySecretSortCreatedAt {
		slices.SortStableFunc(items, func(a, b gatewayapi.SecretListItem) int { return a.CreatedAt.Compare(b.CreatedAt) })
	}
	if ptr.Deref(params.SortOrder, "") == gatewayapi.ListSecretsParamsSortOrderDesc {
		slices.Reverse(items)
	}
	page, next := offsetPage(items, offset, pageLimit(params.Limit))
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListSecretsResponse{
		Items:         append([]gatewayapi.SecretListItem{}, page...),
		NextPageToken: next,
	})
}

// watchCustomerSecrets polls, because clusters do not push secret status.
func (s *Service) watchCustomerSecrets(scope credentialScope, name string, keys map[string]struct{}) *stream {
	var sent sentItems[gatewayapi.SecretListItem]
	return &stream{
		update: func(ctx context.Context, out sseWriter) (time.Duration, error) {
			items, err := s.customerSecrets(ctx, scope, name)
			if err != nil {
				return 0, err
			}
			items = slices.DeleteFunc(items, func(item gatewayapi.SecretListItem) bool {
				_, watched := keys[strings.ToLower(item.Key)]
				return len(keys) > 0 && !watched
			})
			err = sent.sendChanges(out, items,
				func(item gatewayapi.SecretListItem) string { return item.Key },
				func(rows []gatewayapi.SecretListItem) any { return gatewayapi.WatchSecretsEvent{Items: rows} },
			)
			return secretStatusRefresh, err
		},
	}
}

// customerSecret describes one secret from the revision it uses and the one it
// is waiting for. rows holds at least one of them.
func customerSecret(rows []gatewaydb.GatewayListCredentialsRow, reported *runtimepb.AgentSecretStatus, reachable bool, actors map[string]gatewayapi.ResourceActor) (gatewayapi.SecretListItem, error) {
	var current, pending *gatewaydb.GatewayListCredentialsRow
	for i := range rows {
		switch rows[i].State {
		case gatewaydb.CredentialStateActive, gatewaydb.CredentialStateRemoving:
			current = &rows[i]
		default:
			pending = &rows[i]
		}
	}
	latest := pending
	if latest == nil {
		latest = current
	}
	configuration, err := secretstore.ParseConfiguration(latest.Configuration)
	if err != nil {
		return gatewayapi.SecretListItem{}, err
	}
	credential := listedCredentialView(*latest)
	item := gatewayapi.SecretListItem{
		Key:            latest.ResourceName,
		Type:           gatewayapi.SecretTypeStatic,
		Hosts:          configuration.Hosts,
		CreatedAt:      latest.ResourceCreatedAt,
		CreatedBy:      actors[latest.CreatedBy],
		LastModifiedBy: actors[latest.ActorID],
		Credential:     &credential,
		Status:         gatewayapi.SecretStateAccepted,
		Reason:         agentzv1alpha1.SecretReasonAccepted,
	}
	if configuration.OAuth != nil {
		item.Type, item.Provider = gatewayapi.SecretTypeOauth, nonEmpty(configuration.OAuth.Provider)
	}
	switch {
	case current == nil:
		item.Message = "Not in use yet."
	case current.State == gatewaydb.CredentialStateRemoving:
		item.Reason, item.Message = "Removing", "The control plane has revoked access to this secret. The cluster has not confirmed its removal."
	case !reachable:
		item.Reason, item.Message = "ClusterUnavailable", "The cluster cannot be reached, so this secret's status is unknown. Agents there may still be using it."
	case reported == nil:
		item.Status, item.Reason = gatewayapi.SecretStateDegraded, "Missing"
		item.Message = "This secret no longer exists in the cluster. Delete it, then create it again."
	case reported.Revision != current.ID.String():
		item.Message = "The cluster is switching to another value."
	case reported.Reason == agentzv1alpha1.SecretReasonTokenHostNotAllowed && configuration.OAuth != nil:
		item.Status, item.Reason = gatewayapi.SecretStateReady, reported.Reason
		if reported.State == string(agentzv1alpha1.SecretStateDegraded) {
			item.Status = gatewayapi.SecretStateDegraded
		}
		item.Message = secretstore.TokenHostMessage(configuration.OAuth.TokenEndpoint)
	case reported.State == string(agentzv1alpha1.SecretStateReady):
		item.Status, item.Reason, item.Message = gatewayapi.SecretStateReady, agentzv1alpha1.SecretReasonReady, "Ready"
	case reported.State == string(agentzv1alpha1.SecretStateDegraded):
		item.Status, item.Reason = gatewayapi.SecretStateDegraded, agentzv1alpha1.SecretReasonReconcileFailed
		item.Message = "The secret could not be prepared. It is retried automatically."
		if reported.Reason == agentzv1alpha1.SecretReasonRefreshFailed {
			item.Reason, item.Message = reported.Reason, "The OAuth token could not be refreshed. Reconnect the account."
		}
	default:
		item.Message = "The agent has not used this value yet. A sleeping agent checks it when it wakes."
	}
	return item, nil
}

func (s *Service) deleteCustomerSecrets(ctx context.Context, name string, keys []string) *apiutil.APIError {
	scope, apiErr := s.agentSecretScope(ctx, name)
	if apiErr != nil {
		return apiErr
	}
	rows, err := s.listCredentials(ctx, scope, false)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	var resources []uuid.UUID
	for _, row := range rows {
		named := slices.ContainsFunc(keys, func(key string) bool { return strings.EqualFold(strings.TrimSpace(key), row.ResourceName) })
		if named && !slices.Contains(resources, row.ResourceID) {
			resources = append(resources, row.ResourceID)
		}
	}
	err = s.withdrawCredentials(ctx, scope, "", "", resources...)
	if err != nil {
		return credentialStoreError(err)
	}
	return nil
}
