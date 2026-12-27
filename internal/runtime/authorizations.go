package runtime

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	baoapi "github.com/openbao/openbao/api/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/lru"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/oauth"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	secretstore "github.com/accuknox/agentz/internal/secret"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// signInTimeout covers discovery, client registration or an exchange with the
// storage writes around it.
const signInTimeout = 45 * time.Second

// SubscriptionConfiguration is the public part of a subscription sign-in. Name
// and Revision are empty for a provider that does not exist yet.
type SubscriptionConfiguration struct {
	Kind     api.InferenceProviderKind `json:"kind"`
	Name     string                    `json:"name,omitempty"`
	Revision string                    `json:"revision,omitempty"`
}

// AuthorizationClient is an OAuth client that a person registered by hand.
type AuthorizationClient struct {
	ID     string `json:"client_id"`
	Secret string `json:"client_secret"`
}

// AuthorizationStore holds what sign-ins need besides the cluster.
type AuthorizationStore struct {
	OpenBao *baoapi.KVv2
	HTTP    *http.Client
	Catalog *inference.Catalog
}

// Authorizations signs people in to providers.
type Authorizations struct {
	pb.UnimplementedAuthorizationsServer
	scopedTarget
	AuthorizationStore
	// credentials keeps receipts. It is nil on Hosted.
	credentials *credentialServer
}

// HostedAuthorizations runs the same sign-ins in a scope the gateway verified.
func HostedAuthorizations(target configuration.Target, namespace string, owner metav1.OwnerReference, store AuthorizationStore) *Authorizations {
	return &Authorizations{
		scopedTarget:       hostedTarget(target, namespace, owner),
		AuthorizationStore: store,
	}
}

func newAuthorizations(cfg Config, target scopedTarget, credentials *credentialServer) *Authorizations {
	outbound := cfg.OAuth
	if outbound == nil {
		outbound = oauth.NewHTTPClient(cfg.Destinations)
	}
	return &Authorizations{
		scopedTarget: target,
		AuthorizationStore: AuthorizationStore{
			OpenBao: cfg.OpenBao,
			HTTP:    outbound,
			Catalog: inference.NewCatalog(outbound),
		},
		credentials: credentials,
	}
}

// signIn is an authorized sign-in in its scope.
type signIn struct {
	custody.Descriptor
	intent    string
	namespace string
	provider  oauth.Provider
	// prefix is where the resource keeps its credential revisions. It is empty
	// for a subscription, whose provider chooses its own when it is saved.
	prefix   string
	endpoint string
	known    oauth.Settings
}

func (s signIn) path() string { return flowPath(s.namespace, s.Operation.String()) }

func (s signIn) revisionPath() string { return custody.RevisionPath(s.prefix, s.Operation) }

func flowPath(namespace, id string) string { return namespace + "/oauth-flows/" + id }

var errForeignIntent = status.Error(codes.PermissionDenied, "The sign-in belongs to another scope")

func (a *Authorizations) resolve(ctx context.Context, ref *pb.AuthorizationRef) (signIn, error) {
	d, err := custody.ParseDescriptor(ref.GetIntent())
	if err != nil {
		return signIn{}, status.Error(codes.InvalidArgument, "the sign-in is invalid")
	}
	meta, err := a.scope(ctx, ref.GetScope())
	if err != nil {
		return signIn{}, err
	}
	if !issuedFor(d, ref.Scope) {
		return signIn{}, errForeignIntent
	}
	s := signIn{Descriptor: d, intent: string(ref.Intent), namespace: meta.Namespace}
	switch d.Kind {
	case custody.KindMCPConnection:
		cfg, err := mcp.ParseConfiguration(d.Configuration)
		if err != nil || cfg.OAuth == nil {
			return s, status.Error(codes.InvalidArgument, "the MCP sign-in is invalid")
		}
		s.prefix, s.endpoint, s.known = mcp.SecretPath(s.namespace, cfg.Name), cfg.URL, *cfg.OAuth
	case custody.KindAgentSecret:
		cfg, err := secretstore.ParseConfiguration(d.Configuration)
		if err != nil || cfg.OAuth == nil || strings.Contains(cfg.Agent+cfg.Key, "/") {
			return s, status.Error(codes.InvalidArgument, "the secret sign-in is invalid")
		}
		s.prefix, s.endpoint, s.known = secretstore.SecretPrefix(s.namespace, cfg.Agent, cfg.Key), cfg.OAuth.EndpointURL, cfg.OAuth.Settings
	case custody.KindInferenceProvider:
		cfg, err := subscriptionConfiguration(d)
		if err != nil {
			return s, err
		}
		if s.provider, err = inference.SignInProvider(cfg.Kind, a.HTTP); err != nil {
			return s, status.Error(codes.InvalidArgument, "the subscription kind is not supported")
		}
		return s, nil
	default:
		return s, status.Error(codes.Unimplemented, "this resource has no provider sign-in")
	}
	s.provider = oauth.CodeProvider{HTTP: a.HTTP}
	return s, nil
}

