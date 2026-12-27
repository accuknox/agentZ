package gateway

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/link"
	internalmcp "github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/oauth"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	secretstore "github.com/accuknox/agentz/internal/secret"
	mcpconnwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/mcpconn"
	secretwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	oauthCallbackPath   = "/mcps/oauth/callback"
	secretConfiguration = "Secret"
	// authorizationCallTimeout exceeds the time a target gives one step of a
	// sign-in, so the target's own answer wins.
	authorizationCallTimeout = 50 * time.Second
)

// authorizationRequest holds the public settings that finish a sign-in.
type authorizationRequest struct {
	RedirectURL string `json:"redirect_url,omitempty"`
	// Revision is the resource version the person saw.
	Revision      string `json:"revision,omitempty"`
	UpdateSandbox bool   `json:"update_sandbox,omitempty"`
	// ManualClient waits for an encrypted client before the sign-in begins.
	ManualClient bool `json:"manual_client,omitempty"`
}

type authorizationRuntime struct {
	discover func(context.Context, *pb.DiscoverAuthorizationRequest) (*pb.DiscoveredAuthorization, error)
	begin    func(context.Context, *pb.BeginAuthorizationRequest) (*pb.AuthorizationChallenge, error)
	complete func(context.Context, *pb.CompleteAuthorizationRequest) (*pb.AuthorizationResult, error)
	poll     func(context.Context, *pb.AuthorizationRef) (*pb.AuthorizationResult, error)
	status   func(context.Context, *pb.AuthorizationRef) (*pb.AuthorizationResult, error)
	cancel   func(context.Context, *pb.AuthorizationRef) (*pb.AuthorizationResult, error)
	models   func(context.Context, *pb.SubscriptionModelsRequest) (*pb.SubscriptionModels, error)
}

func (s *Service) hostedAuthorizations(a resourceAccess) *runtime.Authorizations {
	target := configuration.Target{Reader: s.kube.authorityReader(), Writer: s.kube.client}
	return runtime.HostedAuthorizations(target, a.namespace, a.owner, runtime.AuthorizationStore{
		OpenBao: s.baoKV,
		HTTP:    s.oauthHTTP,
		Catalog: s.catalog,
	})
}

func (s *Service) authorizationRuntime(a resourceAccess) (authorizationRuntime, error) {
	if a.installationID == "" {
		local := s.hostedAuthorizations(a)
		return authorizationRuntime{local.Discover, local.Begin, local.Complete, local.Poll, local.Status, local.Cancel, local.Models}, nil
	}
	conn, err := s.clusterConn(a.installationID)
	if err != nil {
		return authorizationRuntime{}, err
	}
	remote := pb.NewAuthorizationsClient(conn)
	return authorizationRuntime{
		discover: remoteCall(remote.Discover),
		begin:    remoteCall(remote.Begin),
		complete: remoteCall(remote.Complete),
		poll:     remoteCall(remote.Poll),
		status:   remoteCall(remote.Status),
		cancel:   remoteCall(remote.Cancel),
		models:   remoteCall(remote.Models),
	}, nil
}

var authorizationFailures = map[pb.AuthorizationFailure]string{
	pb.AuthorizationFailure_AUTHORIZATION_FAILURE_DENIED:                "The provider did not complete this sign-in. Start again.",
	pb.AuthorizationFailure_AUTHORIZATION_FAILURE_EXPIRED:               "This sign-in expired. Start again.",
	pb.AuthorizationFailure_AUTHORIZATION_FAILURE_USED:                  "This sign-in was already used. Start again.",
	pb.AuthorizationFailure_AUTHORIZATION_FAILURE_FOREIGN:               "This answer belongs to a different sign-in. Start again.",
	pb.AuthorizationFailure_AUTHORIZATION_FAILURE_UNKNOWN:               "The provider's answer was lost, so this sign-in cannot be finished. Start again.",
	pb.AuthorizationFailure_AUTHORIZATION_FAILURE_CLIENT_REQUIRED:       "This provider requires manual client registration. Enter a client ID and client secret.",
	pb.AuthorizationFailure_AUTHORIZATION_FAILURE_NOT_DISCOVERED:        "This server does not publish usable OAuth settings. Enter its endpoints under Advanced.",
	pb.AuthorizationFailure_AUTHORIZATION_FAILURE_UNREACHABLE:           "The provider could not be reached. Check the address and network access.",
	pb.AuthorizationFailure_AUTHORIZATION_FAILURE_RESOURCE_CHANGED:      "This was changed, replaced or deleted during the sign-in. Review it, then start again.",
	pb.AuthorizationFailure_AUTHORIZATION_FAILURE_INVALID_CLIENT:        "The cluster could not read the client ID and secret. Enter them again.",
	pb.AuthorizationFailure_AUTHORIZATION_FAILURE_SUBSCRIPTION_DISABLED: "Your organization has not enabled this subscription.",
	pb.AuthorizationFailure_AUTHORIZATION_FAILURE_SIGN_IN_REQUIRED:      "The provider no longer accepts this sign-in. Sign in again.",
}

func authorizationRefused(failure pb.AuthorizationFailure) *apiutil.APIError {
	cause := errors.New(strings.ToLower(strings.TrimPrefix(failure.String(), "AUTHORIZATION_FAILURE_")))
	switch failure {
	case pb.AuthorizationFailure_AUTHORIZATION_FAILURE_CLIENT_REQUIRED:
		return apiutil.NewError(http.StatusConflict, "oauth_client_required", authorizationFailures[failure], cause)
	case pb.AuthorizationFailure_AUTHORIZATION_FAILURE_NOT_DISCOVERED:
		return apiutil.NewError(http.StatusUnprocessableEntity, "oauth_not_discovered", authorizationFailures[failure], cause)
	case pb.AuthorizationFailure_AUTHORIZATION_FAILURE_UNREACHABLE:
		return apiutil.NewError(http.StatusUnprocessableEntity, "oauth_unreachable", authorizationFailures[failure], cause)
	}
	return apiutil.NewError(http.StatusConflict, "oauth_failed", authorizationFailures[failure], cause)
}

func (s *Service) discoverAuthorization(ctx context.Context, a resourceAccess, endpoint string, known oauth.Settings) (oauth.Settings, []string, *apiutil.APIError) {
	target, err := s.authorizationRuntime(a)
	if err != nil {
		return known, nil, clusterCallError(err)
	}
	raw, err := json.Marshal(known)
	if err != nil {
		return known, nil, apiutil.RequestFailed(err)
	}
	ctx, cancel := context.WithTimeout(ctx, authorizationCallTimeout)
	defer cancel()
	found, err := target.discover(ctx, &pb.DiscoverAuthorizationRequest{
		Scope:       a.configurationScope(),
		EndpointUrl: endpoint,
		KnownJson:   raw,
	})
	if err != nil {
		return known, nil, clusterCallError(err)
	}
	if found.Failure != pb.AuthorizationFailure_AUTHORIZATION_FAILURE_NONE {
		return known, nil, authorizationRefused(found.Failure)
	}
	var settings oauth.Settings
	if err := json.Unmarshal(found.SettingsJson, &settings); err != nil {
		return known, nil, apiutil.RequestFailed(fmt.Errorf("decode OAuth settings: %w", err))
	}
	return settings, found.SupportedScopes, nil
}

func (s *Service) respondDiscovery(w http.ResponseWriter, r *http.Request, a resourceAccess) {
	var req gatewayapi.DiscoverAuthorizationRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	settings, scopes, apiErr := s.discoverAuthorization(r.Context(), a, strings.TrimSpace(req.EndpointUrl), oauth.Settings{})
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.DiscoveredAuthorization{
		Oauth: gatewayapi.OAuthSettings{
			Issuer:                nonEmpty(settings.Issuer),
			AuthorizationEndpoint: nonEmpty(settings.AuthorizationEndpoint),
			TokenEndpoint:         nonEmpty(settings.TokenEndpoint),
			RegistrationEndpoint:  nonEmpty(settings.RegistrationEndpoint),
			Resource:              nonEmpty(settings.Resource),
			Scopes:                &settings.Scopes,
		},
		SupportedScopes: append([]string{}, scopes...),
	})
}

// authorizationSession returns the browser session that a sign-in is bound to.
func authorizationSession(ctx context.Context) (gatewayClaims, *apiutil.APIError) {
	claims, apiErr := externalWorkspaceClaims(ctx)
	if apiErr != nil {
		return claims, apiErr
	}
	if claims.BrowserSessionID == "" {
		return claims, apiutil.Forbidden("Provider sign-in needs a browser session", errors.New("token has no browser session"))
	}
	return claims, nil
}

