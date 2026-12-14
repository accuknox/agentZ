package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	baoapi "github.com/openbao/openbao/api/v2"
	"golang.org/x/oauth2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/oauth"
	secretstore "github.com/accuknox/agentz/internal/secret"
	"github.com/accuknox/agentz/internal/sinjector"
	secretwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var secretKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// PutSecret handles POST /api/secret/{agentName}.
func (s *Service) PutSecret(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath, params gatewayapi.PutSecretParams) {
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	tenant, err := tenantObject(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	ns, name, apiErr := s.secretAgent(r.Context(), agtName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	var req gatewayapi.CreateSecretRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	secret, record, apiErr := s.secretFromRequest(r.Context(), ns, tenant, name, req)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	secret.Spec.ResourceAudit = agentzv1alpha1.ResourceAudit{
		CreatedByUserID:      claims.UserID,
		LastModifiedByUserID: claims.UserID,
	}

	var warning *gatewayapi.SecretWarning
	if params.UpdateSandbox != nil && *params.UpdateSandbox {
		warning, apiErr = s.updateSecretSandboxHosts(r.Context(), ns, name, claims, secret.Spec.Hosts)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
	}

	if err := s.putAgentSecretRuntime(r.Context(), ns, name, secret.Spec.Key, record); err != nil {
		apiutil.WriteError(w, r, mapOpenBaoError(err))
		return
	}

	if err := s.kube.client.Create(r.Context(), secret); err != nil {
		_ = s.deleteAgentSecretRuntime(r.Context(), ns, name, secret.Spec.Key)
		apiutil.WriteError(w, r, mapKubeHTTPError("create secret", err))
		return
	}

	err = s.syncAgentEnv(r.Context(), name, claims.UserID, []string{secret.Spec.Key}, nil)
	if err != nil {
		_ = s.kube.client.Delete(r.Context(), secret)
		_ = s.deleteAgentSecretRuntime(r.Context(), ns, name, secret.Spec.Key)
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	actors, err := s.resourceActors(r.Context(), secret.Spec.CreatedByUserID, secret.Spec.LastModifiedByUserID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusCreated, gatewayapi.PutSecretsResponse{
		Secret:  s.secretListItem(*secret, actors),
		Warning: warning,
	})
}

// updateSecretSandboxHosts widens the Agent's Workspace Sandbox, which other
// Agents share, so the caller needs the Sandbox update permission too.
func (s *Service) updateSecretSandboxHosts(ctx context.Context, ns, agtName string, claims gatewayClaims, secretHosts []string) (*gatewayapi.SecretWarning, *apiutil.APIError) {
	agt := &agentzv1alpha1.Agent{}
	err := s.kube.authorityReader().Get(ctx, types.NamespacedName{Namespace: ns, Name: agtName}, agt)
	if err != nil {
		return nil, mapKubeHTTPError("get agent", err)
	}
	sandboxName := agt.Spec.SandboxRef.Name

	addHosts := make([]string, 0, len(secretHosts))
	for _, host := range secretHosts {
		parsed, err := sinjector.SandboxHost(host)
		if err != nil {
			return nil, invalidRequest(
				gatewayapi.FieldError{
					Field:   "hosts",
					Message: fmt.Sprintf("host %q cannot be added to sandbox: %v", host, err),
				},
			)
		}
		addHosts = append(addHosts, parsed.Value)
	}

	if agt.Spec.SandboxRef.Scope == agentzv1alpha1.ResourceScopeOrganisation {
		return &gatewayapi.SecretWarning{
			Code: gatewayapi.InheritedSandboxNotUpdated,
			Message: fmt.Sprintf(
				"Secret created without changing inherited Organisation sandbox %q. "+
					"Ask an Organisation admin to verify that it allows the secret hosts.",
				sandboxName,
			),
		}, nil
	}

	var authorized bool
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		sandbox := &agentzv1alpha1.Sandbox{}
		err := s.kube.authorityReader().Get(ctx, types.NamespacedName{Namespace: ns, Name: sandboxName}, sandbox)
		if err != nil {
			return err
		}

		seen := make(map[string]struct{}, len(sandbox.Spec.AllowedHosts)+len(addHosts))
		merged := make([]string, 0, len(sandbox.Spec.AllowedHosts)+len(addHosts))
		for _, host := range sandbox.Spec.AllowedHosts {
			if _, ok := seen[host]; ok {
				continue
			}
			seen[host] = struct{}{}
			merged = append(merged, host)
		}

		var changed bool
		for _, host := range addHosts {
			if _, ok := seen[host]; ok {
				continue
			}
			seen[host] = struct{}{}
			merged = append(merged, host)
			changed = true
		}
		if !changed {
			return nil
		}
		if !authorized {
			req, apiErr := s.scopedAccessRequest(claims.WorkspaceID, sandboxName, authorization.OperationUpdateSandbox)
			if apiErr != nil {
				return apiErr
			}
			req.nested = true
			if access, apiErr := s.resolveResourceAccess(ctx, req); apiErr != nil {
				return s.recordRejection(ctx, access, sandboxName, apiErr)
			}
			authorized = true
		}

		sandbox.Spec.AllowedHosts = merged
		sandbox.Spec.LastModifiedByUserID = claims.UserID
		return s.kube.client.Update(ctx, sandbox)
	})
	var denied *apiutil.APIError
	if errors.As(err, &denied) {
		return nil, denied
	}
	if err != nil {
		return nil, mapKubeHTTPError("update sandbox", err)
	}

	return nil, nil
}

// secretAgent resolves the caller's tenant namespace and an existing Agent
// whose secrets a request addresses, writing the error response otherwise.
func (s *Service) secretAgent(ctx context.Context, agentName gatewayapi.AgentNamePath) (string, string, *apiutil.APIError) {
	ns, err := tenantNamespace(ctx)
	if err != nil {
		return "", "", apiutil.RequestFailed(err)
	}
	name, apiErr := validAgentName(agentName, "agentName")
	if apiErr != nil {
		return "", "", apiErr
	}
	exists, err := s.db.queries.GatewayAgentExists(ctx, gatewaydb.GatewayAgentExistsParams{TenantNamespace: ns, AgentName: name})
	if err != nil {
		return "", "", apiutil.RequestFailed(err)
	}
	if !exists {
		return "", "", apiutil.NotFound("agent not found", errAgentNotFound)
	}
	return ns, name, nil
}

// DeleteSecret handles POST /api/secret/{agentName}/delete.
func (s *Service) DeleteSecret(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	ns, name, apiErr := s.secretAgent(r.Context(), agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	var req gatewayapi.DeleteSecretsRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if len(req.Keys) == 0 {
		apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{Field: "keys", Message: "must contain at least one key"}))
		return
	}

	items, err := s.listAgentSecrets(r.Context(), ns, name)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	index := make(map[string]*agentzv1alpha1.Secret, len(items))
	for i := range items {
		index[strings.ToLower(items[i].Spec.Key)] = &items[i]
	}

	removeKeys := make([]string, 0, len(req.Keys))
	for i, rawKey := range req.Keys {
		key := strings.TrimSpace(rawKey)
		if key == "" {
			apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{Field: fmt.Sprintf("keys[%d]", i), Message: "required"}))
			return
		}

		secret := index[strings.ToLower(key)]
		if secret == nil {
			continue
		}
		err := s.kube.client.Delete(r.Context(), secret)
		if err != nil && !apierrors.IsNotFound(err) {
			apiutil.WriteError(w, r, mapKubeHTTPError("delete secret", err))
			return
		}
		removeKeys = append(removeKeys, secret.Spec.Key)
	}

	if err := s.syncAgentEnv(r.Context(), name, claims.UserID, nil, removeKeys); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// ListSecrets handles GET /api/secret/{agentName}.
