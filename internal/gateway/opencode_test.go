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
	"testing"
	"testing/synctest"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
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

// chatQueries records chat inputs persisted by the queue.
type chatQueries struct {
	gatewaydb.Querier
	saved       []gatewaydb.ChatInput
	unprocessed []string
}

// GatewayUnprocessedSteps returns the configured unprocessed step IDs.
func (q *chatQueries) GatewayUnprocessedSteps(context.Context, uuid.UUID) ([]string, error) {
	return q.unprocessed, nil
}

// GatewayGetChatSession reports that no chat session is stored.
func (q *chatQueries) GatewayGetChatSession(context.Context, gatewaydb.GatewayGetChatSessionParams) (gatewaydb.ChatSession, error) {
	return gatewaydb.ChatSession{}, pgx.ErrNoRows
}

// GatewayUpdateChatInput records the saved input and bumps its revision.
func (q *chatQueries) GatewayUpdateChatInput(_ context.Context, arg gatewaydb.GatewayUpdateChatInputParams) (gatewaydb.GatewayUpdateChatInputRow, error) {
	row := gatewaydb.ChatInput{
		ID:        arg.ID,
		Content:   arg.Content,
		Delivery:  arg.Delivery,
		Revision:  arg.Revision + 1,
		State:     arg.State,
		Error:     arg.Error,
		MessageID: arg.MessageID,
		Resume:    arg.Resume,
	}
	q.saved = append(q.saved, row)
	return gatewaydb.GatewayUpdateChatInputRow(row), nil
}

// GatewayNotifyChatInputs accepts notifications without a listener.
func (*chatQueries) GatewayNotifyChatInputs(context.Context, gatewaydb.GatewayNotifyChatInputsParams) error {
	return nil
}

// v2Agent behaves like an OpenCode v2 server: a repeated message id returns
// the first admission instead of adding a message. lose drops the next response
// after the server has already admitted the message.
type v2Agent struct {
	gatewayapi.ClientWithResponsesInterface
	messages  map[string]string
	prompts   []gatewayapi.SessionPromptJSONRequestBody
	synthetic []gatewayapi.SessionSyntheticJSONRequestBody
	status    int
	lose      bool
}

func (a *v2Agent) admit(id *string, text string) (*http.Response, error) {
	if a.status != 0 {
		return &http.Response{StatusCode: a.status}, nil
	}
	if _, ok := a.messages[*id]; !ok {
		a.messages[*id] = text
	}
	if a.lose {
		a.lose = false
		return nil, errors.New("connection reset")
	}
	return &http.Response{StatusCode: http.StatusOK}, nil
}

// SessionPromptWithResponse records and admits a prompt.
func (a *v2Agent) SessionPromptWithResponse(_ context.Context, _ string, _ gatewayapi.OpencodeSessionID, body gatewayapi.SessionPromptJSONRequestBody, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionPromptResp, error) {
	a.prompts = append(a.prompts, body)
	response, err := a.admit(body.Id, body.Text)
	if err != nil {
		return nil, err
	}
	return &gatewayapi.SessionPromptResp{HTTPResponse: response}, nil
}

// SessionSyntheticWithResponse records and admits a synthetic message.
func (a *v2Agent) SessionSyntheticWithResponse(_ context.Context, _ string, _ gatewayapi.OpencodeSessionID, body gatewayapi.SessionSyntheticJSONRequestBody, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionSyntheticResp, error) {
	a.synthetic = append(a.synthetic, body)
	response, err := a.admit(body.Id, body.Text)
	if err != nil {
		return nil, err
	}
	return &gatewayapi.SessionSyntheticResp{HTTPResponse: response}, nil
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
	scheme := runtime.NewScheme()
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
		Status: agentzv1alpha1.AgentStatus{Conditions: []metav1.Condition{{
			Type:   agentzv1alpha1.ConditionTypeReady.String(),
			Status: metav1.ConditionTrue,
		}}},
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
		agents: agentConnections{http: &http.Client{Transport: agentTransport()}},
	}
}