func (s *Service) callbackURL(raw string) (string, *apiutil.APIError) {
	parsed, err := url.Parse(raw)
	valid := err == nil && parsed.Path == oauthCallbackPath && parsed.RawQuery == "" && parsed.Fragment == "" && parsed.User == nil &&
		slices.Contains(s.cfg.AllowedWebOrigins, parsed.Scheme+"://"+parsed.Host)
	if !valid {
		return "", invalidRequest(gatewayapi.FieldError{
			Field:   "redirect_url",
			Message: "must be the web app's OAuth callback",
		})
	}
	return raw, nil
}

// saveAuthorization records what a sign-in is for. Repeating a request finds
// the same row, and a changed one is refused.
func (s *Service) saveAuthorization(ctx context.Context, a resourceAccess, id uuid.UUID, name string, intent []byte, request authorizationRequest) (gatewaydb.ProviderAuthorization, *apiutil.APIError) {
	claims, apiErr := authorizationSession(ctx)
	if apiErr != nil {
		return gatewaydb.ProviderAuthorization{}, apiErr
	}
	raw, err := json.Marshal(request)
	if err != nil {
		return gatewaydb.ProviderAuthorization{}, apiutil.RequestFailed(err)
	}
	installation, err := uuid.Parse(a.installationID)
	row, err := s.db.queries.GatewaySaveAuthorization(ctx, gatewaydb.GatewaySaveAuthorizationParams{
		ID:               id,
		OrganizationID:   a.organizationID,
		WorkspaceID:      a.workspaceID,
		InstallationID:   pgtype.UUID{Bytes: installation, Valid: err == nil},
		ActorID:          claims.UserID,
		BrowserSessionID: claims.BrowserSessionID,
		ResourceName:     name,
		Intent:           intent,
		Request:          raw,
		ExpiresAt:        time.Now().Add(oauth.FlowLifetime),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, errCredentialReused
	}
	if err != nil {
		return row, apiutil.RequestFailed(fmt.Errorf("save sign-in: %w", err))
	}
	return row, nil
}

// hostedIntent binds a sign-in on Hosted, where no cluster reserves the
// resource first.
func hostedIntent(a resourceAccess, id uuid.UUID, kind custody.Kind, resource custody.Resource, expected uuid.UUID, cfg any) ([]byte, *apiutil.APIError) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	purpose := custody.PurposeCreate
	if resource.UID != "" {
		purpose = custody.PurposeReplace
	}
	intent, err := jsonv2.Marshal(custody.Descriptor{
		Binding: custody.Binding{
			Operation:        id,
			Actor:            a.userID,
			Organization:     a.organizationID,
			Workspace:        a.workspaceID,
			Kind:             kind,
			Purpose:          purpose,
			Resource:         resource,
			ExpectedRevision: expected,
		},
		Configuration: jsontext.Value(raw),
	})
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	return intent, nil
}

// beginAuthorization asks the target for a challenge and binds the state that
// its provider will return.
func (s *Service) beginAuthorization(ctx context.Context, a resourceAccess, row gatewaydb.ProviderAuthorization, client gatewayapi.AuthorizationClient, envelope string) (gatewayapi.Authorization, *apiutil.APIError) {
	var zero gatewayapi.Authorization
	var request authorizationRequest
	if err := json.Unmarshal(row.Request, &request); err != nil {
		return zero, apiutil.RequestFailed(fmt.Errorf("decode sign-in: %w", err))
	}
	stored, apiErr := s.storedCredential(ctx, row)
	if apiErr != nil {
		return zero, apiErr
	}
	if stored != nil {
		// The cluster may hold the credential from here on, so ending this
		// operation has to ask it.
		begun, err := s.db.queries.GatewayBeginCredentialAuthorization(ctx, row.ID)
		if err != nil {
			return zero, apiutil.RequestFailed(fmt.Errorf("begin sign-in: %w", err))
		}
		if begun == 0 {
			return zero, authorizationRefused(pb.AuthorizationFailure_AUTHORIZATION_FAILURE_EXPIRED)
		}
	}
	target, err := s.authorizationRuntime(a)
	if err != nil {
		return zero, clusterCallError(err)
	}
	call, cancel := context.WithTimeout(ctx, authorizationCallTimeout)
	defer cancel()
	challenge, err := target.begin(call, &pb.BeginAuthorizationRequest{
		Authorization: authorizationRef(a, row),
		RedirectUrl:   request.RedirectURL,
		Client:        envelope,
		ClientId:      ptr.Deref(client.ClientId, ""),
		ClientSecret:  ptr.Deref(client.ClientSecret, ""),
	})
	if err != nil {
		return zero, clusterCallError(err)
	}
	if challenge.Failure != pb.AuthorizationFailure_AUTHORIZATION_FAILURE_NONE {
		s.abandonCredential(ctx, stored)
		return zero, authorizationRefused(challenge.Failure)
	}
	sum := sha256.Sum256([]byte(challenge.State))
	bound, err := s.db.queries.GatewaySetAuthorizationState(
		ctx, gatewaydb.GatewaySetAuthorizationStateParams{ID: row.ID, StateSha256: sum[:]},
	)
	if err != nil {
		return zero, apiutil.RequestFailed(fmt.Errorf("bind sign-in: %w", err))
	}
	if bound == 0 {
		return zero, errCredentialReused
	}
	view := gatewayapi.Authorization{
		Id:      row.ID,
		State:   gatewayapi.AuthorizationWaiting,
		Message: "Waiting for you to approve access.",
		Challenge: &gatewayapi.AuthorizationChallenge{
			Url:      challenge.Url,
			UserCode: nonEmpty(challenge.UserCode),
		},
	}
	if challenge.IntervalSeconds > 0 {
		view.Challenge.IntervalSeconds = &challenge.IntervalSeconds
	}
	return view, nil
}

func authorizationRef(a resourceAccess, row gatewaydb.ProviderAuthorization) *pb.AuthorizationRef {
	return &pb.AuthorizationRef{Scope: a.configurationScope(), Intent: row.Intent}
}

// storedCredential returns the credential operation behind a sign-in. Hosted
// and subscriptions have none.
func (s *Service) storedCredential(ctx context.Context, row gatewaydb.ProviderAuthorization) (*gatewaydb.CredentialOperation, *apiutil.APIError) {
	if !row.InstallationID.Valid {
		return nil, nil
	}
	op, err := s.db.queries.GatewayGetCredential(ctx, row.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, apiutil.RequestFailed(fmt.Errorf("read sign-in credential: %w", err))
	}
	return &op, nil
}

func operationScope(op gatewaydb.CredentialOperation) credentialScope {
	return credentialScope{
		installationID: op.InstallationID,
		organizationID: op.OrganizationID,
		workspaceID:    op.WorkspaceID.String,
		kind:           custody.Kind(op.Kind),
		agentUID:       op.AgentUid,
	}
}

// abandonCredential releases what a failed sign-in had reserved. The cluster
// decides whether it was stored after all.
func (s *Service) abandonCredential(ctx context.Context, op *gatewaydb.CredentialOperation) {
	if op == nil {
		return
	}
	_, apiErr := s.cancelCredential(context.WithoutCancel(ctx), operationScope(*op), op.ID)
	if apiErr != nil && apiErr.Status >= http.StatusInternalServerError {
		slog.WarnContext(ctx, "release sign-in reservation", slog.String("authorization_id", op.ID.String()), slog.Any("err", apiErr.Cause))
	}
}

func errForeignAuthorization(cause string) *apiutil.APIError {
	return apiutil.NewError(
		http.StatusForbidden, "oauth_foreign", "This sign-in belongs to a different session. Start again.",
		errors.New(cause),
	)
}