func issuedFor(d custody.Descriptor, scope *pb.ConfigurationScope) bool {
	var installation string
	if d.Installation != [16]byte{} {
		installation = d.Installation.String()
	}
	return d.Actor == scope.GetActorId() && installation == scope.GetInstallationId() &&
		d.Organization == scope.GetWorkspace().GetOrganizationId() && d.Workspace == scope.GetWorkspace().GetWorkspaceId()
}

func subscriptionConfiguration(d custody.Descriptor) (SubscriptionConfiguration, error) {
	var cfg SubscriptionConfiguration
	if err := jsonv2.Unmarshal(d.Configuration, &cfg, jsonv2.RejectUnknownMembers(true)); err != nil {
		return cfg, status.Error(codes.InvalidArgument, "the subscription sign-in is invalid")
	}
	return cfg, nil
}

// current verifies that the resource is still the one the person selected.
func (a *Authorizations) current(ctx context.Context, s signIn) error {
	switch s.Kind {
	case custody.KindMCPConnection:
		if a.credentials != nil {
			conn, err := (&mcpCredentials{Target: a.Target}).bound(ctx, s.Descriptor)
			if err == nil && mcp.Revision(conn) != expectedRevision(s.Descriptor) {
				err = errConflict
			}
			return err
		}
		if s.Purpose == custody.PurposeCreate {
			return nil
		}
		cfg, err := mcp.ParseConfiguration(s.Configuration)
		if err != nil {
			return err
		}
		var conn api.MCPConnection
		err = a.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: cfg.Name}, &conn)
		return a.unchanged(&conn, s, err, mcp.Revision(&conn) == expectedRevision(s.Descriptor))
	case custody.KindAgentSecret:
		secrets := &agentSecrets{reader: a.Reader, destinations: a.destinations}
		if a.credentials != nil {
			secret, err := secrets.bound(ctx, s.Descriptor)
			if err == nil && secret.Spec.Revision != expectedRevision(s.Descriptor) {
				err = errConflict
			}
			return err
		}
		cfg, err := secretstore.ParseConfiguration(s.Configuration)
		if err != nil {
			return err
		}
		_, err = secrets.agent(ctx, s.namespace, cfg.Agent, cfg.AgentUID)
		return err
	}
	cfg, err := subscriptionConfiguration(s.Descriptor)
	if err != nil || cfg.Name == "" {
		return err
	}
	var provider api.InferenceProvider
	err = a.Get(ctx, client.ObjectKey{Namespace: s.namespace, Name: cfg.Name}, &provider)
	return a.unchanged(&provider, s, err, configuration.Revision(&provider) == cfg.Revision)
}

func (a *Authorizations) unchanged(obj client.Object, s signIn, err error, sameRevision bool) error {
	switch {
	case apierrors.IsNotFound(err) || err == nil && (obj.GetUID() != s.Resource.UID || !obj.GetDeletionTimestamp().IsZero()):
		return errResourceGone
	case err == nil && !sameRevision:
		return errConflict
	}
	return err
}

// Discover implements the Authorizations service.
func (a *Authorizations) Discover(ctx context.Context, req *pb.DiscoverAuthorizationRequest) (*pb.DiscoveredAuthorization, error) {
	if _, err := a.scope(ctx, req.GetScope()); err != nil {
		return nil, err
	}
	var known oauth.Settings
	if len(req.KnownJson) > 0 && json.Unmarshal(req.KnownJson, &known) != nil {
		return nil, status.Error(codes.InvalidArgument, "the OAuth settings are invalid")
	}
	ctx, cancel := context.WithTimeout(ctx, signInTimeout)
	defer cancel()
	server, err := oauth.Discover(ctx, a.HTTP, req.EndpointUrl, known)
	if err != nil {
		return &pb.DiscoveredAuthorization{Failure: discoveryFailure(ctx, err)}, nil
	}
	settings, err := json.Marshal(server.Settings)
	if err != nil {
		return nil, err
	}
	return &pb.DiscoveredAuthorization{
		SettingsJson:    settings,
		SupportedScopes: server.SupportedScopes,
	}, nil
}