func (s *Service) ListSecrets(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListSecretsParams) {
	ns, name, apiErr := s.secretAgent(r.Context(), agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)

	items, err := s.listAgentSecrets(r.Context(), ns, name)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	descending := params.SortOrder != nil && *params.SortOrder == gatewayapi.ListSecretsParamsSortOrderDesc
	slices.SortFunc(items, func(a, b agentzv1alpha1.Secret) int {
		order := cmp.Compare(strings.ToLower(a.Spec.Key), strings.ToLower(b.Spec.Key))
		if params.SortBy != nil && *params.SortBy == gatewayapi.ListSecretsParamsSortBySecretSortCreatedAt {
			order = a.CreationTimestamp.Compare(b.CreationTimestamp.Time)
		}
		if descending {
			order = -order
		}
		if order != 0 {
			return order
		}
		return cmp.Compare(strings.ToLower(a.Spec.Key), strings.ToLower(b.Spec.Key))
	})

	offset, apiErr := decodeOffsetPageToken(params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	page, next := offsetPage(items, offset, limit)
	userIDs := make([]string, 0, len(page)*2)
	for _, item := range page {
		userIDs = append(userIDs, item.Spec.CreatedByUserID, item.Spec.LastModifiedByUserID)
	}
	actors, err := s.resourceActors(r.Context(), userIDs...)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	resp := gatewayapi.ListSecretsResponse{Items: make([]gatewayapi.SecretListItem, 0, len(page)), NextPageToken: next}
	for _, item := range page {
		resp.Items = append(resp.Items, s.secretListItem(item, actors))
	}
	apiutil.WriteJSON(w, http.StatusOK, resp)
}

// WatchSecrets handles POST /api/secret/{agentName}/watch.
func (s *Service) WatchSecrets(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	s.serveStream(w, r, func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError) {
		ns, name, apiErr := s.secretAgent(r.Context(), agentName)
		if apiErr != nil {
			return nil, apiErr
		}
		var req gatewayapi.WatchSecretsRequest
		if apiErr := apiutil.DecodeJSONBody(r, &req, true); apiErr != nil {
			return nil, apiErr
		}
		keys := map[string]struct{}{}
		for i, rawKey := range ptr.Deref(req.Keys, nil) {
			key := strings.TrimSpace(rawKey)
			field := fmt.Sprintf("keys[%d]", i)
			if key == "" {
				return nil, invalidRequest(gatewayapi.FieldError{Field: field, Message: "required"})
			}
			if !secretKeyPattern.MatchString(key) {
				message := "must be a valid environment variable name"
				return nil, invalidRequest(gatewayapi.FieldError{Field: field, Message: message})
			}
			keys[strings.ToLower(key)] = struct{}{}
		}
		watched := func(secret *agentzv1alpha1.Secret) bool {
			_, ok := keys[strings.ToLower(secret.Spec.Key)]
			return secret.Spec.AgentRef.Name == name && (len(keys) == 0 || ok)
		}
		secrets := s.kube.resolver.secrets.watch(r.Context(), ns, watched, wake)
		sent := sentItems[gatewayapi.SecretListItem]{}
		return &stream{update: func(ctx context.Context, out sseWriter) (time.Duration, error) {
			var deleted []gatewayapi.SecretListItem
			for _, c := range secrets.take() {
				if !c.deleted {
					continue
				}
				if item, ok := sent.forget(c.object.Spec.Key); ok {
					deleted = append(deleted, item)
				}
			}
			if len(deleted) > 0 {
				if err := out.send("DELETE", gatewayapi.WatchSecretsEvent{Items: deleted}); err != nil {
					return 0, err
				}
			}
			items, err := s.listAgentSecrets(ctx, ns, name)
			if err != nil {
				return 0, err
			}
			items = slices.DeleteFunc(items, func(item agentzv1alpha1.Secret) bool { return !watched(&item) })
			slices.SortFunc(items, func(a, b agentzv1alpha1.Secret) int {
				return strings.Compare(strings.ToLower(a.Spec.Key), strings.ToLower(b.Spec.Key))
			})
			userIDs := make([]string, 0, len(items)*2)
			for _, item := range items {
				userIDs = append(userIDs, item.Spec.CreatedByUserID, item.Spec.LastModifiedByUserID)
			}
			actors, err := s.resourceActors(ctx, userIDs...)
			if err != nil {
				return 0, err
			}
			summaries := make([]gatewayapi.SecretListItem, 0, len(items))
			for _, item := range items {
				summaries = append(summaries, s.secretListItem(item, actors))
			}
			changed, err := sent.changed(summaries, func(item gatewayapi.SecretListItem) string { return item.Key })
			if err != nil || len(changed) == 0 {
				return 0, err
			}
			return 0, out.send("", gatewayapi.WatchSecretsEvent{Items: changed})
		}}, nil
	})
}