// authorizeRow checks that the caller started the sign-in in this browser
// session, may still change its resource, and that it is on the same target.
func (s *Service) authorizeRow(ctx context.Context, row gatewaydb.ProviderAuthorization) (context.Context, resourceAccess, custody.Descriptor, *apiutil.APIError) {
	var a resourceAccess
	d, err := custody.ParseDescriptor(row.Intent)
	if err != nil {
		return ctx, a, d, apiutil.RequestFailed(err)
	}
	claims, apiErr := authorizationSession(ctx)
	if apiErr != nil {
		return ctx, a, d, apiErr
	}
	foreign := claims.UserID != row.ActorID || claims.BrowserSessionID != row.BrowserSessionID ||
		claims.OrganizationID != row.OrganizationID || claims.WorkspaceID != row.WorkspaceID
	if foreign {
		return ctx, a, d, errForeignAuthorization("sign-in was started by another session")
	}
	auth, ok := requestAuthState(ctx)
	if !ok {
		return ctx, a, d, apiutil.RequestFailed(errors.New("missing request authentication"))
	}
	var installation string
	if row.InstallationID.Valid {
		installation = uuid.UUID(row.InstallationID.Bytes).String()
	}
	if auth.targetID != "" && auth.targetID != installation {
		return ctx, a, d, errForeignAuthorization("request names another target")
	}
	replaces := d.Purpose == custody.PurposeReplace

	switch d.Kind {
	case custody.KindAgentSecret:
		var cfg secretstore.Configuration
		if cfg, err = secretstore.ParseConfiguration(d.Configuration); err != nil {
			return ctx, a, d, apiutil.RequestFailed(err)
		}
		ctx = placedAgents(ctx)
		a, apiErr = s.resolveAgentAccess(ctx, cfg.Agent, authorization.OperationWriteSharedSecret)
		if apiErr != nil {
			return ctx, a, d, apiErr
		}
		auth.workspaceID, auth.tenantNamespace = a.workspaceID, a.namespace
		auth.installationID, auth.workspaceUID = a.installationID, a.owner.UID
	default:
		// A provider's callback cannot name the cluster, but the sign-in does.
		if row.WorkspaceID == "" {
			auth.targetID = installation
		}
		ctx = context.WithValue(ctx, authContextKey{}, auth)
		operation := authorization.OperationCreateMCPConnection
		creator := s.requireMCPCreator
		if replaces {
			operation = authorization.OperationReauthenticateMCPConnection
		}
		if d.Kind == custody.KindInferenceProvider {
			operation, creator = authorization.OperationCreateInferenceProvider, s.requireInferenceCreator
			if replaces {
				operation = authorization.OperationUpdateInferenceProvider
			}
		}
		var name string
		if replaces {
			name = row.ResourceName
		}
		if a, apiErr = s.configurationAccess(ctx, row.WorkspaceID, name, operation, true, creator); apiErr != nil {
			return ctx, a, d, apiErr
		}
	}
	if a.installationID != installation {
		return ctx, a, d, errForeignAuthorization("sign-in was started for another target")
	}
	return context.WithValue(ctx, authContextKey{}, auth), a, d, nil
}

func (s *Service) loadAuthorization(ctx context.Context, id uuid.UUID) (context.Context, gatewaydb.ProviderAuthorization, resourceAccess, custody.Descriptor, *apiutil.APIError) {
	row, err := s.db.queries.GatewayGetAuthorization(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ctx, row, resourceAccess{}, custody.Descriptor{}, authorizationRefused(pb.AuthorizationFailure_AUTHORIZATION_FAILURE_EXPIRED)
	}
	if err != nil {
		return ctx, row, resourceAccess{}, custody.Descriptor{}, apiutil.RequestFailed(fmt.Errorf("read sign-in: %w", err))
	}
	ctx, a, d, apiErr := s.authorizeRow(ctx, row)
	return ctx, row, a, d, apiErr
}

// SubmitAuthorizationClient handles POST /api/authorization/{authorizationId}/client.
func (s *Service) SubmitAuthorizationClient(w http.ResponseWriter, r *http.Request, id gatewayapi.AuthorizationIDPath) {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req gatewayapi.SubmitCredentialRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	ctx, row, a, _, apiErr := s.loadAuthorization(r.Context(), id)
	if apiErr == nil && a.installationID == "" {
		apiErr = apiutil.Conflict("Hosted sign-ins do not use encrypted clients", errors.New("encrypted OAuth client submitted for Hosted"))
	}
	var view gatewayapi.Authorization
	if apiErr == nil {
		view, apiErr = s.beginAuthorization(ctx, a, row, gatewayapi.AuthorizationClient{}, req.Envelope)
	}
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

// CompleteAuthorization handles POST /api/authorization/complete. The code is
// relayed at most once and never written down here.
func (s *Service) CompleteAuthorization(w http.ResponseWriter, r *http.Request) {
	var req gatewayapi.CompleteAuthorizationRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	view, apiErr := s.completeAuthorization(r.Context(), req)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) completeAuthorization(ctx context.Context, req gatewayapi.CompleteAuthorizationRequest) (gatewayapi.Authorization, *apiutil.APIError) {
	var zero gatewayapi.Authorization
	sum := sha256.Sum256([]byte(req.State))
	row, err := s.db.queries.GatewayFindAuthorization(ctx, sum[:])
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, authorizationRefused(pb.AuthorizationFailure_AUTHORIZATION_FAILURE_EXPIRED)
	}
	if err != nil {
		return zero, apiutil.RequestFailed(fmt.Errorf("read sign-in: %w", err))
	}
	ctx, a, d, apiErr := s.authorizeRow(ctx, row)
	if apiErr != nil {
		return zero, apiErr
	}
	answered, err := s.db.queries.GatewayAnswerAuthorization(ctx, row.ID)
	if err != nil {
		return zero, apiutil.RequestFailed(fmt.Errorf("claim sign-in: %w", err))
	}
	if answered == 0 {
		failure := pb.AuthorizationFailure_AUTHORIZATION_FAILURE_EXPIRED
		if row.AnsweredAt.Valid || time.Now().Before(row.ExpiresAt) {
			failure = pb.AuthorizationFailure_AUTHORIZATION_FAILURE_USED
		}
		return zero, authorizationRefused(failure)
	}
	if apiErr := s.checkSubscriptionIntent(ctx, d); apiErr != nil {
		return zero, apiErr
	}
	target, err := s.authorizationRuntime(a)
	if err != nil {
		return zero, clusterCallError(err)
	}
	call, cancel := context.WithTimeout(ctx, authorizationCallTimeout)
	defer cancel()
	result, err := target.complete(call, &pb.CompleteAuthorizationRequest{
		Authorization: authorizationRef(a, row),
		State:         req.State,
		Code:          ptr.Deref(req.Code, ""),
		Issuer:        ptr.Deref(req.Issuer, ""),
		Denied:        req.Error != nil || req.Code == nil,
	})
	if link.Undelivered(err) {
		// The code never arrived and is not kept for later.
		s.abandonAuthorization(ctx, row)
		return zero, apiutil.NewError(http.StatusServiceUnavailable, "cluster_unavailable",
			"This cluster is not connected, so the sign-in could not be finished. Reconnect it, then sign in again.", err)
	}
	if err != nil {
		return zero, clusterCallError(err)
	}
	return s.settleAuthorization(ctx, a, row, d, result)
}

// abandonAuthorization ends a sign-in that can no longer finish.
func (s *Service) abandonAuthorization(ctx context.Context, row gatewaydb.ProviderAuthorization) {
	stored, apiErr := s.storedCredential(ctx, row)
	if apiErr != nil {
		slog.WarnContext(ctx, "read abandoned sign-in", slog.Any("err", apiErr.Cause))
		return
	}
	s.abandonCredential(ctx, stored)
}

// GetAuthorization handles GET /api/authorization/{authorizationId}. It reads
// the target's evidence, which finishes a sign-in whose reply was lost.
func (s *Service) GetAuthorization(w http.ResponseWriter, r *http.Request, id gatewayapi.AuthorizationIDPath) {
	s.advanceAuthorization(w, r, id, func(ctx context.Context, target authorizationRuntime, ref *pb.AuthorizationRef) (*pb.AuthorizationResult, error) {
		return target.status(ctx, ref)
	})
}

// PollAuthorization handles POST /api/authorization/{authorizationId}/poll.
func (s *Service) PollAuthorization(w http.ResponseWriter, r *http.Request, id gatewayapi.AuthorizationIDPath) {
	s.advanceAuthorization(w, r, id, func(ctx context.Context, target authorizationRuntime, ref *pb.AuthorizationRef) (*pb.AuthorizationResult, error) {
		result, err := target.poll(ctx, ref)
		if err == nil && result.Failure == pb.AuthorizationFailure_AUTHORIZATION_FAILURE_USED {
			// An earlier poll finished it, and only its reply was lost.
			return target.status(ctx, ref)
		}
		return result, err
	})
}