func discoveryFailure(ctx context.Context, err error) pb.AuthorizationFailure {
	if errors.Is(err, oauth.ErrNotDiscovered) {
		return pb.AuthorizationFailure_AUTHORIZATION_FAILURE_NOT_DISCOVERED
	}
	slog.WarnContext(ctx, "discover authorization server", slog.Any("err", err))
	return pb.AuthorizationFailure_AUTHORIZATION_FAILURE_UNREACHABLE
}

// Begin implements the Authorizations service.
func (a *Authorizations) Begin(ctx context.Context, req *pb.BeginAuthorizationRequest) (*pb.AuthorizationChallenge, error) {
	s, err := a.resolve(ctx, req.GetAuthorization())
	if err != nil {
		return nil, err
	}
	refuse := func(failure pb.AuthorizationFailure) (*pb.AuthorizationChallenge, error) {
		return &pb.AuthorizationChallenge{Failure: failure}, nil
	}
	if err := a.current(ctx, s); err != nil {
		if failure, ok := authorizationFailure(err); ok {
			return refuse(failure)
		}
		return nil, unknownOutcome(ctx, "check sign-in resource", err)
	}
	flow := oauth.Flow{Binding: s.intent, RedirectURL: req.RedirectUrl}
	known, err := a.client(ctx, req)
	if err != nil {
		if failure, ok := authorizationFailure(err); ok {
			return refuse(failure)
		}
		return nil, unknownOutcome(ctx, "read OAuth client", err)
	}
	flow.Client.ClientID, flow.Client.ClientSecret = known.ID, known.Secret

	ctx, cancel := context.WithTimeout(ctx, signInTimeout)
	defer cancel()
	if s.endpoint != "" {
		if flow.Server, err = oauth.Discover(ctx, a.HTTP, s.endpoint, s.known); err != nil {
			return refuse(discoveryFailure(ctx, err))
		}
	}
	challenge, err := oauth.Flows{KV: a.OpenBao}.Begin(ctx, s.path(), flow, s.provider)
	if err != nil {
		if failure, ok := authorizationFailure(err); ok {
			return refuse(failure)
		}
		return nil, unknownOutcome(ctx, "start sign-in", err)
	}
	return &pb.AuthorizationChallenge{
		Url:             challenge.URL,
		State:           challenge.State,
		UserCode:        challenge.UserCode,
		IntervalSeconds: int32(challenge.Interval / time.Second),
	}, nil
}

func (a *Authorizations) client(ctx context.Context, req *pb.BeginAuthorizationRequest) (AuthorizationClient, error) {
	known := AuthorizationClient{ID: req.ClientId, Secret: req.ClientSecret}
	if a.credentials == nil {
		return known, nil
	}
	if known != (AuthorizationClient{}) {
		return known, status.Error(codes.PermissionDenied, "Credentials for this cluster must be encrypted")
	}
	if req.Client == "" {
		return known, nil
	}
	opened, err := a.credentials.store.Unseal(ctx, custody.Submission{Descriptor: req.Authorization.Intent, Envelope: req.Client})
	if err != nil {
		return known, err
	}
	err = jsonv2.Unmarshal(opened, &known, jsonv2.RejectUnknownMembers(true))
	if err != nil || known.ID == "" || known.Secret == "" {
		return known, errInvalidCredential
	}
	return known, nil
}

// Complete implements the Authorizations service.
func (a *Authorizations) Complete(ctx context.Context, req *pb.CompleteAuthorizationRequest) (*pb.AuthorizationResult, error) {
	callback := oauth.Callback{State: req.State, Code: req.Code, Issuer: req.Issuer}
	if req.Denied {
		callback.Error = "denied"
	}
	return a.finish(ctx, req.GetAuthorization(), func(ctx context.Context, s signIn, keep func(context.Context, any) error) error {
		return oauth.Flows{KV: a.OpenBao}.Complete(ctx, s.path(), s.intent, callback, s.provider, keep)
	})
}

