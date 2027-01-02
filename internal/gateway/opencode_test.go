package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/native"
	"github.com/accuknox/agentz/internal/runtime"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type ptyWebSocketCase struct {
	name, origin, protocol string
	status                 int
}

type proxyCredentialCase struct {
	name       string
	controller string
	status     int
	upstream   bool
}

type chatQueries struct{ gatewaydb.Querier }

// GatewayGetChatSession reports that no chat session is stored.
func (q *chatQueries) GatewayGetChatSession(context.Context, gatewaydb.GatewayGetChatSessionParams) (gatewaydb.ChatSession, error) {
	return gatewaydb.ChatSession{}, pgx.ErrNoRows
}

// TestPTYWebSocketAuthentication keeps browser bearers out of upstream protocols.
func TestPTYWebSocketAuthentication(t *testing.T) {
	service := &Service{cfg: Config{AllowedWebOrigins: []string{"https://app.example.com"}}}
	cases := []ptyWebSocketCase{
		{
			"allowed origin",
			"https://app.example.com",
			"agentz.pty, agentz.bearer.test-token",
			http.StatusNoContent,
		},
		{
			"origin suffix",
			"https://app.example.com.attacker.example",
			"agentz.pty, agentz.bearer.test-token",
			http.StatusForbidden,
		},
		{
			"missing origin",
			"",
			"agentz.pty, agentz.bearer.test-token",
			http.StatusForbidden,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/api/opencode/test/api/pty/pty_test/connect", nil)
			request.Header.Set("Upgrade", "websocket")
			request.Header.Set("Origin", test.origin)
			request.Header.Set("Sec-WebSocket-Protocol", test.protocol)
			response := httptest.NewRecorder()
			service.ptyWebsocketAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Sec-WebSocket-Protocol") != "agentz.pty" {
					t.Error("bearer was retained in the upstream subprotocol")
				}
				if r.Header.Get("Authorization") != "Bearer test-token" {
					t.Error("bearer was not forwarded to authentication")
				}
				w.WriteHeader(http.StatusNoContent)
			})).ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("got %d, want %d", response.Code, test.status)
			}
		})
	}
}