func (s *Service) secretFromRequest(ctx context.Context, ns string, tenant *agentzv1alpha1.Tenant, agtName string, req gatewayapi.CreateSecretRequest) (*agentzv1alpha1.Secret, secretstore.Record, *apiutil.APIError) {
	key := strings.TrimSpace(req.Key)
	items, err := s.listAgentSecrets(ctx, ns, agtName)
	if err != nil {
		return nil, nil, apiutil.RequestFailed(err)
	}
	for _, item := range items {
		if strings.EqualFold(item.Spec.Key, key) {
			return nil, nil, apiutil.Conflict(
				"secret already exists",
				errBadRequest,
				gatewayapi.FieldError{Field: "key", Message: "secret key already exists"},
			)
		}
	}

	spec := agentzv1alpha1.SecretSpec{
		AgentRef: agentzv1alpha1.SecretAgentRef{Name: agtName},
		Key:      key,
		Hosts:    make([]string, 0, len(req.Hosts)),
	}
	spec.Hosts = append(spec.Hosts, req.Hosts...)
	// Admission stops at the first bad host; the caller gets them all at once.
	var hostErrors []gatewayapi.FieldError
	for _, host := range req.Hosts {
		if _, err := sinjector.ParseSecretHosts([]string{host}); err != nil {
			hostErrors = append(hostErrors, gatewayapi.FieldError{Field: "hosts", Message: err.Error()})
		}
	}
	if len(hostErrors) > 0 {
		return nil, nil, invalidRequest(hostErrors...)
	}

	now := time.Now().UTC()
	secretName := "secret-" + strings.ToLower(uuid.NewString())
	var record secretstore.Record

	switch req.Type {
	case gatewayapi.SecretType("static"):
		if req.Value == nil || strings.TrimSpace(*req.Value) == "" {
			return nil, nil, invalidRequest(gatewayapi.FieldError{Field: "value", Message: "required"})
		}
		spec.Type = agentzv1alpha1.SecretTypeStatic
		secretwebhook.ApplyDefaults(&spec)
		record = secretstore.StaticRecord{
			Type:       agentzv1alpha1.SecretTypeStatic,
			Hosts:      append([]string{}, spec.Hosts...),
			Value:      *req.Value,
			UpdatedAt:  now,
			SecretName: secretName,
		}
	case gatewayapi.SecretType("oauth"):
		if req.Oauth == nil {
			return nil, nil, invalidRequest(gatewayapi.FieldError{Field: "oauth", Message: "required"})
		}

		spec.Type = agentzv1alpha1.SecretTypeOAuth
		spec.OAuth = &agentzv1alpha1.SecretOAuthSpec{Scopes: append([]string{}, req.Oauth.Scopes...)}
		if req.Oauth.Provider != nil {
			spec.OAuth.Provider = strings.TrimSpace(*req.Oauth.Provider)
		}
		if req.Oauth.Issuer != nil {
			spec.OAuth.Issuer = strings.TrimSpace(*req.Oauth.Issuer)
		}
		if req.Oauth.AuthorizationEndpoint != nil {
			spec.OAuth.AuthorizationEndpoint = strings.TrimSpace(*req.Oauth.AuthorizationEndpoint)
		}
		spec.OAuth.TokenEndpoint = strings.TrimSpace(req.Oauth.TokenEndpoint)
		if req.Oauth.RegistrationEndpoint != nil {
			spec.OAuth.RegistrationEndpoint = strings.TrimSpace(*req.Oauth.RegistrationEndpoint)
		}
		if req.Oauth.Resource != nil {
			spec.OAuth.Resource = strings.TrimSpace(*req.Oauth.Resource)
		}
		secretwebhook.ApplyDefaults(&spec)

		runtimeRecord := secretstore.OAuthRecord{
			Type:       agentzv1alpha1.SecretTypeOAuth,
			SecretName: secretName,
			Hosts:      append([]string{}, spec.Hosts...),
			Config: secretstore.OAuthConfig{
				Scopes:                append([]string{}, spec.OAuth.Scopes...),
				Provider:              spec.OAuth.Provider,
				Issuer:                spec.OAuth.Issuer,
				AuthorizationEndpoint: spec.OAuth.AuthorizationEndpoint,
				TokenEndpoint:         spec.OAuth.TokenEndpoint,
				RegistrationEndpoint:  spec.OAuth.RegistrationEndpoint,
				Resource:              spec.OAuth.Resource,
			},
			Record: oauth.Record{
				UpdatedAt:    now,
				Registration: map[string]any{},
				Revocation:   map[string]any{},
			},
		}

		if req.Oauth.Credentials.ClientId != nil {
			runtimeRecord.ClientID = strings.TrimSpace(*req.Oauth.Credentials.ClientId)
		}
		if req.Oauth.Credentials.ClientSecret != nil {
			runtimeRecord.ClientSecret = *req.Oauth.Credentials.ClientSecret
		}
		if req.Oauth.Credentials.Scopes != nil {
			runtimeRecord.Scopes = append([]string{}, (*req.Oauth.Credentials.Scopes)...)
		}
		if req.Oauth.Credentials.Registration != nil {
			for key, value := range *req.Oauth.Credentials.Registration {
				runtimeRecord.Registration[key] = value
			}
		}
		if req.Oauth.Credentials.Revocation != nil {
			for key, value := range *req.Oauth.Credentials.Revocation {
				runtimeRecord.Revocation[key] = value
			}
		}

		token := oauth2.Token{}
		if req.Oauth.Credentials.AccessToken != nil {
			token.AccessToken = *req.Oauth.Credentials.AccessToken
		}
		if req.Oauth.Credentials.RefreshToken != nil {
			token.RefreshToken = *req.Oauth.Credentials.RefreshToken
		}
		if req.Oauth.Credentials.TokenType != nil {
			token.TokenType = strings.TrimSpace(*req.Oauth.Credentials.TokenType)
		}
		if req.Oauth.Credentials.ExpiresAt != nil {
			token.Expiry = req.Oauth.Credentials.ExpiresAt.UTC()
		}
		hasCredentials := token.AccessToken != "" ||
			token.RefreshToken != "" ||
			token.TokenType != "" ||
			!token.Expiry.IsZero()
		if hasCredentials {
			runtimeRecord.Token = &token
		}
		record = runtimeRecord
	default:
		return nil, nil, invalidRequest(gatewayapi.FieldError{Field: "type", Message: "must be static or oauth"})
	}

	secret := &agentzv1alpha1.Secret{
		TypeMeta: metav1.TypeMeta{
			APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
			Kind:       "Secret",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: ns,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
				Kind:       "Tenant",
				Name:       tenant.Name,
				UID:        tenant.UID,
			}},
		},
		Spec: spec,
	}
	if err := secretwebhook.Validate(secret); err != nil {
		return nil, nil, mapKubeHTTPError("create secret", err)
	}
	return secret, record, nil
}