// polled remembers when a device sign-in was last checked, because providers
// limit how often they can be asked.
var polled = lru.New(1024)

// Poll implements the Authorizations service.
func (a *Authorizations) Poll(ctx context.Context, ref *pb.AuthorizationRef) (*pb.AuthorizationResult, error) {
	return a.finish(ctx, ref, func(ctx context.Context, s signIn, keep func(context.Context, any) error) error {
		device, ok := s.provider.(oauth.DeviceProvider)
		if !ok {
			return status.Error(codes.InvalidArgument, "this provider has no device sign-in")
		}
		if last, ok := polled.Get(s.path()); ok && time.Since(last.(time.Time)) < 2*time.Second {
			return oauth.ErrFlowPending
		}
		polled.Add(s.path(), time.Now())
		return oauth.Flows{KV: a.OpenBao}.Poll(ctx, s.path(), s.intent, device, keep)
	})
}

func (a *Authorizations) finish(ctx context.Context, ref *pb.AuthorizationRef, advance func(context.Context, signIn, func(context.Context, any) error) error) (*pb.AuthorizationResult, error) {
	s, err := a.resolve(ctx, ref)
	if err != nil {
		return nil, err
	}
	if err = a.current(ctx, s); err == nil {
		var keep func(context.Context, any) error
		if s.prefix != "" && a.credentials != nil {
			keep = func(ctx context.Context, grant any) error { return a.store(ctx, s, grant.(oauth.Record)) }
		}
		err = advance(ctx, s, keep)
	}
	if errors.Is(err, oauth.ErrFlowPending) {
		return &pb.AuthorizationResult{State: pb.AuthorizationState_AUTHORIZATION_STATE_WAITING}, nil
	}
	if err != nil {
		slog.WarnContext(ctx, "finish provider sign-in", slog.String("authorization_id", s.Operation.String()), slog.Any("err", err))
	}
	if failure, ok := authorizationFailure(err); ok {
		return failedAuthorization(failure), nil
	}
	if err != nil {
		return nil, unknownOutcome(ctx, "finish provider sign-in", err)
	}
	return a.result(ctx, s)
}

// Status implements the Authorizations service.
func (a *Authorizations) Status(ctx context.Context, ref *pb.AuthorizationRef) (*pb.AuthorizationResult, error) {
	s, err := a.resolve(ctx, ref)
	if err != nil {
		return nil, err
	}
	return a.result(ctx, s)
}

// Cancel implements the Authorizations service. A credential that was already
// stored is withdrawn through its resource instead.
func (a *Authorizations) Cancel(ctx context.Context, ref *pb.AuthorizationRef) (*pb.AuthorizationResult, error) {
	s, err := a.resolve(ctx, ref)
	if err != nil {
		return nil, err
	}
	if err := (oauth.Flows{KV: a.OpenBao}).Cancel(ctx, s.path(), s.intent, s.provider); err != nil {
		return nil, unknownOutcome(ctx, "cancel sign-in", err)
	}
	return a.result(ctx, s)
}

func failedAuthorization(failure pb.AuthorizationFailure) *pb.AuthorizationResult {
	return &pb.AuthorizationResult{
		State:   pb.AuthorizationState_AUTHORIZATION_STATE_FAILED,
		Failure: failure,
	}
}