// TestProxyAuthenticatesAsAgent replaces the caller's credential with the
// password of the Agent that owns the OpenCode Secret.
func TestProxyAuthenticatesAsAgent(t *testing.T) {
	cases := []proxyCredentialCase{
		{
			name:       "agent secret",
			controller: "agent-uid",
			status:     http.StatusOK,
			upstream:   true,
		},
		{
			name:       "foreign secret",
			controller: "other-uid",
			status:     http.StatusServiceUnavailable,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			var authorization, path string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				authorization, path = r.Header.Get("Authorization"), r.URL.Path
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"data":[],"cursor":{}}`))
			}))
			defer upstream.Close()
			target, err := url.Parse(upstream.URL)
			if err != nil {
				t.Fatal(err)
			}
			service := proxyTestService(t, target.Host, test.controller)
			request := httptest.NewRequest(http.MethodGet, "/api/opencode/coder/api/session/ses_test/message", nil)
			request.Header.Set("Authorization", "Bearer caller-token")
			request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, requestAuth{
				actorType:       requestActorSystem,
				workspaceID:     testWorkspaceID,
				tenantNamespace: testWorkspaceNS,
			}))
			router := chi.NewRouter()
			router.HandleFunc(opencodePrefix+"/{agentName}/*", service.handleOpenCodeProxy)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			if response.Code != test.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, test.status, response.Body)
			}
			if !test.upstream {
				if path != "" {
					t.Fatal("request reached the agent without its credential")
				}
				return
			}
			want := &http.Request{Header: http.Header{}}
			want.SetBasicAuth("opencode", "agent-password")
			if authorization != want.Header.Get("Authorization") {
				t.Fatalf("upstream Authorization = %q", authorization)
			}
			if path != "/api/session/ses_test/message" {
				t.Fatalf("upstream path = %q", path)
			}
		})
	}
}

type passwordRotationCase struct {
	name     string
	body     io.Reader
	accepted string
	status   int
	attempts int
}

// TestProxyRereadsRotatedPassword replays a request OpenCode refused under a
// rotated password, and never passes the refusal on as the caller's own 401.
func TestProxyRereadsRotatedPassword(t *testing.T) {
	cases := []passwordRotationCase{
		{
			name:     "replayable",
			accepted: "agent-password",
			status:   http.StatusOK,
			attempts: 2,
		},
		{
			name:     "streamed body",
			body:     strings.NewReader("{}"),
			accepted: "agent-password",
			status:   http.StatusBadGateway,
			attempts: 1,
		},
		{
			name:     "still refused",
			accepted: "unknown",
			status:   http.StatusBadGateway,
			attempts: 2,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			attempts := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts++
				if _, password, _ := r.BasicAuth(); password != test.accepted {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"data":[],"cursor":{}}`))
			}))
			defer upstream.Close()
			target, err := url.Parse(upstream.URL)
			if err != nil {
				t.Fatal(err)
			}
			service := proxyTestService(t, target.Host, "agent-uid")
			resolved, err := service.kube.resolver.resolveAgent(t.Context(), testWorkspaceNS, "coder")
			if err != nil {
				t.Fatal(err)
			}
			service.agents.passwords = map[string]openCodeCredential{
				target.Host: {agent: resolved.Agent, password: "rotated-away"},
			}
			request := httptest.NewRequest(http.MethodGet, "/api/opencode/coder/api/session/ses_test/message", test.body)
			request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, requestAuth{
				actorType:       requestActorSystem,
				workspaceID:     testWorkspaceID,
				tenantNamespace: testWorkspaceNS,
			}))
			router := chi.NewRouter()
			router.HandleFunc(opencodePrefix+"/{agentName}/*", service.handleOpenCodeProxy)
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)

			if response.Code != test.status || attempts != test.attempts {
				t.Fatalf("status = %d after %d attempts, want %d after %d: %s",
					response.Code, attempts, test.status, test.attempts, response.Body)
			}
			if got := service.agents.cached(resolved); got != "agent-password" {
				t.Fatalf("cached password = %q, want the Secret's", got)
			}
		})
	}
}

func proxyTestService(t *testing.T, target, controller string) *Service {
	t.Helper()
	scheme := kruntime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	agent := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "coder",
			Namespace: testWorkspaceNS,
			UID:       "agent-uid",
		},
		Status: agentzv1alpha1.AgentStatus{
			Conditions: []metav1.Condition{{
				Type:   agentzv1alpha1.ConditionTypeReady.String(),
				Status: metav1.ConditionTrue,
			}},
		},
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "coder" + agentzv1alpha1.OpenCodeSecretSuffix,
			Namespace: testWorkspaceNS,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "agentz.accuknox.com/v1alpha1",
				Kind:       "Agent",
				Name:       "coder",
				UID:        types.UID(controller),
				Controller: new(true),
			}},
		},
		Data: map[string][]byte{agentzv1alpha1.OpenCodePasswordKey: []byte("agent-password")},
	}
	k8sClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(secret, agent).Build()
	return &Service{
		db: database{queries: &chatQueries{}},
		kube: kubeClients{
			client:   k8sClient,
			resolver: &resolver{targetOverride: target, cache: k8sClient},
		},
		agents: agentConnections{http: &http.Client{Transport: runtime.NewAgentTransport()}},
	}
}

