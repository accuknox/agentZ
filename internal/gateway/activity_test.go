package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

var activityLeaseName = readinessAgentName + agentzv1alpha1.AgentActivityLeaseSuffix

type activityCall struct {
	name   string
	method string
	path   string
	wake   bool
}

// activityQueries reports the Agent's stored activity.
type activityQueries struct {
	*readinessQueries
	activity gatewaydb.GatewayAgentActivityRow
}

func (q *activityQueries) GatewayAgentActivity(context.Context, gatewaydb.GatewayAgentActivityParams) (gatewaydb.GatewayAgentActivityRow, error) {
	return q.activity, nil
}

// hibernatingAgent is asleep or waking, as reason says.
func hibernatingAgent(reason string) *agentzv1alpha1.Agent {
	agt := readinessAgent(agentzv1alpha1.ConditionTypeReady)
	agt.Status.Conditions = []metav1.Condition{
		{Type: agentzv1alpha1.ConditionTypeReady.String(), Status: metav1.ConditionFalse, Reason: reason},
		{Type: agentzv1alpha1.ConditionTypeProgressing.String(), Status: metav1.ConditionFalse, Reason: reason},
		{Type: agentzv1alpha1.ConditionTypeDegraded.String(), Status: metav1.ConditionFalse, Reason: reason},
	}
	return agt
}

// activityService serves agent from upstream.
func activityService(t *testing.T, upstream *readinessUpstream, agent *agentzv1alpha1.Agent) (*Service, *readinessQueries, cache.Indexer) {
	t.Helper()
	agents := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{
		cache.NamespaceIndex: cache.MetaNamespaceIndexFunc,
	})
	if err := agents.Add(agent); err != nil {
		t.Fatal(err)
	}
	svc, queries := readinessService(t, upstream, agents)
	return svc, queries, agents
}

func renewedAt(t *testing.T, svc *Service) time.Time {
	t.Helper()
	lease, err := svc.k8s.CoordinationV1().Leases(testWorkspaceNS).Get(t.Context(), activityLeaseName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return lease.Spec.RenewTime.Time
}

func woken(t *testing.T, svc *Service) bool {
	t.Helper()
	return time.Since(renewedAt(t, svc)) < time.Minute
}

func systemRequest(r *http.Request, workspaceType agentzv1alpha1.WorkspaceType) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), authContextKey{}, requestAuth{
		actorType:       requestActorSystem,
		userID:          testUserID,
		organizationID:  testOrganizationID,
		workspaceID:     testWorkspaceID,
		workspaceType:   workspaceType,
		tenantNamespace: testWorkspaceNS,
	}))
}

// TestUserCallsWakeAgent renews a sleeping Agent's Lease from user mutations
// while they still get 409, and leaves it alone for reads and streams.
func TestUserCallsWakeAgent(t *testing.T) {
	calls := []activityCall{
		{name: "OpenCode mutation", method: http.MethodPatch, path: opencodePrefix + "/agent/config", wake: true},
		{name: "terminal connect", method: http.MethodGet, path: opencodePrefix + "/agent/pty/pty_1/connect", wake: true},
		{name: "OpenCode read", method: http.MethodGet, path: opencodePrefix + "/agent/config"},
		{name: "event stream", method: http.MethodGet, path: opencodePrefix + "/agent/event"},
		{name: "filesystem write", method: http.MethodPut, path: "/fs/file", wake: true},
		{name: "filesystem read", method: http.MethodGet, path: "/fs/file"},
	}
	for _, call := range calls {
		t.Run(call.name, func(t *testing.T) {
			upstream := newReadinessUpstream(t)
			svc, _, _ := activityService(t, upstream, hibernatingAgent(agentzv1alpha1.ReasonAsleep))
			router := chi.NewRouter()
			router.HandleFunc(opencodePrefix+"/{agentName}/*", svc.handleOpenCodeProxy)
			router.HandleFunc("/fs/file", func(w http.ResponseWriter, r *http.Request) {
				svc.proxyFilesystem(w, r, readinessAgentName, "/file")
			})
			req := systemRequest(httptest.NewRequest(call.method, call.path, strings.NewReader("{}")), "")
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if res.Code != http.StatusConflict {
				t.Fatalf("status = %d, want %d: %s", res.Code, http.StatusConflict, res.Body)
			}
			if woken(t, svc) != call.wake {
				t.Fatalf("renewed the Lease = %t, want %t", !call.wake, call.wake)
			}
			if upstream.hits.Load() != 0 {
				t.Fatal("gateway dialed a sleeping Agent")
			}
		})
	}
}