// result reads authoritative evidence, so it also answers after a lost reply.
func (a *Authorizations) result(ctx context.Context, s signIn) (*pb.AuthorizationResult, error) {
	if s.prefix != "" && a.credentials != nil {
		receipt, found, err := a.stored(ctx, s)
		if err != nil {
			return nil, unknownOutcome(ctx, "read signed-in credential", err)
		}
		if found {
			return &pb.AuthorizationResult{
				State:   pb.AuthorizationState_AUTHORIZATION_STATE_STORED,
				Receipt: receipt,
			}, nil
		}
	}
	flows := oauth.Flows{KV: a.OpenBao}
	phase, err := flows.Status(ctx, s.path(), s.intent)
	if failure, ok := authorizationFailure(err); ok {
		return failedAuthorization(failure), nil
	}
	if err != nil {
		return nil, unknownOutcome(ctx, "read sign-in", err)
	}
	switch phase {
	case oauth.PhaseWaiting:
		return &pb.AuthorizationResult{State: pb.AuthorizationState_AUTHORIZATION_STATE_WAITING}, nil
	case oauth.PhaseExchanging:
		return &pb.AuthorizationResult{
			State: pb.AuthorizationState_AUTHORIZATION_STATE_EXCHANGING,
		}, nil
	case oauth.PhaseGranted:
		if s.prefix != "" {
			return &pb.AuthorizationResult{State: pb.AuthorizationState_AUTHORIZATION_STATE_HELD}, nil
		}
		grant, err := flows.Held(ctx, s.path(), s.intent)
		if failure, ok := authorizationFailure(err); ok {
			return failedAuthorization(failure), nil
		}
		if err != nil {
			return nil, unknownOutcome(ctx, "read sign-in grant", err)
		}
		var record inference.SubscriptionRecord
		if err := json.Unmarshal(grant, &record); err != nil {
			return nil, unknownOutcome(ctx, "read sign-in grant", errors.New("decode subscription grant"))
		}
		return &pb.AuthorizationResult{
			State:  pb.AuthorizationState_AUTHORIZATION_STATE_HELD,
			Models: a.models(ctx, record),
		}, nil
	case oauth.PhaseDone:
		if s.prefix != "" && a.credentials == nil {
			return &pb.AuthorizationResult{State: pb.AuthorizationState_AUTHORIZATION_STATE_STORED}, nil
		}
		return failedAuthorization(pb.AuthorizationFailure_AUTHORIZATION_FAILURE_USED), nil
	}
	return failedAuthorization(pb.AuthorizationFailure_AUTHORIZATION_FAILURE_DENIED), nil
}

// store writes the credential under the sign-in's own revision. Whoever writes
// that revision first decides it, so a canceled sign-in cannot come back.
func (a *Authorizations) store(ctx context.Context, s signIn, record oauth.Record) error {
	data, err := s.data(record)
	if err != nil {
		return err
	}
	receipt, err := a.credentials.store.Grant(ctx, s.prefix, []byte(s.intent), data)
	if errors.Is(err, custody.ErrMismatch) || err == nil && (receipt.Outcome != custody.OutcomeAccepted || !receipt.RetiredAt.IsZero()) {
		return oauth.ErrWithdrawn
	}
	if err != nil {
		slog.ErrorContext(ctx, "store signed-in credential", storageFailure(err))
		return errors.New("the credential could not be stored")
	}
	return nil
}

func (s signIn) data(record oauth.Record) (map[string]any, error) {
	if s.Kind == custody.KindMCPConnection {
		return mcp.OAuthRecordData(mcp.OAuthSecretRecord{Record: record})
	}
	return secretRecord(s, record)
}

// Take stores the credential that a Hosted sign-in holds under the sign-in's
// own revision. Call it only once something owns that revision and removes it.
// Until then the credential stays in the sign-in, which expires. Take is safe
// to repeat.
func (a *Authorizations) Take(ctx context.Context, ref *pb.AuthorizationRef) error {
	s, err := a.resolve(ctx, ref)
	if err != nil {
		return err
	}
	err = oauth.Flows{KV: a.OpenBao}.Take(ctx, s.path(), s.intent, s.Operation.String(), func(grant json.RawMessage) error {
		var record oauth.Record
		if err := json.Unmarshal(grant, &record); err != nil {
			return errors.New("decode sign-in grant")
		}
		data, err := s.data(record)
		if err != nil {
			return err
		}
		// Hosted's gateway may write credentials but not read them back. Only
		// this sign-in writes the revision, so one that is taken is its own.
		_, err = a.OpenBao.Put(ctx, s.revisionPath(), data, baoapi.WithCheckAndSet(0))
		if revisionTaken(err) {
			return nil
		}
		return err
	})
	if _, ok := authorizationFailure(err); ok || errors.Is(err, oauth.ErrFlowPending) {
		return status.Error(codes.Aborted, "The sign-in can no longer be saved")
	}
	if err != nil {
		return unknownOutcome(ctx, "store signed-in credential", err)
	}
	return nil
}

func revisionTaken(err error) bool {
	response, ok := errors.AsType[*baoapi.ResponseError](err)
	return ok && response.StatusCode == http.StatusBadRequest && strings.Contains(strings.Join(response.Errors, " "), "check-and-set")
}

