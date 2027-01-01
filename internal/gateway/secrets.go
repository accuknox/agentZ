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
	"github.com/jackc/pgx/v5"
	baoapi "github.com/openbao/openbao/api/v2"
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
	"github.com/accuknox/agentz/internal/networkpolicy"
	secretstore "github.com/accuknox/agentz/internal/secret"
	"github.com/accuknox/agentz/internal/sinjector"
	secretwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var secretKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// PutSecret handles POST /api/secret/{agentName}.
func (s *Service) PutSecret(w http.ResponseWriter, r *http.Request, name gatewayapi.AgentNamePath, params gatewayapi.PutSecretParams) {
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if onCustomerCluster(r.Context()) {
		apiutil.WriteError(w, r, errEncryptionRequired)
		return
	}
	tenant, err := tenantObject(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	var req gatewayapi.CreateSecretRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	ns, release, apiErr := s.secretAgent(r.Context(), name, true)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	defer release()

	var secret *agentzv1alpha1.Secret
	var warning *gatewayapi.SecretWarning
	updateSandbox := ptr.Deref(params.UpdateSandbox, false)
	switch req.Type {
	case gatewayapi.SecretTypeLogin:
		secret, warning, apiErr = s.saveLogin(r.Context(), ns, tenant, name, claims, req, updateSandbox)
	default:
		secret, warning, apiErr = s.newAgentSecret(r.Context(), ns, tenant, name, claims, req, updateSandbox)
	}
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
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

func (s *Service) newAgentSecret(ctx context.Context, ns string, tenant *agentzv1alpha1.Tenant, name string, claims gatewayClaims, req gatewayapi.CreateSecretRequest, updateSandbox bool) (*agentzv1alpha1.Secret, *gatewayapi.SecretWarning, *apiutil.APIError) {
	secret, record, apiErr := s.secretFromRequest(ctx, ns, tenant, name, req)
	if apiErr != nil {
		return nil, nil, apiErr
	}
	secret.Spec.ResourceAudit = agentzv1alpha1.ResourceAudit{
		CreatedByUserID:      claims.UserID,
		LastModifiedByUserID: claims.UserID,
	}

	var warning *gatewayapi.SecretWarning
	if updateSandbox {
		warning, apiErr = s.updateSecretSandboxHosts(ctx, ns, name, claims, secret.Spec.Hosts)
		if apiErr != nil {
			return nil, nil, apiErr
		}
	}
	if secret.Spec.Type == agentzv1alpha1.SecretTypeLogin {
		secret, apiErr = s.createLogin(ctx, secret, record)
		return secret, warning, apiErr
	}
	if err := s.putAgentSecretRuntime(ctx, secret, secret.Spec.Revision, record); err != nil {
		return nil, nil, apiutil.RequestFailed(errors.New("openbao request failed"))
	}
	return secret, warning, s.createAgentSecret(ctx, name, secret)
}

// saveLogin creates a login, or replaces the username and password of one. An
// interrupted create leaves a login without a credential, which the next one
// finishes.
func (s *Service) saveLogin(ctx context.Context, ns string, tenant *agentzv1alpha1.Tenant, name string, claims gatewayClaims, req gatewayapi.CreateSecretRequest, updateSandbox bool) (*agentzv1alpha1.Secret, *gatewayapi.SecretWarning, *apiutil.APIError) {
	items, err := listAgentSecrets(ctx, s.kube.authorityReader(), ns, name)
	if err != nil {
		return nil, nil, apiutil.RequestFailed(err)
	}
	key := strings.TrimSpace(req.Key)
	i := slices.IndexFunc(items, func(item agentzv1alpha1.Secret) bool {
		return item.Spec.Key == key && item.Spec.Type == agentzv1alpha1.SecretTypeLogin && item.DeletionTimestamp.IsZero()
	})
	replace := req.Login != nil && ptr.Deref(req.Login.Replace, false)
	switch {
	case i >= 0 && (replace || items[i].Spec.Revision == ""):
		secret, apiErr := s.replaceLogin(ctx, &items[i], claims.UserID, req)
		return secret, nil, apiErr
	case replace:
		return nil, nil, apiutil.NotFound("login not found", errors.New("agent has no login with that key"))
	default:
		return s.newAgentSecret(ctx, ns, tenant, name, claims, req, updateSandbox)
	}
}

// createLogin creates secret before it stores the credential, so the credential
// always has an owner that removes it.
func (s *Service) createLogin(ctx context.Context, secret *agentzv1alpha1.Secret, record secretstore.Record) (*agentzv1alpha1.Secret, *apiutil.APIError) {
	metav1.SetMetaDataAnnotation(&secret.ObjectMeta, agentzv1alpha1.SecretStagedRevisionAnnotation, secret.Spec.Revision)
	secret.Spec.Revision = ""
	if err := s.kube.client.Create(ctx, secret); err != nil {
		return nil, mapKubeHTTPError("create login", err)
	}
	created, apiErr := s.activateLogin(ctx, secret, secret.Spec.CreatedByUserID, record)
	if apiErr != nil {
		s.discardLogin(ctx, secret)
		return nil, apiErr
	}
	return created, nil
}

// discardLogin deletes a login that was never used, unless another request has
// taken it over. The next create finishes one that is left behind.
func (s *Service) discardLogin(ctx context.Context, secret *agentzv1alpha1.Secret) {
	live := &agentzv1alpha1.Secret{}
	err := s.kube.authorityReader().Get(ctx, ctrlclient.ObjectKeyFromObject(secret), live)
	if err != nil || !sameLogin(live, secret) {
		return
	}
	preconditions := ctrlclient.Preconditions{UID: &live.UID, ResourceVersion: &live.ResourceVersion}
	_ = s.kube.client.Delete(ctx, live, preconditions)
}

// replaceLogin stores a new username and password for current. The old ones are
// removed once the Agent's proxy reports using the new ones.
func (s *Service) replaceLogin(ctx context.Context, current *agentzv1alpha1.Secret, userID string, req gatewayapi.CreateSecretRequest) (*agentzv1alpha1.Secret, *apiutil.APIError) {
	credential, apiErr := loginCredential(req.Login)
	if apiErr != nil {
		return nil, apiErr
	}
	hosts, err := sinjector.ParseSecretHosts(req.Hosts, networkpolicy.Destinations{})
	if err != nil || !slices.Equal(hosts, current.Spec.Hosts) {
		return nil, invalidRequest(gatewayapi.FieldError{
			Field:   "hosts",
			Message: "cannot change with a new password",
		})
	}

	stage := func(secret *agentzv1alpha1.Secret, staged string) (*agentzv1alpha1.Secret, error) {
		return s.updateLogin(ctx, secret, func(login *agentzv1alpha1.Secret) {
			metav1.SetMetaDataAnnotation(&login.ObjectMeta, agentzv1alpha1.SecretStagedRevisionAnnotation, staged)
		})
	}
	secret := current
	if staged := current.Annotations[agentzv1alpha1.SecretStagedRevisionAnnotation]; staged != "" {
		// An interrupted attempt may have stored its credential, or may still be
		// running. Close its revision before removing it, so it is never in use.
		abandoned := strings.TrimPrefix(staged, "-")
		if secret, err = stage(secret, "-"+abandoned); err != nil {
			return nil, mapKubeHTTPError("replace login", err)
		}
		if err := s.deleteAgentSecretRuntime(ctx, secret, abandoned); err != nil {
			return nil, apiutil.RequestFailed(errors.New("openbao request failed"))
		}
	}
	if secret, err = stage(secret, uuid.NewString()); err != nil {
		return nil, mapKubeHTTPError("replace login", err)
	}
	return s.activateLogin(ctx, secret, userID, loginRecord(secret.Name, secret.Spec.Hosts, credential))
}

// activateLogin stores record under the revision that secret has staged, then
// has the Agent use it. Only the request that staged a revision may write it.
func (s *Service) activateLogin(ctx context.Context, secret *agentzv1alpha1.Secret, userID string, record secretstore.Record) (*agentzv1alpha1.Secret, *apiutil.APIError) {
	staged := secret.Annotations[agentzv1alpha1.SecretStagedRevisionAnnotation]
	if err := s.putAgentSecretRuntime(ctx, secret, staged, record); err != nil {
		_ = s.deleteAgentSecretRuntime(ctx, secret, staged)
		return nil, apiutil.RequestFailed(errors.New("openbao request failed"))
	}
	active, err := s.updateLogin(ctx, secret, func(login *agentzv1alpha1.Secret) {
		if login.Spec.Revision != "" {
			login.Spec.SupersededRevisions = append(login.Spec.SupersededRevisions, login.Spec.Revision)
		}
		login.Spec.Revision = staged
		login.Spec.LastModifiedByUserID = userID
		delete(login.Annotations, agentzv1alpha1.SecretStagedRevisionAnnotation)
	})
	if err == nil {
		return active, nil
	}

	apiErr := mapKubeHTTPError("save login", err)
	live := &agentzv1alpha1.Secret{}
	err = s.kube.authorityReader().Get(ctx, ctrlclient.ObjectKeyFromObject(secret), live)
	if live.Spec.Revision == staged {
		// The update was applied, but its reply was lost.
		return live, nil
	}
	// A server error can hide an update that is still being applied.
	if ctrlclient.IgnoreNotFound(err) == nil && apiErr.Status < http.StatusInternalServerError {
		_ = s.deleteAgentSecretRuntime(ctx, secret, staged)
	}
	return nil, apiErr
}

// updateLogin applies change to the live login, unless it was deleted or
// another request staged or used a revision since secret was read. Status
// reports of the Agent's proxy do not count.
func (s *Service) updateLogin(ctx context.Context, secret *agentzv1alpha1.Secret, change func(*agentzv1alpha1.Secret)) (*agentzv1alpha1.Secret, error) {
	updated := &agentzv1alpha1.Secret{}
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		live := &agentzv1alpha1.Secret{}
		err := s.kube.authorityReader().Get(ctx, ctrlclient.ObjectKeyFromObject(secret), live)
		if err != nil {
			return err
		}
		if !live.DeletionTimestamp.IsZero() || !sameLogin(live, secret) {
			return apiutil.Conflict("login changed concurrently. Retry", errors.New("login was changed or deleted"))
		}
		updated = live.DeepCopy()
		change(updated)
		patch := ctrlclient.MergeFromWithOptions(live, ctrlclient.MergeFromWithOptimisticLock{})
		return s.kube.client.Patch(ctx, updated, patch)
	})
	return updated, err
}