// TestPromptAttribution makes the authenticated owner the message actor and
// keeps queue identity server-owned.
func TestPromptAttribution(t *testing.T) {
	forged := `{"text":"hello","metadata":{"agentz.dev/actor":"forged","agentz.dev/input-id":"forged","agentz.dev/unprocessed-steps":["forged"],"agentz.dev/workflow-run":"forged","client":"tui"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/session/ses_test/prompt", strings.NewReader(forged))
	auth := requestAuth{
		actorType: requestActorAPIKey,
		actorID:   "key_test",
		actorName: "Terminal key",
		userID:    "user_test",
		userName:  "Terminal user",
	}
	route := &opencodeRouteMatch{ID: "session.prompt"}
	if err := attributeOpenCodePrompt(req, route, auth); err != nil {
		t.Fatal(err)
	}
	var body gatewayapi.SessionPromptJSONBody
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	metadata := *body.Metadata
	_, forgedInput := metadata[opencodeInputMetadataKey]
	forgedQueue := forgedInput || metadata[unprocessedStepsKey] != nil || metadata[inputworkflow.RunMetadataKey] != nil
	if forgedQueue || metadata["client"] != "tui" {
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
	input := gatewayapi.ChatInputContent{Text: "Use $workflow-creator", Skills: &[]string{"workflow-creator"}}
	if err := validateChatInput(input, false); err != nil {
		t.Fatal(err)
	}
	if err := validateChatInput(input, true); err == nil {
		t.Fatal("coding chat accepted a general-only skill")
	}
}

// TestChatInputRecoveryKeepsMessageID resends a lost admission under the same
// message id, so the agent holds one message attributed to its author.
func TestChatInputRecoveryKeepsMessageID(t *testing.T) {
	queries := &chatQueries{unprocessed: []string{"batch.extract"}}
	service := &Service{db: database{queries: queries}}
	agent := &v2Agent{messages: map[string]string{}, lose: true}
	row := chatInputRow(t, gatewaydb.ChatInputOriginUser)
	row.Content = []byte(`{
		"text":"Use $review then $release",
		"skills":["review","release"],
		"attachments":[],
		"model":{"modelID":"test","providerID":"local"}
	}`)
	spec, err := gatewayapi.GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	var content map[string]any
	if err := json.Unmarshal(row.Content, &content); err != nil {
		t.Fatal(err)
	}
	if err := spec.Components.Schemas["ChatInputContent"].Value.VisitJSON(content); err != nil {
		t.Fatalf("gateway rejected input with skills: %v", err)
	}

	row, err = service.admitChatInput(t.Context(), agent, row, true)
	if err == nil {
		t.Fatal("a lost response was treated as confirmed admission")
	}
	if row.MessageID != "msg_test" || row.State != string(gatewayapi.ChatInputStateSending) {
		t.Fatalf("lost admission changed the input: %+v", row)
	}
	row, err = service.admitChatInput(t.Context(), agent, row, true)
	if err != nil {
		t.Fatal(err)
	}

	if row.State != string(gatewayapi.ChatInputStateDelivered) || len(agent.messages) != 1 {
		t.Fatalf("state = %s, messages = %v", row.State, agent.messages)
	}
	for _, prompt := range agent.prompts {
		if prompt.Skills == nil || !slices.Equal(*prompt.Skills, []gatewayapi.OpencodePromptInputSkillAttachment{{Id: "review"}, {Id: "release"}}) {
			t.Fatalf("resend lost native skills: %v", prompt.Skills)
		}
		metadata := *prompt.Metadata
		if !slices.Equal(metadata[unprocessedStepsKey].([]string), queries.unprocessed) {
			t.Fatalf("missing unprocessed attempts: %v", metadata)
		}
		if *prompt.Id != "msg_test" || metadata[opencodeInputMetadataKey] != row.ID.String() {
			t.Fatalf("resend used id %s, metadata %v", *prompt.Id, metadata)
		}
		actor := messageActor(t, metadata)
		if actor.Id != "author" || actor.Type != requestActorUser {
			t.Fatalf("message actor = %+v", actor)
		}
	}
}

// TestRejectedInputReleasesMessageID lets a retry use a new id only when the
// agent refused the original one.
func TestRejectedInputReleasesMessageID(t *testing.T) {
	service := &Service{db: database{queries: &chatQueries{}}}
	agent := &v2Agent{messages: map[string]string{}, status: http.StatusBadRequest}
	row, err := service.admitChatInput(t.Context(), agent, chatInputRow(t, gatewaydb.ChatInputOriginUser), true)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != string(gatewayapi.ChatInputStateFailed) || row.MessageID != "" || row.Error == "" {
		t.Fatalf("rejected input = %+v", row)
	}
}

// TestWorkflowResultIsSynthetic delivers background results as AgentZ input.
func TestWorkflowResultIsSynthetic(t *testing.T) {
	service := &Service{db: database{queries: &chatQueries{}}}
	agent := &v2Agent{messages: map[string]string{}}
	row := chatInputRow(t, gatewaydb.ChatInputOriginWorkflowResult)
	row, err := service.admitChatInput(t.Context(), agent, row, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(agent.prompts) != 0 || len(agent.synthetic) != 1 || row.State != string(gatewayapi.ChatInputStateDelivered) {
		t.Fatalf("prompts = %d, synthetic = %d, state = %s", len(agent.prompts), len(agent.synthetic), row.State)
	}
	result := agent.synthetic[0]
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
		ID:         uuid.New(),
		AgentName:  "coder",
		SessionID:  "ses_test",
		AuthorID:   "author",
		AuthorName: "Author",
		Content:    content,
		Delivery:   "queue",
		State:      string(gatewayapi.ChatInputStateSending),
		MessageID:  "msg_test",
		Origin:     origin,
	}
}

func messageActor(t *testing.T, metadata map[string]any) gatewayapi.MessageActor {
	t.Helper()
	raw, err := json.Marshal(metadata[opencodeActorMetadataKey])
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
	route := &opencodeRouteMatch{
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
		err := s.openCodeModifyResponse(t.Context(), route, target, requestAuth{}, "ws", "agent")(resp)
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

// GatewayPendingChatInputs returns a slow input, and a fast one from the second pass.
func (q *pendingChats) GatewayPendingChatInputs(context.Context, gatewaydb.GatewayPendingChatInputsParams) ([]gatewaydb.ChatInput, error) {
	q.pass++
	rows := []gatewaydb.ChatInput{{
		SessionID: "slow",
		AgentName: "slow",
		Origin:    gatewaydb.ChatInputOriginWorkflowResult,
	}}
	if q.pass > 1 {
		rows = append(rows, gatewaydb.ChatInput{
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

type pipedEvents struct{ body io.ReadCloser }

func (p pipedEvents) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: p.body}, nil
}

// TestOpenCodeEventsKeepIdleClientsConnected sends heartbeats, which OpenCode
// clients need to tell an idle stream from a stalled one.
func TestOpenCodeEventsKeepIdleClientsConnected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		body, events := io.Pipe()
		s := &Service{agents: agentConnections{http: &http.Client{Transport: pipedEvents{body}}}}
		ctx, cancel := context.WithCancel(t.Context())
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/event", nil)
		response := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.streamOpenCodeEvents(response, request, &url.URL{Scheme: "http", Host: "agent"}, resourceAccess{}, "test")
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
		s := &Service{agents: agentConnections{http: &http.Client{Transport: pipedEvents{body}}}}
		request := httptest.NewRequest(http.MethodGet, "/api/event", nil)
		done := make(chan struct{})
		go func() {
			defer close(done)
			s.streamOpenCodeEvents(httptest.NewRecorder(), request, &url.URL{Scheme: "http", Host: "agent"}, resourceAccess{}, "test")
		}()
		if _, err := io.WriteString(events, "data: not json\n\ndata: {\"type\":\"server.connected\"}\n\n"); err != nil {
			t.Fatal(err)
		}
		<-done
	})
}