// TestWakeAgentEndpoint wakes an Agent for whoever may use it.
func TestWakeAgentEndpoint(t *testing.T) {
	tests := []struct {
		name    string
		allowed bool
		status  int
	}{
		{name: "user of the Agent", allowed: true, status: http.StatusNoContent},
		{name: "user without access", status: http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, queries, _ := activityService(t, newReadinessUpstream(t), hibernatingAgent(agentzv1alpha1.ReasonAsleep))
			if !tt.allowed {
				queries.permissions = nil
			}
			req := httptest.NewRequestWithContext(readinessUserContext(t.Context()), http.MethodPost, "/", nil)
			res := httptest.NewRecorder()
			svc.WakeAgent(res, req, readinessAgentName)
			if res.Code != tt.status {
				t.Fatalf("status = %d, want %d: %s", res.Code, tt.status, res.Body)
			}
			if woken(t, svc) != tt.allowed {
				t.Fatalf("renewed the Lease = %t, want %t", !tt.allowed, tt.allowed)
			}
		})
	}
}

// TestWakeRenewsOnceAMinuteAndOnlyForward bounds Lease writes for busy users.
func TestWakeRenewsOnceAMinuteAndOnlyForward(t *testing.T) {
	svc, _, _ := activityService(t, newReadinessUpstream(t), hibernatingAgent(agentzv1alpha1.ReasonAsleep))
	clientset := svc.k8s.(*k8sfake.Clientset)
	updates := func() int {
		count := 0
		for _, action := range clientset.Actions() {
			if action.Matches("update", "leases") {
				count++
			}
		}
		return count
	}

	svc.wakeAgent(t.Context(), testWorkspaceNS, readinessAgentName)
	svc.wakeAgent(t.Context(), testWorkspaceNS, readinessAgentName)
	if updates() != 1 {
		t.Fatalf("Lease updates = %d, want 1 within a minute", updates())
	}

	wake := svc.wakes.agents[types.NamespacedName{Namespace: testWorkspaceNS, Name: readinessAgentName}]
	wake.renewed = wake.renewed.Add(-time.Minute)
	svc.wakeAgent(t.Context(), testWorkspaceNS, readinessAgentName)
	if updates() != 2 {
		t.Fatalf("Lease updates = %d, want 2 after a minute", updates())
	}

	lease, err := svc.k8s.CoordinationV1().Leases(testWorkspaceNS).Get(t.Context(), activityLeaseName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ahead := time.Now().Add(time.Hour)
	lease.Spec.RenewTime = &metav1.MicroTime{Time: ahead}
	if _, err := svc.k8s.CoordinationV1().Leases(testWorkspaceNS).Update(t.Context(), lease, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	wake.renewed = wake.renewed.Add(-time.Minute)
	svc.wakeAgent(t.Context(), testWorkspaceNS, readinessAgentName)
	if !renewedAt(t, svc).Equal(ahead) {
		t.Fatal("moved the Lease backward")
	}
}

// TestFailedWakeIsRetried fails the wake request when the Lease write fails,
// and lets the next call renew rather than wait out the minute.
func TestFailedWakeIsRetried(t *testing.T) {
	svc, _, _ := activityService(t, newReadinessUpstream(t), hibernatingAgent(agentzv1alpha1.ReasonAsleep))
	failed := false
	svc.k8s.(*k8sfake.Clientset).PrependReactor("update", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
		if failed {
			return false, nil, nil
		}
		failed = true
		return true, nil, errors.New("API server unavailable")
	})
	wake := func() int {
		req := httptest.NewRequestWithContext(readinessUserContext(t.Context()), http.MethodPost, "/", nil)
		res := httptest.NewRecorder()
		svc.WakeAgent(res, req, readinessAgentName)
		return res.Code
	}

	if status := wake(); status != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d for a failed renewal", status, http.StatusInternalServerError)
	}
	if status := wake(); status != http.StatusNoContent {
		t.Fatalf("status = %d, want %d on retry", status, http.StatusNoContent)
	}
	if !woken(t, svc) {
		t.Fatal("the retry did not renew the Lease")
	}
}