func (s *Service) listAgentSecrets(ctx context.Context, namespace string, agentName string) ([]agentzv1alpha1.Secret, error) {
	list := &agentzv1alpha1.SecretList{}
	if err := s.kube.resolver.cache.List(ctx, list, ctrlclient.InNamespace(namespace)); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(list.Items, func(item agentzv1alpha1.Secret) bool {
		return item.Spec.AgentRef.Name != agentName
	}), nil
}

func (s *Service) secretListItem(secret agentzv1alpha1.Secret, actors map[string]gatewayapi.ResourceActor) gatewayapi.SecretListItem {
	status, reason, message := secretLifecycle(secret)
	item := gatewayapi.SecretListItem{
		Key:            secret.Spec.Key,
		Hosts:          make([]gatewayapi.SecretHost, 0, len(secret.Spec.Hosts)),
		Status:         status,
		Reason:         reason,
		Message:        message,
		CreatedAt:      secret.CreationTimestamp.UTC(),
		CreatedBy:      actors[secret.Spec.CreatedByUserID],
		LastModifiedBy: actors[secret.Spec.LastModifiedByUserID],
	}
	item.Hosts = append(item.Hosts, secret.Spec.Hosts...)
	if secret.Spec.Type == agentzv1alpha1.SecretTypeOAuth {
		item.Type = gatewayapi.SecretType("oauth")
		if secret.Spec.OAuth != nil && strings.TrimSpace(secret.Spec.OAuth.Provider) != "" {
			item.Provider = &secret.Spec.OAuth.Provider
		}
		if secret.Status.LastRefreshTime != nil {
			value := secret.Status.LastRefreshTime.UTC()
			item.LastRefreshTime = &value
		}
		if secret.Status.TokenExpiryTime != nil {
			value := secret.Status.TokenExpiryTime.UTC()
			item.TokenExpiryTime = &value
		}
		return item
	}
	item.Type = gatewayapi.SecretType("static")
	return item
}