func (s *Service) advanceAuthorization(w http.ResponseWriter, r *http.Request, id uuid.UUID, advance func(context.Context, authorizationRuntime, *pb.AuthorizationRef) (*pb.AuthorizationResult, error)) {
	ctx, row, a, d, apiErr := s.loadAuthorization(r.Context(), id)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if apiErr := s.checkSubscriptionIntent(ctx, d); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	target, err := s.authorizationRuntime(a)
	if err != nil {
		apiutil.WriteError(w, r, clusterCallError(err))
		return
	}
	call, cancel := context.WithTimeout(ctx, authorizationCallTimeout)
	defer cancel()
	ref := authorizationRef(a, row)
	result, err := advance(call, target, ref)
	overdue := row.AnsweredAt.Valid && time.Since(row.AnsweredAt.Time) > authorizationCallTimeout
	if err == nil && overdue && result.State == pb.AuthorizationState_AUTHORIZATION_STATE_WAITING {
		// The code was lost on its way, and the browser cannot send it again.
		result, err = target.cancel(call, ref)
	}
	if err != nil {
		apiutil.WriteError(w, r, clusterCallError(err))
		return
	}
	view, apiErr := s.settleAuthorization(ctx, a, row, d, result)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

// CancelAuthorization handles POST /api/authorization/{authorizationId}/cancel.
func (s *Service) CancelAuthorization(w http.ResponseWriter, r *http.Request, id gatewayapi.AuthorizationIDPath) {
	ctx, row, a, d, apiErr := s.loadAuthorization(r.Context(), id)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	// Releasing the reservation is durable, so it also works offline.
	s.abandonAuthorization(ctx, row)
	if _, err := s.db.queries.GatewayAnswerAuthorization(ctx, row.ID); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("cancel sign-in: %w", err)))
		return
	}
	var result *pb.AuthorizationResult
	target, err := s.authorizationRuntime(a)
	if err == nil {
		call, cancel := context.WithTimeout(ctx, authorizationCallTimeout)
		defer cancel()
		result, err = target.cancel(call, authorizationRef(a, row))
	}
	view := gatewayapi.Authorization{
		Id:      row.ID,
		State:   gatewayapi.AuthorizationFailed,
		Message: "Sign-in canceled.",
	}
	if a.installationID == "" {
		if err != nil {
			apiutil.WriteError(w, r, clusterCallError(err))
			return
		}
		var apiErr *apiutil.APIError
		if view, apiErr = s.cancelHostedSave(ctx, view, row, d, result); apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
	} else if err != nil {
		slog.WarnContext(ctx, "cancel provider sign-in", slog.String("authorization_id", d.Operation.String()), slog.Any("err", err))
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

// signInChange returns the save that a Hosted sign-in started. Callers choose
// the IDs of sign-ins and of other changes, so an equal ID proves nothing.
func (s *Service) signInChange(ctx context.Context, row gatewaydb.ProviderAuthorization, d custody.Descriptor) (gatewaydb.ConfigurationChange, error) {
	var kind, name string
	switch d.Kind {
	case custody.KindMCPConnection:
		kind, name = mcpKind, row.ResourceName
	case custody.KindAgentSecret:
		cfg, err := secretstore.ParseConfiguration(d.Configuration)
		if err != nil {
			return gatewaydb.ConfigurationChange{}, err
		}
		kind, name = secretConfiguration, cfg.Agent+"/"+cfg.Key
	default:
		return gatewaydb.ConfigurationChange{}, pgx.ErrNoRows
	}
	action := "create"
	if d.Purpose == custody.PurposeReplace {
		action = "edit"
	}
	change, err := s.db.queries.ConfigurationAttempt(ctx, row.ID)
	if err != nil {
		return change, err
	}
	sameScope := change.OrganizationID == row.OrganizationID && change.WorkspaceID == row.WorkspaceID && change.InstallationID == ""
	if !sameScope || change.ActorID != row.ActorID || change.Kind != kind || change.Name != name || change.Action != action {
		return gatewaydb.ConfigurationChange{}, pgx.ErrNoRows
	}
	var request authorizationRequest
	if err := json.Unmarshal(row.Request, &request); err != nil {
		return gatewaydb.ConfigurationChange{}, err
	}
	digest, err := configurationDigest(request.Revision, authorizationRef(configurationRepairAccess(change), row))
	if err != nil {
		return gatewaydb.ConfigurationChange{}, err
	}
	if change.Digest != digest {
		return gatewaydb.ConfigurationChange{}, pgx.ErrNoRows
	}
	return change, nil
}

// cancelHostedSave settles the save that a sign-in had started, so that reading
// the sign-in later cannot resume it. The save may already have taken effect.
// Without one, only a sign-in that the target closed is canceled.
func (s *Service) cancelHostedSave(ctx context.Context, view gatewayapi.Authorization, row gatewaydb.ProviderAuthorization, d custody.Descriptor, result *pb.AuthorizationResult) (gatewayapi.Authorization, *apiutil.APIError) {
	change, err := s.signInChange(ctx, row, d)
	if err == nil && change.Outcome == "pending" {
		apiErr := configurationRepairs[change.Kind](s, ctx, configurationRepairAccess(change), change)
		if apiErr != nil && apiErr.Status >= http.StatusInternalServerError {
			return view, apiErr
		}
		change, err = s.signInChange(ctx, row, d)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if result.State != pb.AuthorizationState_AUTHORIZATION_STATE_FAILED {
			return view, apiutil.Conflict(
				"The provider is finishing this sign-in, so it was not canceled. Try again shortly.",
				errors.New("sign-in exchange is running"),
			)
		}
		return view, nil
	}
	if err != nil {
		return view, apiutil.RequestFailed(fmt.Errorf("read canceled sign-in: %w", err))
	}
	if change.Outcome == "saved" {
		view.State, view.Message = gatewayapi.AuthorizationCompleted, "Signed in before it could be canceled."
	}
	return view, nil
}

func (s *Service) settleAuthorization(ctx context.Context, a resourceAccess, row gatewaydb.ProviderAuthorization, d custody.Descriptor, result *pb.AuthorizationResult) (gatewayapi.Authorization, *apiutil.APIError) {
	view := gatewayapi.Authorization{Id: row.ID}
	switch result.State {
	case pb.AuthorizationState_AUTHORIZATION_STATE_WAITING:
		view.State, view.Message = gatewayapi.AuthorizationWaiting, "Waiting for you to approve access."
		return view, nil
	case pb.AuthorizationState_AUTHORIZATION_STATE_EXCHANGING:
		stored, apiErr := s.storedCredential(ctx, row)
		if apiErr != nil {
			return view, apiErr
		}
		view.State, view.Message = gatewayapi.AuthorizationWaiting, "Finishing the sign-in."
		if stored != nil && (stored.State == gatewaydb.CredentialStateClosing || stored.State == gatewaydb.CredentialStateClosed) {
			view.State, view.Message = gatewayapi.AuthorizationFailed, "This sign-in ended before it finished. Start again."
		}
		return view, nil
	case pb.AuthorizationState_AUTHORIZATION_STATE_HELD:
		if d.Kind == custody.KindInferenceProvider {
			return s.heldSubscription(ctx, a, view, result.Models)
		}
		return s.saveHostedAuthorization(ctx, a, view, row, d)
	case pb.AuthorizationState_AUTHORIZATION_STATE_STORED:
		if row.InstallationID.Valid {
			return s.activateAuthorization(ctx, view, row, result.Receipt)
		}
		return s.saveHostedAuthorization(ctx, a, view, row, d)
	}
	s.abandonAuthorization(ctx, row)
	view.State, view.Message = gatewayapi.AuthorizationFailed, authorizationFailures[result.Failure]
	return view, nil
}

func (s *Service) heldSubscription(ctx context.Context, a resourceAccess, view gatewayapi.Authorization, found *pb.SubscriptionModels) (gatewayapi.Authorization, *apiutil.APIError) {
	models, apiErr := subscriptionModels(found)
	if apiErr != nil {
		return view, apiErr
	}
	view.State, view.Message = gatewayapi.AuthorizationCompleted, "Signed in."
	view.Models, view.Provenance = &models.Models, &models.Provenance
	a.eventAction = "create_oauth_ticket"
	err := s.recordResourceEvent(ctx, a, view.Id.String(), gatewaydb.EventTrailResultSucceeded)
	if err != nil {
		return view, apiutil.RequestFailed(err)
	}
	return view, nil
}

func subscriptionModels(found *pb.SubscriptionModels) (gatewayapi.InferenceModelSuggestions, *apiutil.APIError) {
	var models []agentzv1alpha1.InferenceModel
	switch {
	case found.GetFailure() == pb.AuthorizationFailure_AUTHORIZATION_FAILURE_SUBSCRIPTION_DISABLED:
		return gatewayapi.InferenceModelSuggestions{}, authorizationRefused(found.Failure)
	case found.GetFailure() == pb.AuthorizationFailure_AUTHORIZATION_FAILURE_SIGN_IN_REQUIRED:
		return gatewayapi.InferenceModelSuggestions{}, apiutil.NewError(http.StatusBadGateway, "oauth_refresh_failed",
			authorizationFailures[found.Failure], errors.New("subscription needs a new sign-in"))
	case found.GetFailure() != pb.AuthorizationFailure_AUTHORIZATION_FAILURE_NONE:
		return gatewayapi.InferenceModelSuggestions{}, apiutil.NewError(http.StatusBadGateway, "model_discovery_failed",
			"The subscription's models could not be listed. Try again.", errors.New("subscription model discovery failed"))
	}
	if err := json.Unmarshal(found.GetModelsJson(), &models); err != nil {
		return gatewayapi.InferenceModelSuggestions{}, apiutil.RequestFailed(fmt.Errorf("decode subscription models: %w", err))
	}
	return gatewayapi.InferenceModelSuggestions{
		Models:     modelSuggestionsToAPI(models),
		Provenance: gatewayapi.InferenceModelSuggestionsProvenance(found.Provenance),
	}, nil
}

// activateAuthorization records the cluster's receipt and has the usual
// delivery switch the resource to the new credential.
func (s *Service) activateAuthorization(ctx context.Context, view gatewayapi.Authorization, row gatewaydb.ProviderAuthorization, receipt []byte) (gatewayapi.Authorization, *apiutil.APIError) {
	op, err := s.db.queries.GatewayGetCredential(ctx, row.ID)
	if err != nil {
		return view, apiutil.RequestFailed(fmt.Errorf("read sign-in credential: %w", err))
	}
	if _, err := verifyReceipt(op, receipt); err != nil {
		return view, apiutil.RequestFailed(err)
	}
	err = pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		recorded, err := gatewaydb.New(tx).GatewayRecordAuthorizedCredential(ctx, gatewaydb.GatewayRecordAuthorizedCredentialParams{
			ID:      row.ID,
			Receipt: receipt,
		})
		if err != nil || recorded == 0 {
			// It was recorded before, or canceled during the exchange.
			return err
		}
		return s.enqueueCredential(ctx, tx, op.ID, op.InstallationID, 0)
	})
	if err != nil {
		return view, apiutil.RequestFailed(fmt.Errorf("record sign-in receipt: %w", err))
	}
	if op, err = s.db.queries.GatewayGetCredential(ctx, row.ID); err != nil {
		return view, apiutil.RequestFailed(fmt.Errorf("read sign-in credential: %w", err))
	}
	credential := credentialView(op)
	view.Credential, view.State, view.Message = &credential, gatewayapi.AuthorizationCompleted, "Signed in. "+credential.Message
	switch op.State {
	case gatewaydb.CredentialStateClosing, gatewaydb.CredentialStateClosed, gatewaydb.CredentialStateRemoving, gatewaydb.CredentialStateRemoved:
		view.State, view.Message = gatewayapi.AuthorizationFailed, credential.Message
	}
	return view, nil
}

