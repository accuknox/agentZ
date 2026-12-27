package runtime

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	baoapi "github.com/openbao/openbao/api/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/custody"
	"github.com/accuknox/agentz/internal/custody/custodytest"
	"github.com/accuknox/agentz/internal/inference"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/oauth"
	"github.com/accuknox/agentz/internal/oauth/oauthtest"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	secretstore "github.com/accuknox/agentz/internal/secret"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const testCallback = "https://agentz.example.com/mcps/oauth/callback"

type signInWorker struct {
	*worker
	*Authorizations
	provider *oauthtest.Provider
}

func newSignInWorker(t *testing.T) *signInWorker {
	t.Helper()
	w, provider := newWorker(t), oauthtest.New(t)
	cfg := Config{Client: w.kube, APIReader: w.kube, OpenBao: w.kv}
	return &signInWorker{
		worker:   w,
		provider: provider,
		Authorizations: &Authorizations{
			scopedTarget:       scopedTarget{Target: configuration.Target{Reader: w.kube, Writer: w.kube}},
			AuthorizationStore: AuthorizationStore{OpenBao: w.kv, HTTP: provider.Client()},
			credentials:        newCredentialServer(cfg),
		},
	}
}

// signInTo stages a connection and returns the sign-in that is bound to it.
func (w *signInWorker) signInTo(t *testing.T) (sealed, *pb.AuthorizationRef) {
	t.Helper()
	const name = "tracker"
	found, err := w.Discover(t.Context(), &pb.DiscoverAuthorizationRequest{
		Scope:       w.change(name).Scope,
		EndpointUrl: w.provider.URL + "/mcp",
	})
	if err != nil || found.Failure != 0 {
		t.Fatalf("discover: %v, %v", found.GetFailure(), err)
	}
	cfg := mcp.Configuration{
		Name:  name,
		URL:   w.provider.URL + "/mcp",
		OAuth: &oauth.Settings{},
	}
	if err := json.Unmarshal(found.SettingsJson, cfg.OAuth); err != nil {
		t.Fatal(err)
	}
	change, resource := w.stageMCP(t, cfg)
	s := w.sealMCP(t, cfg, resource, uuid.Nil, "unused")
	return s, &pb.AuthorizationRef{Scope: change.Scope, Intent: s.raw}
}

func (w *signInWorker) approve(t *testing.T, ref *pb.AuthorizationRef, sealedClient string) *pb.CompleteAuthorizationRequest {
	t.Helper()
	challenge, err := w.Begin(t.Context(), &pb.BeginAuthorizationRequest{
		Authorization: ref,
		RedirectUrl:   testCallback,
		Client:        sealedClient,
	})
	if err != nil || challenge.Failure != 0 {
		t.Fatalf("begin: %v, %v", challenge.GetFailure(), err)
	}
	answer := w.provider.Approve(t, challenge.Url)
	if answer.Get("state") != challenge.State {
		t.Fatal("the challenge names another state")
	}
	return &pb.CompleteAuthorizationRequest{
		Authorization: ref,
		State:         answer.Get("state"),
		Code:          answer.Get("code"),
		Issuer:        answer.Get("iss"),
	}
}