func secretLifecycle(secret agentzv1alpha1.Secret) (gatewayapi.SecretState, string, string) {
	switch secret.Status.State {
	case agentzv1alpha1.SecretStateReady:
		return gatewayapi.SecretState("ready"), agentzv1alpha1.SecretReasonReady, "Ready"
	case agentzv1alpha1.SecretStateDegraded:
		reason := secret.Status.LastRefreshFailureReason
		if reason == "" {
			reason = agentzv1alpha1.SecretReasonReconcileFailed
		}
		message := secret.Status.LastRefreshFailureMessage
		if message == "" {
			message = "Secret runtime is degraded"
		}
		return gatewayapi.SecretState("degraded"), reason, message
	default:
		return gatewayapi.SecretState("accepted"), agentzv1alpha1.SecretReasonAccepted, "Pending"
	}
}

func (s *Service) putAgentSecretRuntime(ctx context.Context, namespace, agentName, key string, record secretstore.Record) error {
	data, err := secretstore.RecordData(record)
	if err != nil {
		return err
	}
	_, err = s.baoKV.Put(ctx, secretstore.SecretPath(namespace, agentName, key), data)
	return err
}

func (s *Service) deleteAgentSecretRuntime(ctx context.Context, namespace, agentName, key string) error {
	err := s.baoKV.DeleteMetadata(ctx, secretstore.SecretPath(namespace, agentName, key))
	if errors.Is(err, baoapi.ErrSecretNotFound) {
		return nil
	}
	return err
}