func (s *Service) saveHostedAuthorization(ctx context.Context, a resourceAccess, view gatewayapi.Authorization, row gatewaydb.ProviderAuthorization, d custody.Descriptor) (gatewayapi.Authorization, *apiutil.APIError) {
	var request authorizationRequest
	if err := json.Unmarshal(row.Request, &request); err != nil {
		return view, apiutil.RequestFailed(fmt.Errorf("decode sign-in: %w", err))
	}
	var apiErr *apiutil.APIError
	if d.Kind == custody.KindAgentSecret {
		view.Warning, apiErr = s.saveSignedInSecret(ctx, a, row, d, request)
	} else {
		write := &pb.MCPConnectionWrite{}
		if d.Purpose == custody.PurposeCreate {
			cfg, err := internalmcp.ParseConfiguration(d.Configuration)
			if err != nil {
				return view, apiutil.RequestFailed(err)
			}
			spec, err := cfg.Spec()
			if err != nil {
				return view, apiutil.RequestFailed(err)
			}
			if write.SpecJson, err = json.Marshal(spec); err != nil {
				return view, apiutil.RequestFailed(err)
			}
		}
		_, apiErr = s.saveMCPConnection(
			ctx, a, row.ResourceName, row.ID, request.Revision, write,
			&hostedMCPCredential{signIn: authorizationRef(a, row)},
		)
	}
	if apiErr != nil && (apiErr.Status == http.StatusConflict || apiErr.Status == http.StatusNotFound) {
		// A concurrent read or the repair job may have settled this save, and
		// what it saved may be gone.
		change, err := s.signInChange(ctx, row, d)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			apiErr = apiutil.RequestFailed(fmt.Errorf("read sign-in save: %w", err))
		case change.Outcome == "saved":
			apiErr = nil
		case change.Outcome == "pending":
			apiErr = configurationError(status.Error(codes.Unavailable, "the sign-in is being saved"))
		default:
			view.State, view.Message = gatewayapi.AuthorizationFailed, "This sign-in was not saved. Review the latest configuration, then start again."
			return view, nil
		}
	}
	if apiErr != nil {
		if apiErr.Status >= http.StatusInternalServerError {
			apiErr.Message = "Access was approved, but it could not be saved yet. Check whether it was saved before you start again."
		}
		return view, apiErr
	}
	view.State, view.Message = gatewayapi.AuthorizationCompleted, "Signed in."
	return view, nil
}

// StartMCPConnectionAuthorization handles POST /api/mcp-connection/authorization.
func (s *Service) StartMCPConnectionAuthorization(w http.ResponseWriter, r *http.Request, params gatewayapi.StartMCPConnectionAuthorizationParams) {
	ctx := r.Context()
	var req gatewayapi.StartMCPConnectionAuthorizationRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	name := strings.TrimSpace(req.Name)
	a, apiErr := s.mcpAccess(ctx, ptr.Deref(params.XAgentZWorkspaceID, ""), "", authorization.OperationCreateMCPConnection)
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	view, apiErr := s.startMCPAuthorization(ctx, a, name, req)
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) startMCPAuthorization(ctx context.Context, a resourceAccess, name string, req gatewayapi.StartMCPConnectionAuthorizationRequest) (gatewayapi.Authorization, *apiutil.APIError) {
	var zero gatewayapi.Authorization
	redirect, apiErr := s.callbackURL(req.RedirectUrl)
	if apiErr != nil {
		return zero, apiErr
	}
	if fields := validateMCPConnectionName(name, "name"); len(fields) > 0 {
		return zero, invalidRequest(fields...)
	}
	cfg := internalmcp.Configuration{
		Name:               name,
		URL:                strings.TrimSpace(req.Endpoint.Url),
		Headers:            req.Endpoint.Headers,
		Timeout:            strings.TrimSpace(ptr.Deref(req.Endpoint.Timeout, "")),
		InsecureSkipVerify: req.Endpoint.InsecureSkipVerify,
		Location:           authLocationFromRequest(req.Auth.Location),
	}
	row, err := s.db.queries.GatewayGetAuthorization(ctx, req.Id)
	switch {
	case err == nil:
		// Discovery may answer differently now, so keep what was authorized.
		d, err := custody.ParseDescriptor(row.Intent)
		if err != nil {
			return zero, apiutil.RequestFailed(err)
		}
		known, err := internalmcp.ParseConfiguration(d.Configuration)
		if err != nil || known.Name != name || known.OAuth == nil {
			return zero, errCredentialReused
		}
		cfg.OAuth = known.OAuth
	case errors.Is(err, pgx.ErrNoRows):
		if a.installationID == "" {
			_, apiErr := s.getMCPConnection(ctx, a.namespace, name)
			if apiErr == nil {
				return zero, errCredentialNameTaken
			}
			if apiErr.Status != http.StatusNotFound {
				return zero, apiErr
			}
		}
		settings, _, apiErr := s.discoverAuthorization(ctx, a, cfg.URL, oauth.Settings{
			Issuer:                strings.TrimSpace(ptr.Deref(req.Auth.Issuer, "")),
			AuthorizationEndpoint: strings.TrimSpace(ptr.Deref(req.Auth.AuthorizationEndpoint, "")),
			TokenEndpoint:         strings.TrimSpace(ptr.Deref(req.Auth.TokenEndpoint, "")),
			RegistrationEndpoint:  strings.TrimSpace(ptr.Deref(req.Auth.RegistrationEndpoint, "")),
			Resource:              strings.TrimSpace(ptr.Deref(req.Auth.Resource, "")),
			Scopes:                ptr.Deref(req.Auth.Scopes, nil),
		})
		if apiErr != nil {
			return zero, apiErr
		}
		cfg.OAuth = &settings
	default:
		return zero, apiutil.RequestFailed(fmt.Errorf("read sign-in: %w", err))
	}
	spec, err := cfg.Spec()
	if err != nil {
		return zero, invalidRequest(gatewayapi.FieldError{
			Field:   "endpoint.timeout",
			Message: "must be a valid duration",
		})
	}
	// The browser compares the address that will be stored.
	mcpconnwebhook.ApplyDefaults(&spec)
	cfg.URL = spec.Endpoint.URL

	request := authorizationRequest{RedirectURL: redirect, ManualClient: req.Client != nil}
	if a.installationID == "" {
		intent, apiErr := hostedIntent(a, req.Id, custody.KindMCPConnection, custody.Resource{}, uuid.Nil, cfg)
		if apiErr != nil {
			return zero, apiErr
		}
		return s.startAuthorization(ctx, a, req.Id, name, intent, request, req.Client, nil)
	}
	prepared, apiErr := s.prepareMCPConnection(ctx, a, cfg, req.Id)
	if apiErr != nil {
		return zero, apiErr
	}
	return s.startAuthorization(ctx, a, req.Id, name, prepared.Descriptor, request, req.Client, &prepared)
}