// frameConn replays client bytes.
type frameConn struct {
	net.Conn
	r io.Reader
}

func (c frameConn) Read(p []byte) (int, error) {
	return c.r.Read(p)
}

func clientFrame(opcode byte, payload []byte) []byte {
	frame := []byte{0x80 | opcode}
	switch {
	case len(payload) < 126:
		frame = append(frame, 0x80|byte(len(payload)))
	default:
		frame = append(frame, 0x80|126, byte(len(payload)>>8), byte(len(payload)))
	}
	frame = append(frame, 1, 2, 3, 4)
	return append(frame, payload...)
}

// TestTerminalInputWakesAgent counts typed input, not the browser's pongs.
func TestTerminalInputWakesAgent(t *testing.T) {
	stream := bytes.Join([][]byte{
		clientFrame(0x1, []byte("ls\n")),
		clientFrame(0xA, nil),
		clientFrame(0x2, bytes.Repeat([]byte{0x81}, 300)),
		clientFrame(0x9, []byte("ping")),
	}, nil)
	readers := map[string]func(io.Reader) io.Reader{
		"whole":       func(r io.Reader) io.Reader { return r },
		"byte a read": iotest.OneByteReader,
	}
	for name, reader := range readers {
		t.Run(name, func(t *testing.T) {
			wakes := 0
			conn := &ptyFrames{Conn: frameConn{r: reader(bytes.NewReader(stream))}, wake: func() { wakes++ }}
			forwarded, err := io.ReadAll(conn)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(forwarded, stream) {
				t.Fatal("terminal input was altered")
			}
			if wakes != 2 {
				t.Fatalf("wakes = %d, want 2 for two data frames", wakes)
			}
		})
	}
}

type activityCase struct {
	name          string
	agent         *agentzv1alpha1.Agent
	actor         requestActorType
	workspaceType agentzv1alpha1.WorkspaceType
	activity      gatewaydb.GatewayAgentActivityRow
	statuses      map[string]string
	status        int
	inFlight      bool
	dialed        bool
}

// TestAgentActivity reports queued prompts and turns the Agent says are
// running, and fails rather than guessing when the Agent cannot answer.
func TestAgentActivity(t *testing.T) {
	ready := readinessAgent(agentzv1alpha1.ConditionTypeReady)
	busy := `{"ses_test":{"type":"busy"}}`
	cases := []activityCase{
		{
			name:     "queued prompt",
			agent:    hibernatingAgent(agentzv1alpha1.ReasonAsleep),
			activity: gatewaydb.GatewayAgentActivityRow{PendingInputs: true},
			status:   http.StatusOK,
			inFlight: true,
		},
		{
			name:     "busy turn",
			agent:    ready,
			statuses: map[string]string{"": busy},
			status:   http.StatusOK,
			inFlight: true,
			dialed:   true,
		},
		{
			name:     "retrying turn",
			agent:    ready,
			statuses: map[string]string{"": `{"ses_test":{"type":"retry","attempt":1,"message":"rate limited","next":1}}`},
			status:   http.StatusOK,
			inFlight: true,
			dialed:   true,
		},
		{
			name:     "idle turn",
			agent:    ready,
			activity: gatewaydb.GatewayAgentActivityRow{BusyCheckouts: []string{}},
			statuses: map[string]string{"": `{"ses_test":{"type":"idle"}}`},
			status:   http.StatusOK,
			dialed:   true,
		},
		{
			name:          "busy checkout",
			agent:         ready,
			workspaceType: agentzv1alpha1.WorkspaceTypeCoding,
			activity:      gatewaydb.GatewayAgentActivityRow{BusyCheckouts: []string{"repo"}},
			statuses:      map[string]string{"/home/agentz/repo": busy},
			status:        http.StatusOK,
			inFlight:      true,
			dialed:        true,
		},
		{
			name:          "idle coding Agent",
			agent:         ready,
			workspaceType: agentzv1alpha1.WorkspaceTypeCoding,
			status:        http.StatusOK,
		},
		{
			name:   "Agent that cannot answer",
			agent:  readinessAgent(agentzv1alpha1.ConditionTypeProgressing),
			status: http.StatusConflict,
		},
		{
			name:   "user",
			agent:  ready,
			actor:  requestActorUser,
			status: http.StatusForbidden,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := newReadinessUpstream(t)
			for directory, statuses := range tc.statuses {
				upstream.setStatuses(directory, statuses)
			}
			svc, queries, _ := activityService(t, upstream, tc.agent)
			svc.queries = &activityQueries{readinessQueries: queries, activity: tc.activity}
			req := systemRequest(httptest.NewRequest(http.MethodGet, "/", nil), tc.workspaceType)
			if tc.actor != "" {
				auth, _ := requestAuthState(req.Context())
				auth.actorType = tc.actor
				req = req.WithContext(context.WithValue(req.Context(), authContextKey{}, auth))
			}
			res := httptest.NewRecorder()
			svc.GetAgentActivity(res, req, readinessAgentName)
			if res.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", res.Code, tc.status, res.Body)
			}
			if (upstream.hits.Load() != 0) != tc.dialed {
				t.Fatalf("dialed the Agent = %t, want %t", !tc.dialed, tc.dialed)
			}
			if tc.status != http.StatusOK {
				return
			}
			var body gatewayapi.AgentActivity
			if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body.InFlight != tc.inFlight {
				t.Fatalf("in flight = %t, want %t", body.InFlight, tc.inFlight)
			}
		})
	}
}