// TestPromptAttribution makes the authenticated owner the message actor and
// keeps queue identity server-owned.
func TestPromptAttribution(t *testing.T) {
	forged := `{"text":"hello","metadata":{"agentz.dev/actor":"forged","agentz.dev/input-id":"forged","agentz.dev/unprocessed-steps":["forged"],"agentz.dev/workflow-run":"forged","agentz.dev/chat-url":"forged","client":"tui"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/session/ses_test/prompt", strings.NewReader(forged))
	auth := requestAuth{
		actorType: requestActorAPIKey,
		actorID:   "key_test",
		actorName: "Terminal key",
		userID:    "user_test",
		userName:  "Terminal user",
		chatsURL:  "https://agentz.test/sessions/",
	}
	route := &native.Match{ID: "session.prompt", Params: map[string]string{"sessionID": "ses_test"}}
	if err := attributeOpenCodePrompt(req, route, auth); err != nil {
		t.Fatal(err)
	}
	var body gatewayapi.SessionPromptJSONBody
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	metadata := *body.Metadata
	_, forgedInput := metadata[agentexec.InputKey]
	forgedQueue := forgedInput || metadata[agentexec.UnprocessedStepsKey] != nil || metadata[inputworkflow.RunMetadataKey] != nil
	linked := metadata[agentexec.ChatURLKey] == "https://agentz.test/sessions/ses_test"
	if forgedQueue || !linked || metadata["client"] != "tui" {
		t.Fatalf("metadata = %v", metadata)
	}
	want := gatewayapi.MessageActor{
		Version: gatewayapi.MessageActorVersion1,
		Type:    requestActorUser,
		Id:      "user_test",
		Name:    "Terminal user",
	}
	if actor := messageActor(t, metadata); actor != want {
		t.Fatalf("prompt actor = %+v", actor)
	}
}

func TestChatSkillScope(t *testing.T) {
	input := gatewayapi.ChatInputContent{
		Text:   "Use $workflow-creator",
		Skills: &[]string{"workflow-creator"},
	}
	if err := validateChatInput(input, false); err != nil {
		t.Fatal(err)
	}
	if err := validateChatInput(input, true); err == nil {
		t.Fatal("coding chat accepted a general-only skill")
	}
}

func TestChatInputViewDelayedDelivery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		row := chatInputRow(t, gatewaydb.ChatInputOriginUser)
		row.CreatedAt = time.Now().Add(-time.Hour)
		row.UpdatedAt = time.Now()
		view := func() gatewayapi.ChatInput {
			t.Helper()
			item, err := chatInputView(row)
			if err != nil {
				t.Fatal(err)
			}
			return item
		}
		if view().Error != "" {
			t.Fatal("time in the queue counted as a delivery delay")
		}
		time.Sleep(chatDeliveryTimeout)
		item := view()
		unexpected := !strings.Contains(item.Error, "Delivery is still unconfirmed") || item.State != gatewayapi.ChatInputStateSending ||
			item.MessageId == nil || *item.MessageId != row.MessageID || item.Revision != row.Revision
		if unexpected {
			t.Fatalf("delayed delivery = %+v", item)
		}
		row.Error = "Specific delivery problem"
		if view().Error != row.Error {
			t.Fatal("delay notice hid the original error")
		}
		row.State, row.Error = "delivered", ""
		if view().Error != "" {
			t.Fatal("delivery notice survived confirmation")
		}
	})
}

func TestChatInputRecoveryKeepsMessageID(t *testing.T) {
	agent := newReadinessUpstream(t)
	agent.lose.Store(true)
	service, q, _ := readinessService(t, agent, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	row := chatInputRow(t, gatewaydb.ChatInputOriginUser)
	row.Content = []byte(`{
 "text":"Use $review then $release",
 "skills":["review","release"],"unprocessed_steps":["batch.extract"],
 "attachments":[],"model":{"modelID":"test","providerID":"local"}
 }`)
	q.input = row
	_, err := service.admitChatInput(t.Context(), resourceAccess{namespace: testWorkspaceNS}, row, false)
	if err == nil {
		t.Fatal("a lost response was treated as confirmed admission")
	}
	if q.input.MessageID != "msg_test" || q.input.State != "sending" {
		t.Fatalf("lost admission changed the input: %+v", q.input)
	}
	restarted, queries, _ := readinessService(t, agent, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	restarted.kube.clientset = service.kube.clientset
	queries.input = q.input
	row, err = restarted.admitChatInput(t.Context(), resourceAccess{namespace: testWorkspaceNS}, queries.input, false)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != "delivered" || agent.sends.Load() != 1 {
		t.Fatalf("state = %s, sends = %d", row.State, agent.sends.Load())
	}
	var prompt gatewayapi.SessionPromptJSONRequestBody
	if err := json.Unmarshal([]byte(*agent.prompt.Load()), &prompt); err != nil {
		t.Fatal(err)
	}
	skills := []gatewayapi.OpencodePromptInputSkillAttachment{{Id: "review"}, {Id: "release"}}
	if prompt.Skills == nil || !slices.Equal(*prompt.Skills, skills) {
		t.Fatalf("lost native skills: %v", prompt.Skills)
	}
	metadata := *prompt.Metadata
	got := metadata[agentexec.UnprocessedStepsKey].([]any)
	if len(got) != 1 || got[0] != "batch.extract" {
		t.Fatalf("missing unprocessed attempts: %v", metadata)
	}
	if *prompt.Id != "msg_test" || metadata[agentexec.InputKey] != row.ID.String() {
		t.Fatalf("used id %s, metadata %v", *prompt.Id, metadata)
	}
	actor := messageActor(t, metadata)
	if actor.Id != "author" || actor.Type != requestActorUser {
		t.Fatalf("message actor = %+v", actor)
	}
}

func TestChatInputReplicasShareReceipt(t *testing.T) {
	agent := newReadinessUpstream(t)
	first, q, _ := readinessService(t, agent, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	second, _, _ := readinessService(t, agent, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	second.db.queries, second.kube.clientset = q, first.kube.clientset
	access := resourceAccess{namespace: testWorkspaceNS}
	// Both workers observed the same sending revision before either saved its receipt.
	input := chatInputRow(t, gatewaydb.ChatInputOriginUser)
	q.input = input
	if _, err := first.admitChatInput(t.Context(), access, input, false); err != nil {
		t.Fatal(err)
	}
	row, err := second.admitChatInput(t.Context(), access, input, false)
	if err != nil {
		t.Fatal(err)
	}
	saved := q.input.State == "delivered" && q.input.Revision == input.Revision+1
	if row.State == "delivered" || !saved || agent.sends.Load() != 1 {
		t.Fatalf("second receipt = %q, saved = %q revision %d, sends = %d", row.State, q.input.State, q.input.Revision, agent.sends.Load())
	}
	q.input.DispatchID++
	_, err = second.admitChatInput(t.Context(), access, input, false)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("different dispatch returned %v", err)
	}
}

// TestRejectedInputReleasesMessageID lets a retry use a new id only when the
// agent refused the original one.
func TestRejectedInputReleasesMessageID(t *testing.T) {
	agent := newReadinessUpstream(t)
	agent.reject.Store(true)
	service, q, _ := readinessService(t, agent, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	q.input = chatInputRow(t, gatewaydb.ChatInputOriginUser)
	row, err := service.admitChatInput(t.Context(), resourceAccess{namespace: testWorkspaceNS}, q.input, false)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != string(gatewayapi.ChatInputStateFailed) || row.MessageID != "" || row.Error == "" {
		t.Fatalf("rejected input = %+v", row)
	}
}

// TestWorkflowResultIsSynthetic delivers background results as AgentZ input.
func TestWorkflowResultIsSynthetic(t *testing.T) {
	result := deliverSynthetic(t, chatInputRow(t, gatewaydb.ChatInputOriginWorkflowResult))

	if !strings.Contains(result.Text, quietWorkflowReply) {
		t.Fatalf("workflow prompt missing the quiet reply %q", quietWorkflowReply)
	}
	if strings.Contains(result.Text, "NO_UPDATE") {
		t.Fatal("workflow prompt still requests the legacy marker")
	}
	if !strings.HasSuffix(result.Text, "Report ready") || *result.Delivery != "queue" {
		t.Fatalf("synthetic = %q via %v", result.Text, *result.Delivery)
	}
	actor := messageActor(t, *result.Metadata)
	if actor.Type != requestActorSystem || actor.Id != "workflow_result" {
		t.Fatalf("result actor = %+v", actor)
	}
}

func deliverSynthetic(t *testing.T, input gatewaydb.ChatInput) gatewayapi.SessionSyntheticJSONRequestBody {
	t.Helper()
	agent := newReadinessUpstream(t)
	service, q, _ := readinessService(t, agent, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	q.input = input
	row, err := service.admitChatInput(t.Context(), resourceAccess{namespace: testWorkspaceNS}, input, false)
	if err != nil {
		t.Fatal(err)
	}
	if agent.sends.Load() != 1 || agent.synthetic.Load() == nil || row.State != "delivered" {
		t.Fatalf("sends = %d, state = %s", agent.sends.Load(), row.State)
	}
	var result gatewayapi.SessionSyntheticJSONRequestBody
	if err := json.Unmarshal([]byte(*agent.synthetic.Load()), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func chatInputRow(t *testing.T, origin gatewaydb.ChatInputOrigin) gatewaydb.ChatInput {
	t.Helper()
	content, err := json.Marshal(gatewayapi.ChatInputContent{
		Text:        "Report ready",
		Attachments: []gatewayapi.ChatAttachment{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return gatewaydb.ChatInput{
		ID:          uuid.New(),
		AgentName:   readinessAgentName,
		AgentUid:    readinessAgentUID,
		WorkspaceID: testWorkspaceID,
		DispatchID:  1,
		SessionID:   "ses_test",
		AuthorID:    "author",
		AuthorName:  "Author",
		Content:     content,
		Delivery:    "queue",
		State:       string(gatewayapi.ChatInputStateSending),
		MessageID:   "msg_test",
		Origin:      origin,
	}
}

func messageActor(t *testing.T, metadata map[string]any) gatewayapi.MessageActor {
	t.Helper()
	raw, err := json.Marshal(metadata[agentexec.ActorKey])
	if err != nil {
		t.Fatal(err)
	}
	var actor gatewayapi.MessageActor
	if err := json.Unmarshal(raw, &actor); err != nil {
		t.Fatal(err)
	}
	return actor
}

type metadataQueries struct {
	gatewaydb.Querier
	stored  []gatewaydb.GatewayUpsertChatSessionParams
	request gatewaydb.GatewaySessionMetadataParams
}

// GatewayUpsertChatSession records the stored session.
func (q *metadataQueries) GatewayUpsertChatSession(_ context.Context, data gatewaydb.GatewayUpsertChatSessionParams) error {
	q.stored = append(q.stored, data)
	return nil
}

// GatewaySessionMetadata records the request and returns the first stored session.
func (q *metadataQueries) GatewaySessionMetadata(_ context.Context, arg gatewaydb.GatewaySessionMetadataParams) ([]gatewaydb.GatewaySessionMetadataRow, error) {
	q.request = arg
	session := q.stored[0]
	row := gatewaydb.GatewaySessionMetadataRow{
		SessionID:       session.SessionID,
		Title:           session.Title,
		SourceCreatedAt: session.SourceCreatedAt,
		SourceUpdatedAt: session.SourceUpdatedAt,
	}
	return []gatewaydb.GatewaySessionMetadataRow{row}, nil
}

func TestSessionGetAndUnchangedListReuseMetadata(t *testing.T) {
	q := new(metadataQueries)
	s := &Service{db: database{queries: q}}
	route := &native.Match{
		Method: http.MethodGet,
		ID:     "session.get",
		Params: map[string]string{"sessionID": "ses_one"},
	}
	target := &url.URL{Scheme: "http", Host: "agent.invalid"}
	check := func(body string) error {
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Request:    &http.Request{URL: target},
			Body:       io.NopCloser(strings.NewReader(body)),
		}
		err := s.openCodeModifyResponse(t.Context(), route, &nativeEndpoint{s: s, URL: *target}, requestAuth{}, "ws", "agent")(resp)
		if err == nil {
			got, readErr := io.ReadAll(resp.Body)
			if readErr != nil || string(got) != body {
				t.Fatalf("proxy response %s, %v", got, readErr)
			}
		}
		return err
	}
	if err := check(`{"data":{"id":"ses_one","title":"one"}}`); err != nil {
		t.Fatal(err)
	}
	if err := check(`{"data":{"id":"ses_other"}}`); err == nil {
		t.Fatal("mismatched session persisted")
	}
	route.ID = "session.list"
	route.Params = nil
	listed := `{"data":[{"id":"ses_one","title":"one"},{"id":"ses_one","title":"one"}]}`
	if err := check(listed); err != nil {
		t.Fatal(err)
	}
	scoped := q.request.WorkspaceID == "ws" && q.request.AgentName == "agent"
	if len(q.stored) != 1 || !scoped || !slices.Equal(q.request.SessionIds, []string{"ses_one"}) {
		t.Fatalf("stored %v, request %+v", q.stored, q.request)
	}
}

type pendingChats struct {
	gatewaydb.Querier
	pass    int
	started chan string
}

// GatewayChatInputTargets reports one Hosted workspace with pending input.
func (q *pendingChats) GatewayChatInputTargets(context.Context) ([]gatewaydb.GatewayChatInputTargetsRow, error) {
	return []gatewaydb.GatewayChatInputTargetsRow{{WorkspaceIds: []string{"ws"}}}, nil
}

// GatewayPendingChatInputs returns a slow input, and a fast one from the second pass.
func (q *pendingChats) GatewayPendingChatInputs(context.Context, gatewaydb.GatewayPendingChatInputsParams) ([]gatewaydb.GatewayPendingChatInputsRow, error) {
	q.pass++
	rows := []gatewaydb.GatewayPendingChatInputsRow{{
		SessionID: "slow",
		AgentName: "slow",
		Origin:    gatewaydb.ChatInputOriginWorkflowResult,
	}}
	if q.pass > 1 {
		rows = append(rows, gatewaydb.GatewayPendingChatInputsRow{
			SessionID: "fast",
			AgentName: "fast",
			Origin:    gatewaydb.ChatInputOriginWorkflowResult,
		})
	}
	return rows, nil
}

// GatewayGetAgentOwner reports the started delivery and blocks until cancellation.
func (q *pendingChats) GatewayGetAgentOwner(ctx context.Context, arg gatewaydb.GatewayGetAgentOwnerParams) (gatewaydb.AgentOwner, error) {
	q.started <- arg.AgentName
	<-ctx.Done()
	return gatewaydb.AgentOwner{}, ctx.Err()
}

func TestChatWorkerContinuesPastBusySession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		q := &pendingChats{started: make(chan string, 3)}
		s := &Service{
			db:   database{queries: q},
			chat: chatWorkers{inputWake: make(chan struct{}, 1)},
		}
		done := make(chan struct{})
		go func() { defer close(done); s.runChatInputs(ctx) }()
		for _, want := range []string{"slow", "fast"} {
			nudge(s.chat.inputWake)
			synctest.Wait()
			select {
			case got := <-q.started:
				if got != want {
					t.Fatalf("started %s, want %s", got, want)
				}
			default:
				t.Fatalf("%s blocked behind earlier delivery", want)
			}
		}
		cancel()
		<-done
		if len(q.started) != 0 {
			t.Fatal("overlapping delivery for a session")
		}
	})
}

type pendingTargets struct {
	*pendingChats
	mu      sync.Mutex
	targets []gatewaydb.GatewayChatInputTargetsRow
}

// GatewayChatInputTargets returns the current installations.
func (q *pendingTargets) GatewayChatInputTargets(context.Context) ([]gatewaydb.GatewayChatInputTargetsRow, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.targets), nil
}

// GatewayPendingChatInputs returns more queued results than one installation may deliver at once.
func (q *pendingTargets) GatewayPendingChatInputs(_ context.Context, args gatewaydb.GatewayPendingChatInputsParams) ([]gatewaydb.GatewayPendingChatInputsRow, error) {
	ws := args.WorkspaceIds[0]
	var rows []gatewaydb.GatewayPendingChatInputsRow
	for i := range 9 {
		rows = append(rows, gatewaydb.GatewayPendingChatInputsRow{
			WorkspaceID: ws,
			AgentName:   ws,
			SessionID:   string(rune('a' + i)),
			Origin:      gatewaydb.ChatInputOriginWorkflowResult,
			State:       "queued",
		})
	}
	return rows, nil
}

func TestChatWorkerIsolatesInstallations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		q := &pendingTargets{pendingChats: &pendingChats{started: make(chan string, 60)}}
		s := &Service{
			db:   database{queries: q},
			chat: chatWorkers{inputWake: make(chan struct{}, 1)},
		}
		go s.runChatInputs(ctx)
		for _, ws := range []string{"one", "two", "three", "four", "five"} {
			q.targets = append(q.targets, gatewaydb.GatewayChatInputTargetsRow{
				InstallationID: pgtype.UUID{Bytes: uuid.New(), Valid: true},
				WorkspaceIds:   []string{ws},
			})
			nudge(s.chat.inputWake)
			synctest.Wait()
			if len(q.started) == 0 {
				t.Fatalf("%s blocked by earlier installations", ws)
			}
			for len(q.started) > 0 {
				if got := <-q.started; got != ws {
					t.Fatalf("unexpected extra delivery to %s", got)
				}
			}
		}
		q.targets = append(q.targets, gatewaydb.GatewayChatInputTargetsRow{WorkspaceIds: []string{"hosted"}})
		nudge(s.chat.inputWake)
		synctest.Wait()
		if len(q.started) != 8 {
			t.Fatalf("only %d Hosted deliveries started with remote workers stalled", len(q.started))
		}
	})
}

func TestChatWorkerWakesAfterReconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		q := &pendingTargets{
			pendingChats: &pendingChats{started: make(chan string, 10)},
			targets: []gatewaydb.GatewayChatInputTargetsRow{{
				InstallationID: pgtype.UUID{Bytes: uuid.New(), Valid: true},
				WorkspaceIds:   []string{"offline"},
				Offline:        true,
			}},
		}
		s := &Service{
			db:   database{queries: q},
			chat: chatWorkers{inputWake: make(chan struct{}, 1)},
		}
		go s.runChatInputs(ctx)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if len(q.started) > 0 {
			t.Fatal("tried to deliver a workflow result offline")
		}
		q.mu.Lock()
		q.targets[0].Offline = false
		q.mu.Unlock()
		time.Sleep(time.Second)
		synctest.Wait()
		if len(q.started) != 8 {
			t.Fatalf("started %d deliveries after reconnect, want 8", len(q.started))
		}
	})
}

type pipedEvents struct{ body io.ReadCloser }

// RoundTrip answers with the piped event stream.
func (p pipedEvents) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: p.body}, nil
}

// TestOpenCodeEventsKeepIdleClientsConnected sends heartbeats, which OpenCode
// clients need to tell an idle stream from a stalled one.
func TestOpenCodeEventsKeepIdleClientsConnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		body, events := io.Pipe()
		s := &Service{
			agents: agentConnections{http: &http.Client{Transport: pipedEvents{body}}},
		}
		ctx, cancel := context.WithCancel(t.Context())
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/event", nil)
		response := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.streamOpenCodeEvents(
				response, request, &nativeEndpoint{s: s, URL: url.URL{Scheme: "http", Host: "agent"}},
				resourceAccess{}, "test",
			)
		}()
		if _, err := io.WriteString(events, "data: {\"type\":\"server.connected\"}\n\n"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(15 * time.Second)
		synctest.Wait()
		got := response.Body.String()
		if !strings.Contains(got, `data: {"type":"server.connected"}`) || !strings.HasSuffix(got, "\n\n: heartbeat\n\n") {
			t.Errorf("stream = %q, want the event and then a heartbeat", got)
		}
		cancel()
		<-done
	})
}

// TestOpenCodeEventsStopReaderOnReturn checks that the upstream reader exits
// with the stream, even while the request context stays live.
func TestOpenCodeEventsStopReaderOnReturn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		body, events := io.Pipe()
		s := &Service{
			agents: agentConnections{http: &http.Client{Transport: pipedEvents{body}}},
		}
		request := httptest.NewRequest(http.MethodGet, "/api/event", nil)
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.streamOpenCodeEvents(
				httptest.NewRecorder(), request, &nativeEndpoint{s: s, URL: url.URL{Scheme: "http", Host: "agent"}},
				resourceAccess{}, "test",
			)
		}()
		_, err := io.WriteString(events, "data: not json\n\ndata: {\"type\":\"server.connected\"}\n\n")
		if err != nil {
			t.Fatal(err)
		}
		<-done
	})
}