func secretRecord(s signIn, record oauth.Record) (map[string]any, error) {
	cfg, err := secretstore.ParseConfiguration(s.Configuration)
	if err != nil {
		return nil, err
	}
	return secretstore.RecordData(secretstore.OAuthRecord{
		Type:       api.SecretTypeOAuth,
		SecretName: secretstore.ObjectName(cfg.AgentUID, cfg.Key),
		Hosts:      cfg.Hosts,
		Config: secretstore.OAuthConfig{
			Provider:              cfg.OAuth.Provider,
			Issuer:                cfg.OAuth.Issuer,
			AuthorizationEndpoint: cfg.OAuth.AuthorizationEndpoint,
			TokenEndpoint:         cfg.OAuth.TokenEndpoint,
			RegistrationEndpoint:  cfg.OAuth.RegistrationEndpoint,
			Resource:              cfg.OAuth.Resource,
			Scopes:                cfg.OAuth.Scopes,
		},
		Record: record,
	})
}

func (a *Authorizations) stored(ctx context.Context, s signIn) ([]byte, bool, error) {
	receipt, found, err := a.credentials.store.Decision(ctx, s.prefix, []byte(s.intent))
	if err != nil || !found || receipt.Outcome != custody.OutcomeAccepted || !receipt.RetiredAt.IsZero() {
		return nil, false, err
	}
	raw, err := jsonv2.Marshal(receipt)
	return raw, err == nil, err
}

// claimSubscription gives a finished sign-in to the provider that w saves. It
// is safe to repeat for the same change.
func (a *Authorizations) claimSubscription(ctx context.Context, provider *api.InferenceProvider, w *pb.InferenceWrite) error {
	flows := oauth.Flows{KV: a.OpenBao}
	path := flowPath(provider.Namespace, w.AuthorizationId)
	refused := status.Error(codes.InvalidArgument, "oauth_ticket: This sign-in cannot be used here. Sign in again.")
	if strings.Contains(w.AuthorizationId, "/") {
		return refused
	}
	intent, err := flows.Binding(ctx, path)
	if errors.Is(err, oauth.ErrFlowGone) {
		return refused
	}
	if err != nil {
		return unknownOutcome(ctx, "read sign-in", err)
	}
	d, err := custody.ParseDescriptor([]byte(intent))
	if err != nil || d.Kind != custody.KindInferenceProvider || !issuedFor(d, w.Change.Scope) {
		return refused
	}
	cfg, err := subscriptionConfiguration(d)
	if err != nil {
		return refused
	}
	meant := cfg.Name == "" && configuration.Staged(provider) ||
		cfg.Name == provider.Name && d.Resource.UID == provider.UID && cfg.Revision == configuration.Revision(provider)
	if !meant || cfg.Kind != provider.Spec.Kind {
		return refused
	}
	revision := w.Change.OperationId
	err = flows.Take(ctx, path, intent, revision, func(grant json.RawMessage) error {
		var data map[string]any
		if err := json.Unmarshal(grant, &data); err != nil {
			return errors.New("decode subscription grant")
		}
		target := inference.CredentialPath(provider.Namespace, provider.Name, provider.Spec.Kind, revision)
		_, writeErr := a.OpenBao.Put(ctx, target, data, baoapi.WithCheckAndSet(0))
		if writeErr != nil {
			// A lost reply or repeated change can find its own earlier write.
			if _, err := a.OpenBao.Get(ctx, target); err != nil {
				return writeErr
			}
		}
		return nil
	})
	if _, ok := authorizationFailure(err); ok || errors.Is(err, oauth.ErrFlowPending) {
		return refused
	}
	if err != nil {
		return unknownOutcome(ctx, "store subscription", err)
	}
	provider.Spec.CredentialRevision = revision
	return nil
}

// discardSubscription removes tokens that a rejected change had claimed.
func (a *Authorizations) discardSubscription(ctx context.Context, provider *api.InferenceProvider, revision string) {
	if a == nil || revision == "" || !provider.Spec.Kind.IsSubscription() || provider.Spec.CredentialRevision == revision {
		return
	}
	path := inference.CredentialPath(provider.Namespace, provider.Name, provider.Spec.Kind, revision)
	discard := custody.Remover(a.OpenBao, false)
	if a.credentials != nil {
		discard = func(ctx context.Context, path string) error { return custody.Discard(ctx, a.OpenBao, path) }
	}
	if err := discard(context.WithoutCancel(ctx), path); err != nil {
		slog.ErrorContext(ctx, "discard rejected subscription", storageFailure(err))
	}
}