func (s *Service) deleteAgentSecretResources(ctx context.Context, namespace, agentName string) error {
	items, err := s.listAgentSecrets(ctx, namespace, agentName)
	if err != nil {
		return err
	}
	for i := range items {
		if err := s.kube.client.Delete(ctx, &items[i]); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

// syncAgentEnv updates the Agent CR spec.env by adding placeholder entries
// for secrets in add and removing entries whose Name matches keys in remove.
func (s *Service) syncAgentEnv(ctx context.Context, agentName, userID string, add, remove []string) error {
	if len(add) == 0 && len(remove) == 0 {
		return nil
	}
	ns, err := tenantNamespace(ctx)
	if err != nil {
		return err
	}

	removeSet := make(map[string]struct{}, len(remove))
	for _, key := range remove {
		removeSet[strings.TrimSpace(key)] = struct{}{}
	}

	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		agt := &agentzv1alpha1.Agent{}
		err := s.kube.authorityReader().Get(ctx, types.NamespacedName{Namespace: ns, Name: agentName}, agt)
		if err != nil {
			return err
		}

		addSet := make(map[string]string, len(add))
		for _, key := range add {
			name := strings.TrimSpace(key)
			addSet[name] = sinjector.PlaceholderPrefix + name
		}
		env := make([]corev1.EnvVar, 0, len(agt.Spec.Env)+len(addSet))
		var changed bool
		for _, item := range agt.Spec.Env {
			if _, ok := removeSet[item.Name]; ok {
				changed = true
				continue
			}
			value, ok := addSet[item.Name]
			if !ok {
				env = append(env, item)
				continue
			}
			delete(addSet, item.Name)
			if item.Value == value && item.ValueFrom == nil {
				env = append(env, item)
				continue
			}
			changed = true
			env = append(env, corev1.EnvVar{Name: item.Name, Value: value})
		}

		keys := make([]string, 0, len(addSet))
		for key := range addSet {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			changed = true
			env = append(env, corev1.EnvVar{Name: key, Value: addSet[key]})
		}
		if !changed {
			return nil
		}

		agt.Spec.Env = env
		agt.Spec.LastModifiedByUserID = userID
		return s.kube.client.Update(ctx, agt)
	})
}

func mapOpenBaoError(err error) *apiutil.APIError {
	if errors.Is(err, baoapi.ErrSecretNotFound) {
		return apiutil.NotFound("secret not found", errors.New("openbao secret not found"))
	}
	return apiutil.RequestFailed(errors.New("openbao request failed"))
}