// startAuthorization saves a sign-in and begins it, unless the browser must
// encrypt a client for the cluster first.
func (s *Service) startAuthorization(ctx context.Context, a resourceAccess, id uuid.UUID, name string, intent []byte, request authorizationRequest, client *gatewayapi.AuthorizationClient, prepared *gatewayapi.PreparedCredential) (gatewayapi.Authorization, *apiutil.APIError) {
	manual := ptr.Deref(client, gatewayapi.AuthorizationClient{})
	if a.installationID != "" && (manual.ClientId != nil || manual.ClientSecret != nil) {
		return gatewayapi.Authorization{}, apiutil.NewError(http.StatusConflict, "encryption_required",
			"This runs on your own cluster. Encrypt the client ID and secret before you submit them",
			errors.New("plaintext OAuth client submitted for a customer cluster"))
	}
	if a.installationID == "" && client != nil && (ptr.Deref(manual.ClientId, "") == "" || ptr.Deref(manual.ClientSecret, "") == "") {
		return gatewayapi.Authorization{}, invalidRequest(
			gatewayapi.FieldError{Field: "client.client_id", Message: "required"},
			gatewayapi.FieldError{Field: "client.client_secret", Message: "required"},
		)
	}
	row, apiErr := s.saveAuthorization(ctx, a, id, name, intent, request)
	if apiErr != nil {
		return gatewayapi.Authorization{}, apiErr
	}
	if prepared != nil && request.ManualClient {
		return gatewayapi.Authorization{
			Id:       id,
			State:    gatewayapi.AuthorizationClientRequired,
			Prepared: prepared,
			Warning:  prepared.Warning,
			Message:  "Encrypt the client ID and client secret to continue.",
		}, nil
	}
	view, apiErr := s.beginAuthorization(ctx, a, row, manual, "")
	if apiErr == nil && prepared != nil {
		view.Warning = prepared.Warning
	}
	return view, apiErr
}

// StartMCPConnectionReauthorization handles POST /api/mcp-connection/{name}/authorization.
func (s *Service) StartMCPConnectionReauthorization(w http.ResponseWriter, r *http.Request, name gatewayapi.MCPConnectionNamePath, params gatewayapi.StartMCPConnectionReauthorizationParams) {
	ctx := r.Context()
	var req gatewayapi.StartMCPConnectionReauthorizationRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	a, apiErr := s.mcpAccess(ctx, ptr.Deref(params.XAgentZWorkspaceID, ""), name, authorization.OperationReauthenticateMCPConnection)
	var view gatewayapi.Authorization
	if apiErr == nil {
		view, apiErr = s.startMCPReauthorization(ctx, a, name, req)
	}
	if apiErr != nil {
		s.rejectResource(w, r, a, name, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) startMCPReauthorization(ctx context.Context, a resourceAccess, name string, req gatewayapi.StartMCPConnectionReauthorizationRequest) (gatewayapi.Authorization, *apiutil.APIError) {
	var zero gatewayapi.Authorization
	redirect, apiErr := s.callbackURL(req.RedirectUrl)
	if apiErr != nil {
		return zero, apiErr
	}
	conn, _, err := s.readMCPConnection(ctx, a, name)
	if err != nil {
		return zero, configurationError(err)
	}
	if configuration.Revision(&conn) != req.Revision {
		return zero, configurationConflict()
	}
	if conn.Spec.Auth == nil || conn.Spec.Auth.OAuth == nil {
		return zero, apiutil.BadRequest("This connection does not use OAuth", errBadRequest)
	}
	request := authorizationRequest{
		RedirectURL:  redirect,
		Revision:     req.Revision,
		ManualClient: req.Client != nil,
	}
	if a.installationID != "" {
		scope, err := a.credentialScope(custody.KindMCPConnection)
		if err != nil {
			return zero, apiutil.RequestFailed(err)
		}
		// The credential's path starts with the cluster's namespace for this scope.
		conn.Namespace = agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, a.workspaceID)
		if a.workspaceID == "" {
			conn.Namespace = agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, a.organizationID)
		}
		// Without a revision this stays zero, which no active credential has.
		checked, _ := uuid.Parse(internalmcp.Revision(&conn))
		prepared, apiErr := s.prepareCredential(ctx, credentialIntent{
			credentialScope:  scope,
			id:               req.Id,
			actorID:          a.userID,
			purpose:          gatewaydb.CredentialPurposeReplace,
			resourceName:     name,
			expectedRevision: &checked,
		})
		if apiErr != nil {
			return zero, apiErr
		}
		return s.startAuthorization(ctx, a, req.Id, name, prepared.Descriptor, request, req.Client, &prepared)
	}
	current := conn.Spec.Auth.OAuth
	cfg := internalmcp.Configuration{
		Name:               name,
		URL:                conn.Spec.Endpoint.URL,
		Headers:            conn.Spec.Endpoint.Headers,
		InsecureSkipVerify: conn.Spec.Endpoint.InsecureSkipVerify,
		Location:           current.Location,
		OAuth: &oauth.Settings{
			Issuer:                current.Issuer,
			AuthorizationEndpoint: current.AuthorizationEndpoint,
			TokenEndpoint:         current.TokenEndpoint,
			RegistrationEndpoint:  current.RegistrationEndpoint,
			Resource:              current.Resource,
			Scopes:                current.Scopes,
		},
	}
	// Older connections may not have a revision, which matches the zero value.
	expected, _ := uuid.Parse(internalmcp.Revision(&conn))
	resourceID, _ := uuid.Parse(conn.Annotations[configuration.ResourceID])
	intent, apiErr := hostedIntent(a, req.Id, custody.KindMCPConnection, custody.Resource{ID: resourceID, UID: conn.UID}, expected, cfg)
	if apiErr != nil {
		return zero, apiErr
	}
	return s.startAuthorization(ctx, a, req.Id, name, intent, request, req.Client, nil)
}

// DiscoverMCPConnectionAuthorization handles POST /api/mcp-connection/authorization/discovery.
func (s *Service) DiscoverMCPConnectionAuthorization(w http.ResponseWriter, r *http.Request, params gatewayapi.DiscoverMCPConnectionAuthorizationParams) {
	a, apiErr := s.mcpAccess(r.Context(), ptr.Deref(params.XAgentZWorkspaceID, ""), "", authorization.OperationCreateMCPConnection)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.respondDiscovery(w, r, a)
}

// StartInferenceProviderAuthorization handles POST /api/inference/provider/authorization.
func (s *Service) StartInferenceProviderAuthorization(w http.ResponseWriter, r *http.Request, params gatewayapi.StartInferenceProviderAuthorizationParams) {
	var req gatewayapi.StartInferenceProviderAuthorizationRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.startSubscriptionAuthorization(w, r, ptr.Deref(params.XAgentZWorkspaceID, ""), "", req.Id, req.Kind, "")
}

// StartInferenceProviderReauthorization handles POST /api/inference/provider/{providerName}/authorization.
func (s *Service) StartInferenceProviderReauthorization(w http.ResponseWriter, r *http.Request, name gatewayapi.InferenceProviderNamePath, params gatewayapi.StartInferenceProviderReauthorizationParams) {
	var req gatewayapi.StartInferenceProviderReauthorizationRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.startSubscriptionAuthorization(w, r, ptr.Deref(params.XAgentZWorkspaceID, ""), name, req.Id, req.Kind, req.ResourceVersion)
}

func (s *Service) checkSubscription(ctx context.Context, org string, kind agentzv1alpha1.InferenceProviderKind) *apiutil.APIError {
	if kind != agentzv1alpha1.InferenceProviderKindClaudeSubscription {
		return nil
	}
	allowed, err := s.claudeSubscriptionAllowed(ctx, org)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	if !allowed {
		return authorizationRefused(pb.AuthorizationFailure_AUTHORIZATION_FAILURE_SUBSCRIPTION_DISABLED)
	}
	return nil
}