// sameLogin reports whether live uses and stages the same revisions as secret.
func sameLogin(live, secret *agentzv1alpha1.Secret) bool {
	const staged = agentzv1alpha1.SecretStagedRevisionAnnotation
	return live.UID == secret.UID && live.Spec.Revision == secret.Spec.Revision && live.Annotations[staged] == secret.Annotations[staged]
}

func loginCredential(login *gatewayapi.SecretLogin) (secretstore.LoginCredential, *apiutil.APIError) {
	if login == nil {
		return secretstore.LoginCredential{}, invalidRequest(gatewayapi.FieldError{Field: "login", Message: "required"})
	}
	credential := secretstore.LoginCredential{Username: login.Username, Password: login.Password}
	if err := credential.Validate(); err != nil {
		return credential, invalidRequest(gatewayapi.FieldError{Field: "login", Message: err.Error()})
	}
	return credential, nil
}

func loginRecord(secretName string, hosts []string, credential secretstore.LoginCredential) secretstore.LoginRecord {
	return secretstore.LoginRecord{
		Type:            agentzv1alpha1.SecretTypeLogin,
		SecretName:      secretName,
		Hosts:           slices.Clone(hosts),
		LoginCredential: credential,
		UpdatedAt:       time.Now().UTC(),
	}
}