func (w *signInWorker) finishes(t *testing.T, answer *pb.CompleteAuthorizationRequest) *pb.AuthorizationResult {
	t.Helper()
	result, err := w.Complete(t.Context(), answer)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func signInRequest(s sealed) *pb.CredentialRequest { return &pb.CredentialRequest{Intent: s.raw} }

func TestSignInActivatesTheReservedConnection(t *testing.T) {
	w := newSignInWorker(t)
	s, ref := w.signInTo(t)
	answer := w.approve(t, ref, "")
	result := w.finishes(t, answer)
	if result.State != pb.AuthorizationState_AUTHORIZATION_STATE_STORED {
		t.Fatalf("state = %v, failure = %v", result.State, result.Failure)
	}
	var receipt custody.Receipt
	if err := jsonv2.Unmarshal(result.Receipt, &receipt); err != nil || !receipt.Proves(s.Binding, s.raw, "") {
		t.Fatalf("the receipt does not prove this sign-in: %v", err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if found := oauthtest.Leaks(string(encoded) + string(result.Receipt)); len(found) > 0 {
		t.Errorf("the control plane received %v", found)
	}
	// The reply can be lost, so the evidence has to be readable again.
	again, err := w.Status(t.Context(), ref)
	if err != nil || !bytes.Equal(again.Receipt, result.Receipt) {
		t.Fatalf("status lost the receipt: %v", err)
	}
	reused := w.finishes(t, answer)
	if reused.Failure != pb.AuthorizationFailure_AUTHORIZATION_FAILURE_USED {
		t.Errorf("a reused callback returned %v", reused.Failure)
	}
	if active, err := w.Activate(t.Context(), signInRequest(s)); err != nil || active.Refusal != 0 {
		t.Fatalf("activate: %v, %v", active.GetRefusal(), err)
	}
	conn := w.tracker(t)
	if configuration.Staged(conn) || mcp.Revision(conn) != s.Operation.String() || conn.Spec.Auth.OAuth == nil {
		t.Fatalf("the connection does not use the sign-in: %+v", conn.Spec.Auth)
	}
}

func TestSignInUsesAnEncryptedClient(t *testing.T) {
	w := newSignInWorker(t)
	w.provider.NoRegistration = true
	s, ref := w.signInTo(t)
	refused, err := w.Begin(t.Context(), &pb.BeginAuthorizationRequest{Authorization: ref, RedirectUrl: testCallback})
	if err != nil || refused.Failure != pb.AuthorizationFailure_AUTHORIZATION_FAILURE_CLIENT_REQUIRED {
		t.Fatalf("begin without a client: %v, %v", refused.GetFailure(), err)
	}
	_, err = w.Begin(t.Context(), &pb.BeginAuthorizationRequest{
		Authorization: ref,
		RedirectUrl:   testCallback,
		ClientId:      "manual",
		ClientSecret:  "plaintext",
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("a plaintext client returned %v", err)
	}
	recipient, err := w.Recipient(t.Context(), &pb.RecipientRequest{})
	if err != nil {
		t.Fatal(err)
	}
	key, err := custody.PublicKey(recipient.PublicKey, recipient.KeyId)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := custody.Seal(key, s.raw, AuthorizationClient{ID: "manual", Secret: "synthetic-client-secret"})
	if err != nil {
		t.Fatal(err)
	}
	result := w.finishes(t, w.approve(t, ref, envelope))
	if result.State != pb.AuthorizationState_AUTHORIZATION_STATE_STORED {
		t.Fatalf("state = %v, failure = %v", result.State, result.Failure)
	}
}

func TestSignInRefusesAnotherScope(t *testing.T) {
	w := newSignInWorker(t)
	_, ref := w.signInTo(t)
	answer := w.approve(t, ref, "")
	changes := map[string]func(*pb.ConfigurationScope){
		"user":      func(s *pb.ConfigurationScope) { s.ActorId = "user-2" },
		"workspace": func(s *pb.ConfigurationScope) { s.Workspace.WorkspaceId, s.Workspace.Uid = "", "" },
		"installation": func(s *pb.ConfigurationScope) {
			s.InstallationId, s.Workspace.InstallationId = uuid.NewString(), uuid.NewString()
		},
		"organization": func(s *pb.ConfigurationScope) { s.Workspace.OrganizationId = "org-2" },
	}
	for name, change := range changes {
		scope := w.change("tracker").Scope
		change(scope)
		_, err := w.Complete(t.Context(), &pb.CompleteAuthorizationRequest{
			Authorization: &pb.AuthorizationRef{Scope: scope, Intent: ref.Intent},
			State:         answer.State,
			Code:          answer.Code,
			Issuer:        answer.Issuer,
		})
		if err == nil {
			t.Errorf("another %s was accepted", name)
		}
	}
	if sent := w.provider.Requests("authorization_code"); sent != 0 {
		t.Errorf("the code was sent %d times", sent)
	}
}

func TestSignInRefusesAReplacedConnection(t *testing.T) {
	w := newSignInWorker(t)
	_, ref := w.signInTo(t)
	answer := w.approve(t, ref, "")
	conn := w.tracker(t)
	conn.Finalizers = nil
	if err := w.kube.Update(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	if err := w.kube.Delete(t.Context(), conn); err != nil {
		t.Fatal(err)
	}
	w.signInTo(t)
	result := w.finishes(t, answer)
	if result.Failure != pb.AuthorizationFailure_AUTHORIZATION_FAILURE_RESOURCE_CHANGED {
		t.Fatalf("failure = %v", result.Failure)
	}
	if sent := w.provider.Requests("authorization_code"); sent != 0 {
		t.Errorf("the code was sent %d times", sent)
	}
}

func TestCancellationDuringTheExchangeWins(t *testing.T) {
	w := newSignInWorker(t)
	s, ref := w.signInTo(t)
	answer := w.approve(t, ref, "")
	w.provider.Intercept = func(http.ResponseWriter, url.Values) bool {
		if closure, err := w.Close(t.Context(), signInRequest(s)); err != nil || closure.Active {
			t.Errorf("close: %v", err)
		}
		return false
	}
	result := w.finishes(t, answer)
	if result.Failure != pb.AuthorizationFailure_AUTHORIZATION_FAILURE_RESOURCE_CHANGED {
		t.Fatalf("failure = %v", result.Failure)
	}
	if len(w.provider.Revoked()) != 1 {
		t.Error("the unused grant was not revoked")
	}
	if found := oauthtest.Leaks(w.bao.Dump()); len(found) > 0 {
		t.Errorf("the canceled sign-in left %v", found)
	}
}

func TestLostExchangeNeedsANewSignIn(t *testing.T) {
	w := newSignInWorker(t)
	_, ref := w.signInTo(t)
	answer := w.approve(t, ref, "")
	w.provider.Intercept = oauthtest.Drop
	result := w.finishes(t, answer)
	if result.Failure != pb.AuthorizationFailure_AUTHORIZATION_FAILURE_UNKNOWN {
		t.Fatalf("failure = %v", result.Failure)
	}
	w.provider.Intercept = nil
	if result := w.finishes(t, answer); result.Failure != pb.AuthorizationFailure_AUTHORIZATION_FAILURE_USED {
		t.Fatalf("second attempt = %v", result.Failure)
	}
	if sent := w.provider.Requests("authorization_code"); sent != 1 {
		t.Errorf("the code was sent %d times", sent)
	}
}

func (w *signInWorker) expiringMCP(t *testing.T) (sealed, oauth.Stored[mcp.OAuthSecretRecord], string) {
	t.Helper()
	s, ref := w.signInTo(t)
	w.finishes(t, w.approve(t, ref, ""))
	if _, err := w.Activate(t.Context(), signInRequest(s)); err != nil {
		t.Fatal(err)
	}
	conn := w.tracker(t)
	stored := mcp.StoredOAuth(w.provider.Client(), conn.Spec.Auth.OAuth)
	path := conn.Spec.Auth.OAuth.SecretRef.Path
	secret, err := w.kv.Get(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	record, err := stored.Decode(secret.Data)
	if err != nil {
		t.Fatal(err)
	}
	record.Token.Expiry = time.Now().Add(-time.Minute)
	data, err := mcp.OAuthRecordData(record)
	if err != nil {
		t.Fatal(err)
	}
	data[custody.ReceiptField] = secret.Data[custody.ReceiptField]
	if _, err := w.kv.Put(t.Context(), path, data); err != nil {
		t.Fatal(err)
	}
	return s, stored, path
}

// TestRenewalNeedsNoControlPlane uses only what the cluster holds. Removing
// the connection's credential must then end its use.
func TestRenewalNeedsNoControlPlane(t *testing.T) {
	w := newSignInWorker(t)
	s, stored, path := w.expiringMCP(t)
	renewed, _, err := stored.Renew(t.Context(), w.kv, path)
	if err != nil || !oauth.TokenUsable(renewed.Token, time.Now()) {
		t.Fatalf("renew: %v", err)
	}
	if err := w.credentials.store.Retire(t.Context(), mcp.SecretPath(w.namespace, "tracker"), s.Operation); err != nil {
		t.Fatal(err)
	}
	if _, _, err := stored.Renew(t.Context(), w.kv, path); !errors.Is(err, oauth.ErrWithdrawn) {
		t.Fatalf("a removed credential returned %v", err)
	}
	if found := oauthtest.Leaks(w.bao.Dump()); len(found) > 0 {
		t.Errorf("the removed credential left %v", found)
	}
}

func TestMCPRetirementDuringRenewalStopsSaveRetries(t *testing.T) {
	w := newSignInWorker(t)
	_, stored, path := w.expiringMCP(t)
	w.provider.Intercept = func(http.ResponseWriter, url.Values) bool {
		if err := custody.Retire(t.Context(), w.kv, path); err != nil {
			t.Error(err)
		}
		return false
	}
	reads := 0
	w.bao.Before = func(r *http.Request) error {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/data/") {
			reads++
		}
		return nil
	}
	if _, _, err := stored.Renew(t.Context(), w.kv, path); !errors.Is(err, oauth.ErrWithdrawn) {
		t.Fatalf("retired credential returned %v", err)
	}
	if reads != 2 || len(w.provider.Revoked()) != 1 {
		t.Fatalf(
			"expected one initial read and one check before revoking, got %d reads and %d revocations", reads,
			len(w.provider.Revoked()),
		)
	}
	if found := oauthtest.Leaks(w.bao.Dump()); len(found) > 0 {
		t.Errorf("retired credential left %v", found)
	}
}

func TestAgentSecretSignIn(t *testing.T) {
	w := newSignInWorker(t)
	settings := oauth.Settings{
		Issuer:                w.provider.URL,
		AuthorizationEndpoint: w.provider.URL + "/authorize",
		TokenEndpoint:         w.provider.URL + "/token",
		RegistrationEndpoint:  w.provider.URL + "/register",
		Resource:              w.provider.URL + "/mcp",
		Scopes:                []string{"tools"},
	}
	signIn := &secretstore.OAuthConfiguration{
		Provider:    "synthetic",
		EndpointURL: w.provider.URL + "/mcp",
		Settings:    settings,
	}
	raw, err := json.Marshal(signIn)
	if err != nil {
		t.Fatal(err)
	}
	resource := custody.Resource{ID: uuid.New()}
	reserved, err := w.secrets.Reserve(t.Context(), &pb.ReserveAgentSecretRequest{
		Workspace:  w.workspace,
		Agent:      "researcher",
		AgentUid:   "agent-uid",
		ResourceId: resource.ID.String(),
		Key:        "SERVICE_TOKEN",
		Hosts:      []string{"api.example.com"},
		ActorId:    "user-1",
		OauthJson:  raw,
	})
	if err != nil {
		t.Fatal(err)
	}
	resource.UID = types.UID(reserved.Uid)
	public, err := json.Marshal(secretstore.Configuration{
		Agent:    "researcher",
		AgentUID: "agent-uid",
		Key:      "SERVICE_TOKEN",
		Hosts:    []string{"api.example.com"},
		OAuth:    signIn,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := sealed{
		Descriptor: custody.Descriptor{
			Binding: custody.Binding{
				Operation:    uuid.New(),
				Actor:        "user-1",
				Organization: "org-1",
				Workspace:    "ws-1",
				Installation: w.installationID,
				Kind:         custody.KindAgentSecret,
				Purpose:      custody.PurposeCreate,
				Resource:     resource,
				KeyID:        "none",
			},
			Configuration: jsontext.Value(public),
		},
	}
	if s.raw, err = jsonv2.Marshal(s.Descriptor); err != nil {
		t.Fatal(err)
	}
	ref := &pb.AuthorizationRef{Scope: w.change("x").Scope, Intent: s.raw}
	result := w.finishes(t, w.approve(t, ref, ""))
	if result.State != pb.AuthorizationState_AUTHORIZATION_STATE_STORED {
		t.Fatalf("state = %v, failure = %v", result.State, result.Failure)
	}
	if active, err := w.Activate(t.Context(), signInRequest(s)); err != nil || active.Refusal != 0 {
		t.Fatalf("activate: %v, %v", active.GetRefusal(), err)
	}
	secret, err := w.kv.Get(t.Context(), secretstore.SecretPrefix(w.namespace, "researcher", "SERVICE_TOKEN")+"/"+s.Operation.String())
	if err != nil {
		t.Fatal(err)
	}
	record, err := secretstore.DecodeRecord[secretstore.OAuthRecord](secret.Data)
	if err != nil || record.Token == nil || record.Config.TokenEndpoint != settings.TokenEndpoint {
		t.Fatalf("the proxy cannot use the record: %v", err)
	}
}

// TestHostedSignInNeverReadsCredentials runs with the Hosted gateway's OpenBao
// policy, which may write connection credentials but not read them.
func TestHostedSignInNeverReadsCredentials(t *testing.T) {
	provider := oauthtest.New(t)
	bao, kv := custodytest.New(t)
	var writes int
	bao.Before = func(r *http.Request) error {
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/mcp-connections/") {
			t.Errorf("read %s", r.URL.Path)
		}
		return nil
	}
	bao.After = func(r *http.Request) error {
		if r.Method != http.MethodGet && strings.Contains(r.URL.Path, "/mcp-connections/") {
			if writes++; writes == 1 {
				return custodytest.ErrLost
			}
		}
		return nil
	}
	w := newWorker(t)
	hosted := HostedAuthorizations(configuration.Target{Reader: w.kube, Writer: w.kube}, "ws-hosted", metav1.OwnerReference{},
		AuthorizationStore{OpenBao: kv, HTTP: provider.Client()})
	settings := oauth.Settings{
		Issuer:                provider.URL,
		AuthorizationEndpoint: provider.URL + "/authorize",
		TokenEndpoint:         provider.URL + "/token",
	}
	public, err := json.Marshal(mcp.Configuration{Name: "tracker", URL: provider.URL + "/mcp", OAuth: &settings})
	if err != nil {
		t.Fatal(err)
	}
	intent, err := jsonv2.Marshal(custody.Descriptor{
		Binding: custody.Binding{
			Operation:    uuid.New(),
			Actor:        "user-1",
			Organization: "org-1",
			Workspace:    "ws-1",
			Kind:         custody.KindMCPConnection,
			Purpose:      custody.PurposeCreate,
		},
		Configuration: jsontext.Value(public),
	})
	if err != nil {
		t.Fatal(err)
	}
	ref := &pb.AuthorizationRef{
		Intent: intent,
		Scope: &pb.ConfigurationScope{
			ActorId:   "user-1",
			Workspace: &pb.WorkspaceRef{OrganizationId: "org-1", WorkspaceId: "ws-1"},
		},
	}
	challenge, err := hosted.Begin(t.Context(), &pb.BeginAuthorizationRequest{Authorization: ref, RedirectUrl: testCallback})
	if err != nil || challenge.Failure != 0 {
		t.Fatalf("begin: %v, %v", challenge.GetFailure(), err)
	}
	answer := provider.Approve(t, challenge.Url)
	result, err := hosted.Complete(t.Context(), &pb.CompleteAuthorizationRequest{
		Authorization: ref,
		State:         answer.Get("state"),
		Code:          answer.Get("code"),
		Issuer:        answer.Get("iss"),
	})
	if err != nil || result.State != pb.AuthorizationState_AUTHORIZATION_STATE_HELD {
		t.Fatalf("state = %v, failure = %v, %v", result.GetState(), result.GetFailure(), err)
	}
	if writes != 0 {
		t.Fatal("the credential was stored before anything owned it")
	}
	if err := hosted.Take(t.Context(), ref); status.Code(err) != codes.Unavailable {
		t.Fatalf("a lost write returned %v", err)
	}
	for range 2 {
		if err := hosted.Take(t.Context(), ref); err != nil {
			t.Fatal(err)
		}
	}
	if result, err := hosted.Status(t.Context(), ref); err != nil || result.State != pb.AuthorizationState_AUTHORIZATION_STATE_STORED {
		t.Errorf("status = %v, %v", result.GetState(), err)
	}
	if found := oauthtest.Leaks(flowRecords(bao)); len(found) > 0 {
		t.Errorf("the finished sign-in still holds %v", found)
	}
	bao.Expire()
	if err := hosted.Take(t.Context(), ref); status.Code(err) != codes.Aborted {
		t.Errorf("an expired sign-in returned %v", err)
	}
	if found := oauthtest.Leaks(bao.Dump()); len(found) == 0 {
		t.Error("the stored credential expired with its sign-in")
	}
}

func flowRecords(bao *custodytest.OpenBao) string {
	lines := strings.Split(bao.Dump(), "\n")
	return strings.Join(slices.DeleteFunc(lines, func(line string) bool { return !strings.Contains(line, "/oauth-flows/") }), "\n")
}

// openAI imitates the device sign-in endpoints of the Codex subscription.
type openAI struct {
	approved  bool
	exchanges int
}

func (o *openAI) RoundTrip(r *http.Request) (*http.Response, error) {
	answer := func(code int, body any) (*http.Response, error) {
		raw, err := json.Marshal(body)
		return &http.Response{
			StatusCode: code,
			Header:     http.Header{},
			Body:       io.NopCloser(bytes.NewReader(raw)),
			Request:    r,
		}, err
	}
	switch r.URL.Path {
	case "/api/accounts/deviceauth/usercode":
		return answer(http.StatusOK, map[string]string{
			"device_auth_id": "device-1",
			"user_code":      "ABCD-1234",
			"interval":       "5",
		})
	case "/api/accounts/deviceauth/token":
		if !o.approved {
			return answer(http.StatusForbidden, map[string]string{})
		}
		return answer(http.StatusOK, map[string]string{
			"authorization_code": "synthetic-code-1",
			"code_verifier":      "verifier",
		})
	case "/oauth/token":
		o.exchanges++
		claims := base64.RawURLEncoding.EncodeToString([]byte(`{"chatgpt_account_id":"account-1"}`))
		return answer(http.StatusOK, map[string]any{
			"access_token":  "synthetic-access-1",
			"refresh_token": "synthetic-refresh-1",
			"id_token":      "h." + claims + ".s",
			"expires_in":    3600,
		})
	}
	return answer(http.StatusNotFound, map[string]string{})
}

func TestSubscriptionSignInWaitsForItsProvider(t *testing.T) {
	w := newSignInWorker(t)
	service := &openAI{}
	w.HTTP = &http.Client{Transport: service}
	w.Catalog = inference.NewCatalog(w.HTTP)
	id, ref := w.subscription(t, api.InferenceProviderKindOpenAICodex, nil)
	challenge, err := w.Begin(t.Context(), &pb.BeginAuthorizationRequest{Authorization: ref})
	if err != nil || challenge.UserCode != "ABCD-1234" || challenge.IntervalSeconds != 5 {
		t.Fatalf("challenge = %+v, %v", challenge, err)
	}
	if result, err := w.Poll(t.Context(), ref); err != nil || result.State != pb.AuthorizationState_AUTHORIZATION_STATE_WAITING {
		t.Fatalf("poll before approval = %v, %v", result.GetState(), err)
	}
	service.approved = true
	polled.Clear()
	if result, err := w.Poll(t.Context(), ref); err != nil || result.State != pb.AuthorizationState_AUTHORIZATION_STATE_HELD {
		t.Fatalf("poll after approval = %v, %v, %v", result.GetState(), result.GetFailure(), err)
	}

	provider := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "ip-1", Namespace: w.namespace},
	}
	provider.Spec.Kind = api.InferenceProviderKindOpenAICodex
	change := w.change("ip-1")
	if err := configuration.Stage(t.Context(), w.Target, provider, change); err != nil {
		t.Fatal(err)
	}
	stranger := w.change("ip-1")
	stranger.Scope.ActorId = "user-2"
	if err := w.claimSubscription(t.Context(), provider, &pb.InferenceWrite{Change: stranger, AuthorizationId: id.String()}); err == nil {
		t.Fatal("another user claimed the sign-in")
	}
	target := inference.CredentialPath(provider.Namespace, provider.Name, provider.Spec.Kind, change.OperationId)
	w.bao.After = func(r *http.Request) error {
		if r.Method != http.MethodGet && strings.HasSuffix(r.URL.Path, "/"+target) {
			w.bao.After = nil
			return custodytest.ErrLost
		}
		return nil
	}
	for range 2 {
		err := w.claimSubscription(t.Context(), provider, &pb.InferenceWrite{Change: change, AuthorizationId: id.String()})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := w.claimSubscription(t.Context(), provider, &pb.InferenceWrite{Change: w.change("ip-1"), AuthorizationId: id.String()}); err == nil {
		t.Fatal("a second save claimed the same sign-in")
	}
	record, _, err := inference.ResolveSubscription(t.Context(), w.Reader, w.HTTP, w.kv, provider)
	if err != nil || record.AccountID != "account-1" || service.exchanges != 1 {
		t.Fatalf("record = %+v after %d exchanges, %v", record.AccountID, service.exchanges, err)
	}
	if _, err := w.kv.Get(t.Context(), flowPath(w.namespace, id.String())); errors.Is(err, baoapi.ErrSecretNotFound) {
		t.Fatal("the flow is gone, so a retry could not be recognized")
	}
	w.discardSubscription(t.Context(), &api.InferenceProvider{
		ObjectMeta: provider.ObjectMeta,
		Spec:       api.InferenceProviderSpec{Kind: provider.Spec.Kind},
	}, change.OperationId)
	if found := oauthtest.Leaks(w.bao.Dump()); len(found) > 0 {
		t.Errorf("a rejected save left %v", found)
	}
}

func (w *signInWorker) subscription(t *testing.T, kind api.InferenceProviderKind, provider *api.InferenceProvider) (uuid.UUID, *pb.AuthorizationRef) {
	t.Helper()
	cfg := SubscriptionConfiguration{Kind: kind}
	id := uuid.New()
	binding := custody.Binding{
		Operation:    id,
		Actor:        "user-1",
		Organization: "org-1",
		Workspace:    "ws-1",
		Installation: w.installationID,
		Kind:         custody.KindInferenceProvider,
		Purpose:      custody.PurposeCreate,
	}
	if provider != nil {
		cfg.Name, cfg.Revision = provider.Name, configuration.Revision(provider)
		binding.Purpose, binding.Resource.UID = custody.PurposeReplace, provider.UID
	}
	public, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	intent, err := jsonv2.Marshal(custody.Descriptor{Binding: binding, Configuration: jsontext.Value(public)})
	if err != nil {
		t.Fatal(err)
	}
	ref := &pb.AuthorizationRef{Scope: w.change("x").Scope, Intent: intent}
	return id, ref
}

type claudeProvider struct {
	exchanges, refreshes int
	onRefresh            func()
}

func (p *claudeProvider) RoundTrip(req *http.Request) (*http.Response, error) {
	body := "{}"
	switch req.URL.Path {
	case "/v1/oauth/token":
		var request map[string]string
		if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
			return nil, err
		}
		switch request["grant_type"] {
		case "authorization_code":
			if request["code"] != "synthetic-code-1" || request["code_verifier"] == "" || request["state"] == "" {
				return nil, errors.New("invalid pasted callback")
			}
			p.exchanges++
			body = `{"access_token":"synthetic-access-1","refresh_token":"synthetic-refresh-1","expires_in":1}`
		case "refresh_token":
			p.refreshes++
			if p.onRefresh != nil {
				p.onRefresh()
			}
			body = `{"access_token":"synthetic-access-2","refresh_token":"synthetic-refresh-2","expires_in":3600}`
		}
	case "/api.json":
		body = `{"anthropic":{"npm":"@ai-sdk/anthropic","models":{"claude-model":{"name":"Claude","modalities":{"input":["text"],"output":["text"]},"limit":{"context":1024,"output":256}}}}}`
	case "/api/oauth/profile":
		body = `{"account":{"uuid":"account-1"}}`
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func TestClaudeSubscriptionConsent(t *testing.T) {
	ctx := t.Context()
	w := newSignInWorker(t)
	service := &claudeProvider{}
	w.HTTP = &http.Client{Transport: service}
	w.Catalog = inference.NewCatalog(w.HTTP)
	if err := corev1.AddToScheme(w.kube.Scheme()); err != nil {
		t.Fatal(err)
	}
	org := api.ScopeNamespace(api.ResourceScopeOrganisation, "org-1")
	createErr := w.kube.Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: w.namespace,
			Labels: map[string]string{
				api.WorkspaceNameLabel:        w.namespace,
				api.TenantOrganizationIDLabel: org,
			},
		},
	})
	if createErr != nil {
		t.Fatal(createErr)
	}
	var tenant api.Tenant
	if err := w.kube.Get(ctx, client.ObjectKey{Name: org}, &tenant); err != nil {
		t.Fatal(err)
	}
	consent := func(enabled bool) {
		t.Helper()
		tenant.Spec.AllowClaudeSubscription = enabled
		if err := w.kube.Update(ctx, &tenant); err != nil {
			t.Error(err)
		}
	}
	consent(true)
	id, ref := w.subscription(t, api.InferenceProviderKindClaudeSubscription, nil)
	challenge, err := w.Begin(ctx, &pb.BeginAuthorizationRequest{Authorization: ref})
	if err != nil || challenge.GetState() == "" {
		t.Fatalf("begin: %v, %v", challenge.GetFailure(), err)
	}
	answer := &pb.CompleteAuthorizationRequest{
		Authorization: ref,
		State:         challenge.State,
		Code:          "synthetic-code-1",
	}
	result := w.finishes(t, answer)
	if result.State != pb.AuthorizationState_AUTHORIZATION_STATE_HELD || result.Models.GetFailure() != 0 {
		t.Fatalf("callback: %v, %v", result.State, result.Models.GetFailure())
	}
	if result := w.finishes(t, answer); result.Failure != pb.AuthorizationFailure_AUTHORIZATION_FAILURE_USED || service.exchanges != 1 {
		t.Fatal("pasted code was reused")
	}
	provider := &api.InferenceProvider{
		ObjectMeta: metav1.ObjectMeta{Name: "claude", Namespace: w.namespace},
	}
	provider.Spec.Kind = api.InferenceProviderKindClaudeSubscription
	change := w.change(provider.Name)
	if err := configuration.Stage(ctx, w.Target, provider, change); err != nil {
		t.Fatal(err)
	}
	if err := w.claimSubscription(ctx, provider, &pb.InferenceWrite{Change: change, AuthorizationId: id.String()}); err != nil {
		t.Fatal(err)
	}
	configuration.Activate(provider)
	if err := w.kube.Update(ctx, provider); err != nil {
		t.Fatal(err)
	}
	models := func(want pb.AuthorizationFailure) {
		t.Helper()
		got, err := w.Models(ctx, &pb.SubscriptionModelsRequest{
			Scope:    ref.Scope,
			Name:     provider.Name,
			Revision: configuration.Revision(provider),
		})
		if err != nil || got.Failure != want {
			t.Fatalf("models: %v, want %v, %v", got.GetFailure(), want, err)
		}
	}
	const disabled = pb.AuthorizationFailure_AUTHORIZATION_FAILURE_SUBSCRIPTION_DISABLED
	consent(false)
	models(disabled)
	if service.refreshes != 0 {
		t.Fatal("refreshed without consent")
	}
	consent(true)
	service.onRefresh = func() { consent(false) }
	models(disabled)
	consent(true)
	models(0)
	consent(false)
	models(disabled)
	if service.refreshes != 1 {
		t.Fatal("rotated token was lost or reused")
	}
	consent(true)
	_, reauth := w.subscription(t, provider.Spec.Kind, provider)
	pending, err := w.Begin(ctx, &pb.BeginAuthorizationRequest{Authorization: reauth})
	if err != nil || pending.GetState() == "" {
		t.Fatalf("reauthorize: %v, %v", pending.GetFailure(), err)
	}
	if err := w.kube.Delete(ctx, provider); err != nil {
		t.Fatal(err)
	}
	path := inference.CredentialPath(provider.Namespace, provider.Name, provider.Spec.Kind, provider.Spec.CredentialRevision)
	if err := custody.Retire(ctx, w.kv, path); err != nil {
		t.Fatal(err)
	}
	if found := oauthtest.Leaks(w.bao.Dump()); len(found) > 0 {
		t.Fatalf("retired subscription still holds %v", found)
	}
	late := &pb.CompleteAuthorizationRequest{
		Authorization: reauth,
		State:         pending.State,
		Code:          "synthetic-code-1",
	}
	if result := w.finishes(t, late); result.Failure != pb.AuthorizationFailure_AUTHORIZATION_FAILURE_RESOURCE_CHANGED || service.exchanges != 1 {
		t.Fatal("retired subscription accepted a pending callback")
	}
	request := &pb.SubscriptionModelsRequest{
		Scope:    ref.Scope,
		Name:     provider.Name,
		Revision: configuration.Revision(provider),
	}
	if _, err := w.Models(ctx, request); status.Code(err) != codes.NotFound {
		t.Fatalf("deleted provider could still use its cached token: %v", err)
	}
}