func (s *Service) checkSubscriptionIntent(ctx context.Context, d custody.Descriptor) *apiutil.APIError {
	if d.Kind != custody.KindInferenceProvider {
		return nil
	}
	var cfg runtime.SubscriptionConfiguration
	if err := json.Unmarshal(d.Configuration, &cfg); err != nil {
		return apiutil.RequestFailed(err)
	}
	return s.checkSubscription(ctx, d.Organization, cfg.Kind)
}

func (s *Service) startSubscriptionAuthorization(w http.ResponseWriter, r *http.Request, workspaceID, name string, id uuid.UUID, requested gatewayapi.SubscriptionKind, revision string) {
	ctx := r.Context()
	operation := authorization.OperationCreateInferenceProvider
	if name != "" {
		operation = authorization.OperationUpdateInferenceProvider
	}
	a, apiErr := s.inferenceAccess(ctx, workspaceID, name, operation)
	if apiErr != nil {
		s.rejectResource(w, r, a, "oauth-ticket", apiErr)
		return
	}
	kind := agentzv1alpha1.InferenceProviderKind(requested)
	if apiErr := s.checkSubscription(ctx, a.organizationID, kind); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	cfg := runtime.SubscriptionConfiguration{Kind: kind, Name: name, Revision: revision}
	var resource custody.Resource
	if name != "" {
		provider, _, apiErr := s.providerAndUsage(ctx, a, name)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		if configuration.Revision(provider) != revision {
			apiutil.WriteError(w, r, configurationConflict())
			return
		}
		if provider.Spec.Kind != kind {
			writeProviderInputError(w, r, &inference.InputError{Field: "kind", Message: "provider kind is immutable"})
			return
		}
		resource.UID = provider.UID
	}
	intent, apiErr := subscriptionIntent(a, id, resource, cfg)
	var view gatewayapi.Authorization
	if apiErr == nil {
		view, apiErr = s.startAuthorization(ctx, a, id, name, intent, authorizationRequest{Revision: revision}, nil, nil)
	}
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

func subscriptionIntent(a resourceAccess, id uuid.UUID, resource custody.Resource, cfg runtime.SubscriptionConfiguration) ([]byte, *apiutil.APIError) {
	intent, apiErr := hostedIntent(a, id, custody.KindInferenceProvider, resource, uuid.Nil, cfg)
	if apiErr != nil || a.installationID == "" {
		return intent, apiErr
	}
	// The provider's own save binds the credential on a customer cluster, so
	// only the target is added here.
	d, err := custody.ParseDescriptor(intent)
	if err == nil {
		d.Installation, err = uuid.Parse(a.installationID)
	}
	if err == nil {
		intent, err = jsonv2.Marshal(d)
	}
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	return intent, nil
}

func (s *Service) refreshSubscriptionModels(w http.ResponseWriter, r *http.Request, access resourceAccess, provider *agentzv1alpha1.InferenceProvider) {
	if !provider.Spec.Kind.IsSubscription() {
		writeProviderInputError(w, r, &inference.InputError{
			Field:   "providerName",
			Message: "provider is not subscription-backed",
		})
		return
	}
	if apiErr := s.checkSubscription(r.Context(), access.organizationID, provider.Spec.Kind); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	target, err := s.authorizationRuntime(access)
	if err != nil {
		apiutil.WriteError(w, r, clusterCallError(err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), authorizationCallTimeout)
	defer cancel()
	found, err := target.models(ctx, &pb.SubscriptionModelsRequest{
		Scope:    access.configurationScope(),
		Name:     provider.Name,
		Revision: configuration.Revision(provider),
	})
	if status.Code(err) == codes.Aborted {
		apiutil.WriteError(w, r, configurationConflict())
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, clusterCallError(err))
		return
	}
	models, apiErr := subscriptionModels(found)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, models)
}

// DiscoverSecretAuthorization handles POST /api/secret/{agentName}/authorization/discovery.
func (s *Service) DiscoverSecretAuthorization(w http.ResponseWriter, r *http.Request, name gatewayapi.AgentNamePath) {
	a, apiErr := s.resolveAgentAccess(r.Context(), name, authorization.OperationWriteSharedSecret)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.respondDiscovery(w, r, a)
}

// StartSecretAuthorization handles POST /api/secret/{agentName}/authorization.
func (s *Service) StartSecretAuthorization(w http.ResponseWriter, r *http.Request, name gatewayapi.AgentNamePath) {
	var req gatewayapi.StartSecretAuthorizationRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	view, apiErr := s.startSecretAuthorization(r.Context(), name, req)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) startSecretAuthorization(ctx context.Context, name string, req gatewayapi.StartSecretAuthorizationRequest) (gatewayapi.Authorization, *apiutil.APIError) {
	var zero gatewayapi.Authorization
	redirect, apiErr := s.callbackURL(req.RedirectUrl)
	if apiErr != nil {
		return zero, apiErr
	}
	a, apiErr := s.resolveAgentAccess(ctx, name, authorization.OperationWriteSharedSecret)
	if apiErr != nil {
		return zero, apiErr
	}
	uid, apiErr := s.secretAgentUID(ctx, a.namespace, name)
	if apiErr != nil {
		return zero, apiErr
	}
	key := strings.TrimSpace(req.Key)
	hosts, apiErr := validAgentSecret(name, key, req.Hosts)
	if apiErr == nil && a.installationID == "" {
		apiErr = validSecretHosts(req.Hosts, a.destinations())
	}
	if apiErr != nil {
		return zero, apiErr
	}
	cfg := secretstore.Configuration{Agent: name, AgentUID: uid, Key: key, Hosts: hosts}
	row, err := s.db.queries.GatewayGetAuthorization(ctx, req.Id)
	switch {
	case err == nil:
		d, err := custody.ParseDescriptor(row.Intent)
		if err != nil {
			return zero, apiutil.RequestFailed(err)
		}
		known, err := secretstore.ParseConfiguration(d.Configuration)
		if err != nil || known.Agent != name || known.Key != key || known.OAuth == nil {
			return zero, errCredentialReused
		}
		cfg.OAuth = known.OAuth
	case errors.Is(err, pgx.ErrNoRows):
		endpoint := strings.TrimSpace(req.EndpointUrl)
		settings, _, apiErr := s.discoverAuthorization(ctx, a, endpoint, oauth.Settings{
			Issuer:                strings.TrimSpace(ptr.Deref(req.Auth.Issuer, "")),
			AuthorizationEndpoint: strings.TrimSpace(ptr.Deref(req.Auth.AuthorizationEndpoint, "")),
			TokenEndpoint:         strings.TrimSpace(ptr.Deref(req.Auth.TokenEndpoint, "")),
			RegistrationEndpoint:  strings.TrimSpace(ptr.Deref(req.Auth.RegistrationEndpoint, "")),
			Resource:              strings.TrimSpace(ptr.Deref(req.Auth.Resource, "")),
			Scopes:                ptr.Deref(req.Auth.Scopes, nil),
		})
		if apiErr != nil {
			return zero, apiErr
		}
		cfg.OAuth = &secretstore.OAuthConfiguration{
			Provider:    strings.TrimSpace(ptr.Deref(req.Provider, "")),
			EndpointURL: endpoint,
			Settings:    settings,
		}
	default:
		return zero, apiutil.RequestFailed(fmt.Errorf("read sign-in: %w", err))
	}

	request := authorizationRequest{
		RedirectURL:   redirect,
		UpdateSandbox: ptr.Deref(req.UpdateSandbox, false),
		ManualClient:  req.Client != nil,
	}
	if a.installationID == "" {
		if apiErr := s.secretKeyFree(ctx, a.namespace, name, key); apiErr != nil {
			return zero, apiErr
		}
		intent, apiErr := hostedIntent(a, req.Id, custody.KindAgentSecret, custody.Resource{}, uuid.Nil, cfg)
		if apiErr != nil {
			return zero, apiErr
		}
		return s.startAuthorization(ctx, a, req.Id, key, intent, request, req.Client, nil)
	}
	scope, apiErr := s.agentSecretScope(ctx, name)
	if apiErr != nil {
		return zero, apiErr
	}
	prepared, apiErr := s.prepareCredential(ctx, credentialIntent{
		credentialScope: scope,
		id:              req.Id,
		actorID:         a.userID,
		purpose:         gatewaydb.CredentialPurposeCreate,
		resourceName:    key,
		agentName:       name,
		configuration:   cfg,
	})
	if apiErr != nil {
		return zero, apiErr
	}
	if request.UpdateSandbox {
		if prepared.Warning, apiErr = s.allowSecretHosts(ctx, scope, req.Id, hosts); apiErr != nil {
			_, _ = s.cancelCredential(ctx, scope, req.Id)
			return zero, apiErr
		}
	}
	return s.startAuthorization(ctx, a, req.Id, key, prepared.Descriptor, request, req.Client, &prepared)
}