// createAgentSecret uses a value that is already stored under the secret's
// revision, and removes it if the secret cannot be created.
func (s *Service) createAgentSecret(ctx context.Context, name string, secret *agentzv1alpha1.Secret) *apiutil.APIError {
	if err := s.kube.client.Create(ctx, secret); err != nil {
		_ = s.deleteAgentSecretRuntime(ctx, secret, secret.Spec.Revision)
		return mapKubeHTTPError("create secret", err)
	}
	err := s.syncAgentEnv(ctx, name, secret.Spec.CreatedByUserID, []string{secret.Spec.Key}, nil)
	if err != nil {
		_ = s.kube.client.Delete(ctx, secret, ctrlclient.Preconditions{UID: &secret.UID})
		_ = s.deleteAgentSecretRuntime(ctx, secret, secret.Spec.Revision)
		return apiutil.RequestFailed(err)
	}
	return nil
}

func (s *Service) secretKeyFree(ctx context.Context, ns, name, key string) *apiutil.APIError {
	items, err := listAgentSecrets(ctx, s.kube.authorityReader(), ns, name)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	exists := slices.ContainsFunc(items, func(item agentzv1alpha1.Secret) bool {
		return strings.EqualFold(item.Spec.Key, key)
	})
	if exists {
		field := gatewayapi.FieldError{Field: "key", Message: "secret key already exists"}
		return apiutil.Conflict("secret already exists", errBadRequest, field)
	}
	return nil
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
		parsed, err := sinjector.SandboxHost(host, networkpolicy.Destinations{})
		if err != nil {
			message := fmt.Sprintf("host %q cannot be added to sandbox: %v", host, err)
			return nil, invalidRequest(gatewayapi.FieldError{Field: "hosts", Message: message})
		}
		addHosts = append(addHosts, parsed.Value)
	}

	if agt.Spec.SandboxRef.Scope == agentzv1alpha1.ResourceScopeOrganisation {
		return inheritedSandboxWarning(sandboxName), nil
	}

	var authorized bool
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		sandbox := &agentzv1alpha1.Sandbox{}
		err := s.kube.authorityReader().Get(ctx, types.NamespacedName{Namespace: ns, Name: sandboxName}, sandbox)
		if err != nil {
			return err
		}

		merged := slices.Clone(sandbox.Spec.AllowedHosts)
		for _, host := range addHosts {
			if !slices.Contains(merged, host) {
				merged = append(merged, host)
			}
		}
		if len(merged) == len(sandbox.Spec.AllowedHosts) {
			return nil
		}
		if !authorized {
			access, apiErr := s.sandboxAccess(ctx, claims.WorkspaceID, sandboxName, authorization.OperationUpdateSandbox, true)
			if apiErr != nil {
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

func inheritedSandboxWarning(sandbox string) *gatewayapi.SecretWarning {
	return &gatewayapi.SecretWarning{
		Code: gatewayapi.InheritedSandboxNotUpdated,
		Message: fmt.Sprintf(
			"Secret created without changing inherited Organisation sandbox %q. "+
				"Ask an Organisation admin to verify that it allows the secret hosts.",
			sandbox,
		),
	}
}

func agentSecretLock(namespace, name string) string {
	return "agent-secrets/" + namespace + "/" + name
}

// A pending deletion waits for admitted secret mutations before listing Secrets.
// Check the deletion marker while holding the same lock as the worker.
func (s *Service) secretAgent(ctx context.Context, name gatewayapi.AgentNamePath, write bool) (string, func(), *apiutil.APIError) {
	if _, apiErr := validAgentName(name, "agentName"); apiErr != nil {
		return "", nil, apiErr
	}
	ns, err := tenantNamespace(ctx)
	if err != nil {
		return "", nil, apiutil.RequestFailed(err)
	}
	q, release := s.db.queries, func() {}
	if write {
		q, release, err = lockGatewayResource(ctx, s.db.locks, agentSecretLock(ns, name), false)
		if err != nil {
			return "", nil, apiutil.RequestFailed(err)
		}
	}
	exists, err := q.GatewayAgentExists(ctx, gatewaydb.GatewayAgentExistsParams{TenantNamespace: ns, AgentName: name})
	if err != nil {
		release()
		return "", nil, apiutil.RequestFailed(err)
	}
	if !exists {
		release()
		return "", nil, apiutil.NotFound("agent not found", errAgentNotFound)
	}
	return ns, release, nil
}

// DeleteSecret handles POST /api/secret/{agentName}/delete.
func (s *Service) DeleteSecret(w http.ResponseWriter, r *http.Request, name gatewayapi.AgentNamePath) {
	claims, apiErr := externalWorkspaceClaims(r.Context())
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

	if onCustomerCluster(r.Context()) {
		if apiErr := s.deleteCustomerSecrets(r.Context(), name, req.Keys); apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	ns, release, apiErr := s.secretAgent(r.Context(), name, true)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	defer release()

	items, err := listAgentSecrets(r.Context(), s.kube.authorityReader(), ns, name)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	index := make(map[string]*agentzv1alpha1.Secret, len(items))
	for i := range items {
		index[strings.ToLower(items[i].Spec.Key)] = &items[i]
	}

	selected := make([]*agentzv1alpha1.Secret, 0, len(req.Keys))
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
		if !slices.Contains(secret.Finalizers, agentzv1alpha1.SecretFinalizer) {
			apiutil.WriteError(w, r, apiutil.Conflict("Secret cleanup is not ready. Retry shortly", nil))
			return
		}
		selected = append(selected, secret)
	}

	var removeKeys []string
	for _, secret := range selected {
		if err := s.bindSignedInSecret(r.Context(), secret); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		err := s.kube.client.Delete(r.Context(), secret, ctrlclient.Preconditions{UID: &secret.UID})
		if err != nil && !apierrors.IsNotFound(err) {
			apiutil.WriteError(w, r, mapKubeHTTPError("delete secret", err))
			return
		}
		if secret.Spec.Type != agentzv1alpha1.SecretTypeLogin {
			removeKeys = append(removeKeys, secret.Spec.Key)
		}
	}

	if err := s.syncAgentEnv(r.Context(), name, claims.UserID, nil, removeKeys); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// bindSignedInSecret records which secret an unfinished sign-in had created, in
// case the reply was lost. The sign-in cannot create it again after that.
func (s *Service) bindSignedInSecret(ctx context.Context, secret *agentzv1alpha1.Secret) error {
	id, err := uuid.Parse(secret.Spec.Revision)
	if err != nil {
		return nil
	}
	_, err = s.db.queries.BindConfiguration(ctx, gatewaydb.BindConfigurationParams{
		OperationID: id,
		Uid:         string(secret.UID),
		Generation:  secret.Generation,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

// ListSecrets handles GET /api/secret/{agentName}.
func (s *Service) ListSecrets(w http.ResponseWriter, r *http.Request, name gatewayapi.AgentNamePath, params gatewayapi.ListSecretsParams) {
	if onCustomerCluster(r.Context()) {
		s.listCustomerSecrets(w, r, name, params)
		return
	}
	ns, _, apiErr := s.secretAgent(r.Context(), name, false)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)

	items, err := listAgentSecrets(r.Context(), s.kube.resolver.cache, ns, name)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	descending := ptr.Deref(params.SortOrder, "") == gatewayapi.ListSecretsParamsSortOrderDesc
	byCreation := ptr.Deref(params.SortBy, "") == gatewayapi.ListSecretsParamsSortBySecretSortCreatedAt
	slices.SortFunc(items, func(a, b agentzv1alpha1.Secret) int {
		order := cmp.Compare(strings.ToLower(a.Spec.Key), strings.ToLower(b.Spec.Key))
		if byCreation {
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
	resp := gatewayapi.ListSecretsResponse{
		Items:         make([]gatewayapi.SecretListItem, 0, len(page)),
		NextPageToken: next,
	}
	for _, item := range page {
		resp.Items = append(resp.Items, s.secretListItem(item, actors))
	}
	apiutil.WriteJSON(w, http.StatusOK, resp)
}

// WatchSecrets handles POST /api/secret/{agentName}/watch.
func (s *Service) WatchSecrets(w http.ResponseWriter, r *http.Request, name gatewayapi.AgentNamePath) {
	s.serveStream(w, r, func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError) {
		customer := onCustomerCluster(r.Context())
		var ns string
		var scope credentialScope
		var apiErr *apiutil.APIError
		switch {
		case customer:
			scope, apiErr = s.agentSecretScope(r.Context(), name)
		default:
			ns, _, apiErr = s.secretAgent(r.Context(), name, false)
		}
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
		if customer {
			return s.watchCustomerSecrets(scope, name, keys), nil
		}
		watched := func(secret *agentzv1alpha1.Secret) bool {
			_, ok := keys[strings.ToLower(secret.Spec.Key)]
			return secret.Spec.AgentRef.Name == name && (len(keys) == 0 || ok)
		}
		s.kube.resolver.secrets.notify(r.Context(), ns, watched, wake)
		var sent sentItems[gatewayapi.SecretListItem]
		update := func(ctx context.Context, out sseWriter) (time.Duration, error) {
			items, err := listAgentSecrets(ctx, s.kube.resolver.cache, ns, name)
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
			return 0, sent.sendChanges(
				out,
				summaries,
				func(item gatewayapi.SecretListItem) string {
					return item.Key
				},
				func(rows []gatewayapi.SecretListItem) any {
					return gatewayapi.WatchSecretsEvent{Items: rows}
				},
			)
		}
		return &stream{update: update}, nil
	})
}

func (s *Service) secretFromRequest(ctx context.Context, ns string, tenant *agentzv1alpha1.Tenant, agtName string, req gatewayapi.CreateSecretRequest) (*agentzv1alpha1.Secret, secretstore.Record, *apiutil.APIError) {
	key := strings.TrimSpace(req.Key)
	if apiErr := s.secretKeyFree(ctx, ns, agtName, key); apiErr != nil {
		return nil, nil, apiErr
	}

	spec := agentzv1alpha1.SecretSpec{
		AgentRef: agentzv1alpha1.SecretAgentRef{Name: agtName},
		Key:      key,
		Hosts:    make([]string, 0, len(req.Hosts)),
	}
	spec.Hosts = append(spec.Hosts, req.Hosts...)
	if apiErr := validSecretHosts(req.Hosts, networkpolicy.Destinations{}); apiErr != nil {
		return nil, nil, apiErr
	}

	now := time.Now().UTC()
	secretName := "secret-" + strings.ToLower(uuid.NewString())
	var record secretstore.Record

	switch req.Type {
	case gatewayapi.SecretTypeStatic:
		if req.Value == nil || strings.TrimSpace(*req.Value) == "" {
			return nil, nil, invalidRequest(gatewayapi.FieldError{Field: "value", Message: "required"})
		}
		spec.Type = agentzv1alpha1.SecretTypeStatic
		secretwebhook.ApplyDefaults(&spec, networkpolicy.Destinations{})
		record = secretstore.StaticRecord{
			Type:       agentzv1alpha1.SecretTypeStatic,
			Hosts:      append([]string{}, spec.Hosts...),
			Value:      *req.Value,
			UpdatedAt:  now,
			SecretName: secretName,
		}
	case gatewayapi.SecretTypeLogin:
		credential, apiErr := loginCredential(req.Login)
		if apiErr != nil {
			return nil, nil, apiErr
		}
		spec.Type = agentzv1alpha1.SecretTypeLogin
		secretwebhook.ApplyDefaults(&spec, networkpolicy.Destinations{})
		record = loginRecord(secretName, spec.Hosts, credential)
	case gatewayapi.SecretTypeOauth:
		if req.Oauth == nil {
			return nil, nil, invalidRequest(gatewayapi.FieldError{Field: "oauth", Message: "required"})
		}

		spec.Type = agentzv1alpha1.SecretTypeOAuth
		spec.OAuth = &agentzv1alpha1.SecretOAuthSpec{Scopes: append([]string{}, req.Oauth.Scopes...)}
		spec.OAuth.Provider = strings.TrimSpace(ptr.Deref(req.Oauth.Provider, ""))
		spec.OAuth.Issuer = strings.TrimSpace(ptr.Deref(req.Oauth.Issuer, ""))
		spec.OAuth.AuthorizationEndpoint = strings.TrimSpace(ptr.Deref(req.Oauth.AuthorizationEndpoint, ""))
		spec.OAuth.TokenEndpoint = strings.TrimSpace(req.Oauth.TokenEndpoint)
		spec.OAuth.RegistrationEndpoint = strings.TrimSpace(ptr.Deref(req.Oauth.RegistrationEndpoint, ""))
		spec.OAuth.Resource = strings.TrimSpace(ptr.Deref(req.Oauth.Resource, ""))
		secretwebhook.ApplyDefaults(&spec, networkpolicy.Destinations{})

		record = secretstore.OAuthRecord{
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
			Record: oauthRecord(gatewayapi.MCPConnectionOAuthCredentials(req.Oauth.Credentials), now),
		}
	default:
		return nil, nil, invalidRequest(gatewayapi.FieldError{Field: "type", Message: "must be static, oauth or login"})
	}

	spec.Revision = uuid.NewString()
	secret := hostedSecret(ns, secretName, tenant, spec)
	if err := secretwebhook.Validate(secret, networkpolicy.Destinations{}); err != nil {
		return nil, nil, mapKubeHTTPError("create secret", err)
	}
	return secret, record, nil
}

func hostedSecret(ns, name string, tenant *agentzv1alpha1.Tenant, spec agentzv1alpha1.SecretSpec) *agentzv1alpha1.Secret {
	return &agentzv1alpha1.Secret{
		TypeMeta: metav1.TypeMeta{
			APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
			Kind:       "Secret",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Namespace:  ns,
			Finalizers: []string{agentzv1alpha1.SecretFinalizer},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
				Kind:       "Tenant",
				Name:       tenant.Name,
				UID:        tenant.UID,
			}},
		},
		Spec: spec,
	}
}

// validSecretHosts reports every bad host. Admission stops at the first.
func validSecretHosts(hosts []string, allowed networkpolicy.Destinations) *apiutil.APIError {
	var hostErrors []gatewayapi.FieldError
	for _, host := range hosts {
		if _, err := sinjector.ParseSecretHosts([]string{host}, allowed); err != nil {
			hostErrors = append(hostErrors, gatewayapi.FieldError{Field: "hosts", Message: err.Error()})
		}
	}
	if len(hostErrors) > 0 {
		return invalidRequest(hostErrors...)
	}
	return nil
}

func listAgentSecrets(ctx context.Context, reader ctrlclient.Reader, namespace, agentName string) ([]agentzv1alpha1.Secret, error) {
	list := &agentzv1alpha1.SecretList{}
	if err := reader.List(ctx, list, ctrlclient.InNamespace(namespace)); err != nil {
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
		item.Type = gatewayapi.SecretTypeOauth
		if secret.Spec.OAuth != nil && strings.TrimSpace(secret.Spec.OAuth.Provider) != "" {
			item.Provider = &secret.Spec.OAuth.Provider
		}
		if secret.Status.LastRefreshTime != nil {
			item.LastRefreshTime = new(secret.Status.LastRefreshTime.UTC())
		}
		if secret.Status.TokenExpiryTime != nil {
			item.TokenExpiryTime = new(secret.Status.TokenExpiryTime.UTC())
		}
		return item
	}
	item.Type = gatewayapi.SecretTypeStatic
	if secret.Spec.Type == agentzv1alpha1.SecretTypeLogin {
		item.Type = gatewayapi.SecretTypeLogin
	}
	return item
}

func secretLifecycle(secret agentzv1alpha1.Secret) (gatewayapi.SecretState, string, string) {
	reason := secretstore.ActiveReason(secret.Status)
	if reason == agentzv1alpha1.SecretReasonTokenHostNotAllowed && secret.Spec.OAuth != nil {
		state := gatewayapi.SecretStateReady
		if secret.Status.State == agentzv1alpha1.SecretStateDegraded {
			state = gatewayapi.SecretStateDegraded
		}
		return state, reason, secretstore.TokenHostMessage(secret.Spec.OAuth.TokenEndpoint)
	}
	switch secret.Status.State {
	case agentzv1alpha1.SecretStateReady:
		return gatewayapi.SecretStateReady, agentzv1alpha1.SecretReasonReady, "Ready"
	case agentzv1alpha1.SecretStateDegraded:
		if secret.Status.LastRefreshFailureReason == agentzv1alpha1.SecretReasonRefreshFailed {
			message := "The OAuth token could not be refreshed. Reconnect the account."
			return gatewayapi.SecretStateDegraded, agentzv1alpha1.SecretReasonRefreshFailed, message
		}
		message := "The secret could not be prepared. It is retried automatically."
		return gatewayapi.SecretStateDegraded, agentzv1alpha1.SecretReasonReconcileFailed, message
	default:
		return gatewayapi.SecretStateAccepted, agentzv1alpha1.SecretReasonAccepted, "Pending"
	}
}

func (s *Service) putAgentSecretRuntime(ctx context.Context, secret *agentzv1alpha1.Secret, revision string, record secretstore.Record) error {
	data, err := secretstore.RecordData(record)
	if err != nil {
		return err
	}
	_, err = s.baoKV.Put(ctx, secretstore.SecretPath(secret, revision), data, baoapi.WithCheckAndSet(0))
	return err
}

func (s *Service) deleteAgentSecretRuntime(ctx context.Context, secret *agentzv1alpha1.Secret, revision string) error {
	err := s.baoKV.DeleteMetadata(ctx, secretstore.SecretPath(secret, revision))
	if errors.Is(err, baoapi.ErrSecretNotFound) {
		return nil
	}
	return err
}

// syncAgentEnv changes the placeholders of the caller's Agent.
func (s *Service) syncAgentEnv(ctx context.Context, agentName, userID string, add, remove []string) error {
	ns, err := tenantNamespace(ctx)
	if err != nil {
		return err
	}
	return secretstore.SyncAgentEnv(ctx, s.kube.authorityReader(), s.kube.client, secretstore.AgentEnvChange{
		Agent:  types.NamespacedName{Namespace: ns, Name: agentName},
		Actor:  userID,
		Add:    add,
		Remove: remove,
	})
}