func submitChatInput(t *testing.T, svc *Service, ctx context.Context, text string) {
	t.Helper()
	body, err := json.Marshal(gatewayapi.ChatInputRequest{
		Id:       uuid.New(),
		Delivery: gatewayapi.ChatInputRequestDelivery(gatewayapi.ChatInputDeliverySteer),
		Content:  gatewayapi.ChatInputContent{Text: text},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", bytes.NewReader(body))
	res := httptest.NewRecorder()
	svc.SubmitChatInput(res, req, readinessAgentName, readinessSessionID)
	if res.Code != http.StatusAccepted {
		t.Fatalf("submit status = %d, want %d: %s", res.Code, http.StatusAccepted, res.Body)
	}
}

// codingQueries keeps the conversation in checkout repo, and reports the
// checkout busy once the mirror marks the conversation busy, as
// GatewayAgentActivity does after the queue confirms delivery.
type codingQueries struct {
	*readinessQueries
}

func (codingQueries) GatewayResolveCodingSession(context.Context, gatewaydb.GatewayResolveCodingSessionParams) (gatewaydb.GatewayResolveCodingSessionRow, error) {
	return gatewaydb.GatewayResolveCodingSessionRow{
		CodingWorktree: gatewaydb.CodingWorktree{Directory: "repo", Ready: true},
		CodingProject:  gatewaydb.CodingProject{ID: "project"},
	}, nil
}

func (q codingQueries) GatewayAgentActivity(context.Context, gatewaydb.GatewayAgentActivityParams) (gatewaydb.GatewayAgentActivityRow, error) {
	row := gatewaydb.GatewayAgentActivityRow{BusyCheckouts: []string{}}
	if q.busy {
		row.BusyCheckouts = append(row.BusyCheckouts, "repo")
	}
	return row, nil
}

// codingWorkspace moves the conversation into a Coding workspace's checkout.
func codingWorkspace(svc *Service, queries *readinessQueries) {
	queries.workspace.Type = gatewaydb.WorkspaceTypeCoding
	svc.queries = codingQueries{queries}
}

// TestPromptWakesSleepingAgent queues a prompt without a model to a sleeping
// Agent, wakes it, and delivers the prompt with the conversation's model once
// the Agent is ready. The queue worker retries a wake that admission lost.
func TestPromptWakesSleepingAgent(t *testing.T) {
	workspaces := map[string]func(*Service, *readinessQueries){
		"general": func(*Service, *readinessQueries) {},
		"coding":  codingWorkspace,
	}
	for name, workspace := range workspaces {
		t.Run(name, func(t *testing.T) {
			upstream := newReadinessUpstream(t)
			svc, queries, agents := activityService(t, upstream, hibernatingAgent(agentzv1alpha1.ReasonAsleep))
			workspace(svc, queries)
			ctx := readinessUserContext(t.Context())

			submitChatInput(t, svc, ctx, "hello while asleep")
			if !woken(t, svc) {
				t.Fatal("prompt admission did not wake the Agent")
			}

			clear(svc.wakes.agents)
			lease, err := svc.k8s.CoordinationV1().Leases(testWorkspaceNS).Get(t.Context(), activityLeaseName, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			lease.Spec.RenewTime = &metav1.MicroTime{Time: time.Now().Add(-time.Hour)}
			if _, err := svc.k8s.CoordinationV1().Leases(testWorkspaceNS).Update(t.Context(), lease, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			if err := svc.deliverChatInput(ctx, queries.input); !agentNotReady(err) {
				t.Fatalf("deliverChatInput() error = %v, want agent not ready", err)
			}
			if !woken(t, svc) {
				t.Fatal("the queue worker did not wake the Agent for a waiting prompt")
			}

			if err := agents.Update(readinessAgent(agentzv1alpha1.ConditionTypeReady)); err != nil {
				t.Fatal(err)
			}
			if err := svc.deliverChatInput(ctx, queries.input); err != nil {
				t.Fatalf("deliverChatInput() error = %v", err)
			}
			prompt := upstream.prompt.Load()
			if prompt == nil || !strings.Contains(*prompt, "hello while asleep") {
				t.Fatal("the Agent did not receive the queued text")
			}
			var body gatewayapi.SessionPromptAsyncJSONRequestBody
			if err := json.Unmarshal([]byte(*prompt), &body); err != nil {
				t.Fatal(err)
			}
			if body.Model == nil || *body.Model != (gatewayapi.OpencodePromptModel{ProviderID: "conversation", ModelID: "model"}) ||
				body.Variant == nil || *body.Variant != "high" {
				t.Fatalf("prompt model = %+v variant = %v, want the conversation's", body.Model, body.Variant)
			}
		})
	}
}

// TestDeliveredCodingPromptKeepsAgentAwake asks the Agent about the checkout
// of a turn the queue started, though nobody has read its status since.
func TestDeliveredCodingPromptKeepsAgentAwake(t *testing.T) {
	upstream := newReadinessUpstream(t)
	svc, queries, _ := activityService(t, upstream, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	codingWorkspace(svc, queries)
	ctx := readinessUserContext(t.Context())

	submitChatInput(t, svc, ctx, "hello")
	if err := svc.deliverChatInput(ctx, queries.input); err != nil {
		t.Fatalf("deliverChatInput() error = %v", err)
	}
	upstream.setStatuses("/home/agentz/repo", `{"ses_test":{"type":"busy"}}`)

	res := httptest.NewRecorder()
	svc.GetAgentActivity(res, systemRequest(httptest.NewRequest(http.MethodGet, "/", nil), agentzv1alpha1.WorkspaceTypeCoding), readinessAgentName)
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d: %s", res.Code, http.StatusOK, res.Body)
	}
	var body gatewayapi.AgentActivity
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if !body.InFlight {
		t.Fatal("the Agent could sleep mid-turn")
	}
}

// TestPromptAdmissionNeedsNoAgent queues a prompt even when the Agent's
// Service does not answer yet, as right after the Agent turns ready.
func TestPromptAdmissionNeedsNoAgent(t *testing.T) {
	upstream := newReadinessUpstream(t)
	svc, queries, _ := activityService(t, upstream, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	upstream.Close()
	ctx := readinessUserContext(t.Context())

	submitChatInput(t, svc, ctx, "hello during routing lag")
	if queries.input.State != string(gatewayapi.ChatInputStateQueued) {
		t.Fatalf("input state = %s, want %s", queries.input.State, gatewayapi.ChatInputStateQueued)
	}
	if err := svc.deliverChatInput(ctx, queries.input); err == nil {
		t.Fatal("deliverChatInput() reached an Agent that does not answer")
	}
	if queries.input.State != string(gatewayapi.ChatInputStateQueued) {
		t.Fatalf("input state = %s, want it still queued for the worker's retry", queries.input.State)
	}
}