// secretAgentUID returns the UID of an agent that can hold secrets.
func (s *Service) secretAgentUID(ctx context.Context, namespace, name string) (types.UID, *apiutil.APIError) {
	agent, err := s.db.queries.GatewayGetAgentForDeletion(ctx, gatewaydb.GatewayGetAgentForDeletionParams{
		TenantNamespace: namespace,
		AgentName:       name,
	})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && agent.DeletingAt.Valid {
		return "", apiutil.NotFound("agent not found", errAgentNotFound)
	}
	if err != nil {
		return "", apiutil.RequestFailed(fmt.Errorf("read agent: %w", err))
	}
	if agent.KubernetesUid == "" {
		return "", apiutil.Conflict("This agent is still being created. Try again shortly", errors.New("agent has no UID"))
	}
	return types.UID(agent.KubernetesUid), nil
}

// saveSignedInSecret creates the Hosted secret that a sign-in is for.
func (s *Service) saveSignedInSecret(ctx context.Context, a resourceAccess, row gatewaydb.ProviderAuthorization, d custody.Descriptor, request authorizationRequest) (*gatewayapi.SecretWarning, *apiutil.APIError) {
	cfg, err := secretstore.ParseConfiguration(d.Configuration)
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	claims, apiErr := authorizationSession(ctx)
	if apiErr != nil {
		return nil, apiErr
	}
	tenant, err := tenantObject(ctx)
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	ns, release, apiErr := s.secretAgent(ctx, cfg.Agent, true)
	if apiErr != nil {
		return nil, apiErr
	}
	defer release()
	uid, apiErr := s.secretAgentUID(ctx, a.namespace, cfg.Agent)
	if apiErr != nil {
		return nil, apiErr
	}
	secret := hostedSecret(ns, secretstore.ObjectName(cfg.AgentUID, cfg.Key), tenant, agentzv1alpha1.SecretSpec{
		ResourceAudit: agentzv1alpha1.ResourceAudit{
			CreatedByUserID:      row.ActorID,
			LastModifiedByUserID: row.ActorID,
		},
		AgentRef: agentzv1alpha1.SecretAgentRef{Name: cfg.Agent},
		Key:      cfg.Key,
		Hosts:    cfg.Hosts,
		Type:     agentzv1alpha1.SecretTypeOAuth,
		OAuth:    cfg.OAuth.Spec(),
		Revision: row.ID.String(),
	})
	if uid != cfg.AgentUID {
		return nil, authorizationRefused(pb.AuthorizationFailure_AUTHORIZATION_FAILURE_RESOURCE_CHANGED)
	}
	secretwebhook.ApplyDefaults(&secret.Spec, a.destinations())
	if err := secretwebhook.Validate(secret, a.destinations()); err != nil {
		return nil, mapKubeHTTPError("create secret", err)
	}
	ref := authorizationRef(a, row)
	change, _, apiErr := s.reserveConfiguration(ctx, a, secretConfiguration, cfg.Agent+"/"+cfg.Key, "create", row.ID, "", ref)
	if apiErr != nil {
		return nil, apiErr
	}
	if change.Outcome == "saved" {
		return nil, nil
	}
	var warning *gatewayapi.SecretWarning
	if request.UpdateSandbox {
		warning, apiErr = s.updateSecretSandboxHosts(ctx, ns, cfg.Agent, claims, secret.Spec.Hosts)
		if apiErr != nil {
			return nil, apiErr
		}
	}
	return warning, s.storeSignedInSecret(ctx, a, change, secret, ref)
}

// signedInSecret returns the secret that a sign-in created, or nil.
func (s *Service) signedInSecret(ctx context.Context, namespace, agent string, id uuid.UUID) (*agentzv1alpha1.Secret, error) {
	items, err := listAgentSecrets(ctx, s.kube.authorityReader(), namespace, agent)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(items, func(item agentzv1alpha1.Secret) bool {
		return item.Spec.Revision == id.String() && item.DeletionTimestamp.IsZero()
	})
	if i < 0 {
		return nil, nil
	}
	return &items[i], nil
}

// storeSignedInSecret creates the secret before it stores the tokens, so they
// always have an owner that removes them. The change remembers the secret's UID,
// so a repeated save never replaces one that was deleted, and its revision once
// the tokens are stored.
func (s *Service) storeSignedInSecret(ctx context.Context, a resourceAccess, change gatewaydb.ConfigurationChange, secret *agentzv1alpha1.Secret, signIn *pb.AuthorizationRef) *apiutil.APIError {
	current, err := s.signedInSecret(ctx, secret.Namespace, secret.Spec.AgentRef.Name, change.OperationID)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	if change.Uid == "" {
		if current == nil {
			if err := s.kube.client.Create(ctx, secret); err != nil {
				apiErr := mapKubeHTTPError("create secret", err)
				if apiErr.Status < http.StatusInternalServerError {
					return cmp.Or(s.completeConfiguration(ctx, change, "rejected", ""), apiErr)
				}
				return apiErr
			}
			current = secret
		}
		change, err = s.db.queries.BindConfiguration(ctx, gatewaydb.BindConfigurationParams{
			OperationID: change.OperationID,
			Uid:         string(current.UID),
			Generation:  current.Generation,
		})
		if err != nil {
			return apiutil.RequestFailed(err)
		}
	}
	if current == nil || string(current.UID) != change.Uid {
		err = status.Error(codes.Aborted, "the secret was deleted")
	} else if change.Revision == "" {
		err = s.hostedAuthorizations(a).Take(ctx, signIn)
	}
	if err != nil {
		apiErr := configurationError(err)
		if apiErr.Status < http.StatusInternalServerError {
			return cmp.Or(s.closeSignedInSecret(ctx, secret.Namespace, secret.Spec.AgentRef.Name, change), apiErr)
		}
		return apiErr
	}
	if change.Revision == "" {
		change, err = s.db.queries.RecordConfigurationRevision(ctx, gatewaydb.RecordConfigurationRevisionParams{
			OperationID: change.OperationID,
			Revision:    current.Spec.Revision,
		})
		if err != nil {
			return apiutil.RequestFailed(err)
		}
	}
	return s.finishSignedInSecret(ctx, change, current)
}

// finishSignedInSecret has the Agent use a secret whose tokens are stored. The
// change stays pending until it does.
func (s *Service) finishSignedInSecret(ctx context.Context, change gatewaydb.ConfigurationChange, secret *agentzv1alpha1.Secret) *apiutil.APIError {
	err := secretstore.SyncAgentEnv(ctx, s.kube.authorityReader(), s.kube.client, secretstore.AgentEnvChange{
		Agent: types.NamespacedName{
			Namespace: secret.Namespace,
			Name:      secret.Spec.AgentRef.Name,
		},
		Actor: change.ActorID,
		Add:   []string{secret.Spec.Key},
	})
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	return s.completeConfiguration(ctx, change, "saved", change.Revision)
}

// closeSignedInSecret deletes an unfinished secret. Its finalizer removes what
// was stored for it.
func (s *Service) closeSignedInSecret(ctx context.Context, namespace, agent string, change gatewaydb.ConfigurationChange) *apiutil.APIError {
	secret, err := s.signedInSecret(ctx, namespace, agent, change.OperationID)
	if err == nil && secret != nil {
		err = ctrlclient.IgnoreNotFound(s.kube.client.Delete(ctx, secret, ctrlclient.Preconditions{UID: &secret.UID}))
	}
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	return s.completeConfiguration(ctx, change, "rejected", "")
}

func (s *Service) repairSignedInSecret(ctx context.Context, a resourceAccess, change gatewaydb.ConfigurationChange) *apiutil.APIError {
	agent, _, _ := strings.Cut(change.Name, "/")
	q, release, err := lockGatewayResource(ctx, s.db.locks, agentSecretLock(a.namespace, agent), false)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	defer release()
	// A save holding the lock may have finished.
	change, err = q.ConfigurationAttempt(ctx, change.OperationID)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	if change.Outcome != "pending" {
		return nil
	}
	secret, err := s.signedInSecret(ctx, a.namespace, agent, change.OperationID)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	if change.Revision != "" && secret != nil && string(secret.UID) == change.Uid {
		return s.finishSignedInSecret(ctx, change, secret)
	}
	return s.closeSignedInSecret(ctx, a.namespace, agent, change)
}