// Models implements the Authorizations service.
func (a *Authorizations) Models(ctx context.Context, req *pb.SubscriptionModelsRequest) (*pb.SubscriptionModels, error) {
	meta, err := a.scope(ctx, req.GetScope())
	if err != nil {
		return nil, err
	}
	var provider api.InferenceProvider
	if err := a.Get(ctx, client.ObjectKey{Namespace: meta.Namespace, Name: req.Name}, &provider); err != nil {
		return nil, inferenceError(err)
	}
	if configuration.Revision(&provider) != req.Revision || !configuration.Live(&provider) {
		return nil, status.Error(codes.Aborted, "The provider changed")
	}
	if !provider.Spec.Kind.IsSubscription() {
		return nil, status.Error(codes.InvalidArgument, "This provider is not subscription-backed")
	}
	record, _, err := inference.ResolveSubscription(ctx, a.Reader, a.HTTP, a.OpenBao, &provider)
	if errors.Is(err, inference.ErrClaudeSubscriptionDisabled) {
		return &pb.SubscriptionModels{
			Failure: pb.AuthorizationFailure_AUTHORIZATION_FAILURE_SUBSCRIPTION_DISABLED,
		}, nil
	}
	if oauth.NeedsSignIn(err) {
		return &pb.SubscriptionModels{
			Failure: pb.AuthorizationFailure_AUTHORIZATION_FAILURE_SIGN_IN_REQUIRED,
		}, nil
	}
	if err != nil {
		return nil, unknownOutcome(ctx, "read subscription", err)
	}
	return a.models(ctx, record), nil
}

func (a *Authorizations) models(ctx context.Context, record inference.SubscriptionRecord) *pb.SubscriptionModels {
	models, provenance, err := a.Catalog.SubscriptionModels(ctx, record)
	if err != nil {
		slog.WarnContext(ctx, "list subscription models", slog.String("kind", string(record.Kind)), slog.Any("err", err))
	}
	if len(models) == 0 {
		return &pb.SubscriptionModels{
			Failure: pb.AuthorizationFailure_AUTHORIZATION_FAILURE_UNREACHABLE,
		}
	}
	raw, err := json.Marshal(models)
	if err != nil {
		return &pb.SubscriptionModels{
			Failure: pb.AuthorizationFailure_AUTHORIZATION_FAILURE_UNREACHABLE,
		}
	}
	return &pb.SubscriptionModels{ModelsJson: raw, Provenance: string(provenance)}
}

// authorizationFailure returns the final answer that err stands for, if any.
func authorizationFailure(err error) (pb.AuthorizationFailure, bool) {
	switch {
	case err == nil:
		return 0, false
	case errors.Is(err, oauth.ErrOutcomeUnknown):
		return pb.AuthorizationFailure_AUTHORIZATION_FAILURE_UNKNOWN, true
	case errors.Is(err, oauth.ErrFlowDenied):
		return pb.AuthorizationFailure_AUTHORIZATION_FAILURE_DENIED, true
	case errors.Is(err, oauth.ErrFlowGone):
		return pb.AuthorizationFailure_AUTHORIZATION_FAILURE_EXPIRED, true
	case errors.Is(err, oauth.ErrFlowUsed):
		return pb.AuthorizationFailure_AUTHORIZATION_FAILURE_USED, true
	case errors.Is(err, oauth.ErrFlowForeign):
		return pb.AuthorizationFailure_AUTHORIZATION_FAILURE_FOREIGN, true
	case errors.Is(err, oauth.ErrClientRequired):
		return pb.AuthorizationFailure_AUTHORIZATION_FAILURE_CLIENT_REQUIRED, true
	case errors.Is(err, oauth.ErrWithdrawn), errors.Is(err, errResourceGone), errors.Is(err, errConflict):
		return pb.AuthorizationFailure_AUTHORIZATION_FAILURE_RESOURCE_CHANGED, true
	case errors.Is(err, custody.ErrInvalidEnvelope), errors.Is(err, custody.ErrKeyUnavailable), errors.Is(err, errInvalidCredential):
		return pb.AuthorizationFailure_AUTHORIZATION_FAILURE_INVALID_CLIENT, true
	}
	return 0, false
}
