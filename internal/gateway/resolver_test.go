package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"
	"k8s.io/utils/ptr"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
	listersv1alpha1 "github.com/accuknox/agentz/pkg/controller/listers/agentz/v1alpha1"
)

const (
	readinessAgentName = "agent"
	readinessSessionID = "ses_test"
)

type readinessProxyCase struct {
	name   string
	path   string
	agent  *agentzv1alpha1.Agent
	status int
	want   gatewayapi.AgentStatus
}

// agentStatusCase is an Agent's conditions, as type, status and reason, and
// what the API reports for them.
type agentStatusCase struct {
	conditions [3][2]string
	status     gatewayapi.AgentStatus
	since      bool
	stage      gatewayapi.AgentWakeStage
}

// readinessQueries stores one conversation, its mirrored busy status and its
// queued input.
type readinessQueries struct {
	sandboxQueries
	busy  bool
	input gatewaydb.ChatInput
}

func (q *readinessQueries) GatewayMarkChatSessionBusy(context.Context, gatewaydb.GatewayMarkChatSessionBusyParams) error {
	q.busy = true
	return nil
}

func (*readinessQueries) GatewayListAgentRelationships(context.Context, gatewaydb.GatewayListAgentRelationshipsParams) ([]gatewaydb.GatewayListAgentRelationshipsRow, error) {
	return []gatewaydb.GatewayListAgentRelationshipsRow{{AgentName: readinessAgentName, OwnerUserID: testUserID}}, nil
}

func (*readinessQueries) GatewayGetChatSession(context.Context, gatewaydb.GatewayGetChatSessionParams) (gatewaydb.ChatSession, error) {
	return readinessChat(), nil
}

func (*readinessQueries) GatewayChatRoot(context.Context, gatewaydb.GatewayChatRootParams) (gatewaydb.ChatSession, error) {
	return readinessChat(), nil
}

func (*readinessQueries) GatewayPendingChatCleanup(_ context.Context, cursor string) ([]gatewaydb.GatewayPendingChatCleanupRow, error) {
	if cursor != "" {
		return nil, nil
	}
	return []gatewaydb.GatewayPendingChatCleanupRow{{
		ChatSession:    readinessChat(),
		OrganizationID: testOrganizationID,
		Namespace:      testWorkspaceNS,
		AuthorID:       testUserID,
	}}, nil
}

func (q *readinessQueries) GatewayCreateChatInput(_ context.Context, arg gatewaydb.GatewayCreateChatInputParams) (gatewaydb.ChatInput, error) {
	q.input = gatewaydb.ChatInput{
		ID:             arg.ID,
		WorkspaceID:    arg.WorkspaceID,
		AgentName:      arg.AgentName,
		SessionID:      arg.SessionID,
		OrganizationID: arg.OrganizationID,
		AuthorID:       arg.AuthorID,
		AuthorName:     arg.AuthorName,
		Content:        arg.Content,
		Delivery:       arg.Delivery,
		State:          string(gatewayapi.ChatInputStateQueued),
		Revision:       1,
		Origin:         gatewaydb.ChatInputOriginUser,
	}
	return q.input, nil
}

func (q *readinessQueries) GatewayGetChatInput(context.Context, gatewaydb.GatewayGetChatInputParams) (gatewaydb.ChatInput, error) {
	return q.input, nil
}

func (q *readinessQueries) GatewayHeadChatInput(context.Context, gatewaydb.GatewayHeadChatInputParams) (gatewaydb.ChatInput, error) {
	return q.input, nil
}

func (q *readinessQueries) GatewayUpdateChatInput(_ context.Context, arg gatewaydb.GatewayUpdateChatInputParams) (gatewaydb.ChatInput, error) {
	q.input.State, q.input.MessageID, q.input.Error = arg.State, arg.MessageID, arg.Error
	q.input.Revision++
	return q.input, nil
}

func (*readinessQueries) GatewayChatInputsStopping(context.Context, gatewaydb.GatewayChatInputsStoppingParams) (bool, error) {
	return false, nil
}

func (*readinessQueries) GatewayNotifyChatInputs(context.Context, gatewaydb.GatewayNotifyChatInputsParams) error {
	return nil
}

func (*readinessQueries) GatewayTouchChatSessionParticipant(context.Context, gatewaydb.GatewayTouchChatSessionParticipantParams) error {
	return nil
}

// readinessLocks grants every advisory lock without a database.
type readinessLocks struct{}

func (readinessLocks) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (readinessLocks) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("unexpected query")
}

func (readinessLocks) QueryRow(context.Context, string, ...any) pgx.Row {
	return readinessUnlock{}
}

type readinessUnlock struct{}

func (readinessUnlock) Scan(dest ...any) error {
	*dest[0].(*bool) = true
	return nil
}

// readinessUpstream is a native Agent that accepts one prompt.
type readinessUpstream struct {
	*httptest.Server
	hits   atomic.Int32
	prompt atomic.Pointer[string]
	mu     sync.Mutex
	// statuses answers GET /session/status for each directory query.
	statuses map[string]string
}

func (u *readinessUpstream) setStatuses(directory, statuses string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.statuses[directory] = statuses
}

func newReadinessUpstream(t *testing.T) *readinessUpstream {
	t.Helper()
	upstream := &readinessUpstream{statuses: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /session/{id}", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"id":        r.PathValue("id"),
			"directory": "/home/agentz",
			"model":     map[string]string{"providerID": "conversation", "id": "model", "variant": "high"},
		})
	})
	mux.HandleFunc("GET /session/status", func(w http.ResponseWriter, r *http.Request) {
		upstream.mu.Lock()
		statuses, ok := upstream.statuses[r.URL.Query().Get("directory")]
		upstream.mu.Unlock()
		if !ok {
			statuses = "{}"
		}
		io.WriteString(w, statuses)
	})
	mux.HandleFunc("GET /permission", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "[]")
	})
	mux.HandleFunc("GET /question", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "[]")
	})
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "{}")
	})
	mux.HandleFunc("POST /session/{id}/prompt_async", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		upstream.prompt.Store(new(string(body)))
		w.WriteHeader(http.StatusNoContent)
	})
	upstream.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	return upstream
}

func readinessChat() gatewaydb.ChatSession {
	return gatewaydb.ChatSession{
		WorkspaceID: testWorkspaceID,
		AgentName:   readinessAgentName,
		SessionID:   readinessSessionID,
		Kind:        gatewaydb.ChatSessionKindChat,
	}
}

func readinessAgent(condition agentzv1alpha1.ConditionType) *agentzv1alpha1.Agent {
	return &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: readinessAgentName, Namespace: testWorkspaceNS},
		Status: agentzv1alpha1.AgentStatus{Conditions: []metav1.Condition{{
			Type:   condition.String(),
			Status: metav1.ConditionTrue,
		}}},
	}
}

// readinessService serves agent and routes its pod traffic to upstream.
func readinessService(t *testing.T, upstream *readinessUpstream, agent *agentzv1alpha1.Agent) (*Service, *readinessQueries, cache.Indexer) {
	t.Helper()
	agents := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{
		cache.NamespaceIndex: cache.MetaNamespaceIndexFunc,
	})
	if err := agents.Add(agent); err != nil {
		t.Fatal(err)
	}
	queries := &readinessQueries{sandboxQueries: sandboxQueries{
		permissions: []gatewaydb.GatewayResolvePermissionsRow{{
			Active:      true,
			WorkspaceID: pgtype.Text{String: testWorkspaceID, Valid: true},
			Resource: gatewaydb.NullPermissionResource{
				PermissionResource: gatewaydb.PermissionResourceAgent,
				Valid:              true,
			},
			Action: gatewaydb.NullPermissionAction{
				PermissionAction: gatewaydb.PermissionActionUseShared,
				Valid:            true,
			},
		}},
		workspace: gatewaydb.Workspace{
			ID:             testWorkspaceID,
			OrganizationID: testOrganizationID,
			Namespace:      testWorkspaceNS,
			State:          gatewaydb.WorkspaceStateReady,
			Type:           gatewaydb.WorkspaceTypeGeneral,
		},
	}}
	svc := sandboxTestService(t, queries)
	if err := svc.k8sClient.Create(t.Context(), agent.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	svc.agentHTTP = upstream.Client()
	svc.k8s = k8sfake.NewClientset(&coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: activityLeaseName, Namespace: testWorkspaceNS},
		Spec:       coordinationv1.LeaseSpec{RenewTime: &metav1.MicroTime{Time: time.Now().Add(-time.Hour)}},
	})
	svc.resolver = &resolver{
		targetOverride: upstream.URL,
		agents:         listersv1alpha1.NewAgentLister(agents),
	}
	return svc, queries, agents
}

func readinessUserContext(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, gatewayLockKey{}, gatewaydb.New(readinessLocks{}))
	return context.WithValue(ctx, authContextKey{}, requestAuth{
		claims: &gatewayClaims{
			UserID:         testUserID,
			OrganizationID: testOrganizationID,
			WorkspaceID:    testWorkspaceID,
		},
		userID:         testUserID,
		userName:       "Test User",
		actorID:        testUserID,
		actorName:      "Test User",
		actorType:      requestActorUser,
		workspaceID:    testWorkspaceID,
		organizationID: testOrganizationID,
	})
}

// TestAgentStatus reports a failed wake as DEGRADED, a wake's stage, and
// when each WAKING, PROGRESSING or DEGRADED status began.
func TestAgentStatus(t *testing.T) {
	cases := map[string]agentStatusCase{
		"ready": {
			conditions: [3][2]string{{"True", "DeploymentReady"}, {"False", "DeploymentReady"}, {"False", "DeploymentReady"}},
			status:     gatewayapi.AgentStatusREADY,
		},
		"asleep": {
			conditions: [3][2]string{{"False", "Asleep"}, {"False", "Asleep"}, {"False", "Asleep"}},
			status:     gatewayapi.AgentStatusSLEEPING,
		},
		"pulling the image": {
			conditions: [3][2]string{{"False", "Waking"}, {"True", "Loading"}, {"False", "Loading"}},
			status:     gatewayapi.AgentStatusWAKING,
			since:      true,
			stage:      gatewayapi.AgentWakeStageLOADING,
		},
		"wake failed": {
			conditions: [3][2]string{{"False", "Waking"}, {"False", "WakeFailed"}, {"True", "WakeFailed"}},
			status:     gatewayapi.AgentStatusDEGRADED,
			since:      true,
		},
		"rolling out": {
			conditions: [3][2]string{{"False", "DeploymentNotReady"}, {"True", "DeploymentUpdating"}, {"False", "DeploymentUpdating"}},
			status:     gatewayapi.AgentStatusPROGRESSING,
			since:      true,
		},
	}
	began := metav1.NewTime(time.Date(2026, 12, 5, 6, 0, 0, 0, time.UTC))
	conditionTypes := []agentzv1alpha1.ConditionType{
		agentzv1alpha1.ConditionTypeReady,
		agentzv1alpha1.ConditionTypeProgressing,
		agentzv1alpha1.ConditionTypeDegraded,
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			agt := &agentzv1alpha1.Agent{}
			for i, condition := range tc.conditions {
				agt.Status.Conditions = append(agt.Status.Conditions, metav1.Condition{
					Type:               conditionTypes[i].String(),
					Status:             metav1.ConditionStatus(condition[0]),
					Reason:             condition[1],
					LastTransitionTime: began,
				})
			}
			status, _ := agentStatus(agt)
			since, stage := agentStatusDetail(agt, status)
			if status != tc.status {
				t.Fatalf("status = %s, want %s", status, tc.status)
			}
			if (since != nil) != tc.since || since != nil && !since.Equal(began.Time) {
				t.Errorf("since = %v, want it %t at %s", since, tc.since, began)
			}
			if got := ptr.Deref(stage, ""); got != tc.stage {
				t.Errorf("wake stage = %q, want %q", got, tc.stage)
			}
		})
	}
}

// TestAgentTransportWaitsForRouting reaches an Agent whose Service refuses
// connections for a moment after the Agent turns ready.
func TestAgentTransportWaitsForRouting(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {})}
	t.Cleanup(func() { server.Close() })
	go func() {
		time.Sleep(200 * time.Millisecond)
		listener, err := net.Listen("tcp", addr)
		if err != nil {
			t.Error(err)
			return
		}
		server.Serve(listener)
	}()
	res, err := (&http.Client{Transport: agentTransport()}).Get("http://" + addr)
	if err != nil {
		t.Fatalf("request while routing converges: %v", err)
	}
	res.Body.Close()
}

// TestOpenCodeProxyAgentNotReady keeps reads and event streams from dialing a
// pod that is not ready, and tells the client why.
func TestOpenCodeProxyAgentNotReady(t *testing.T) {
	tests := []readinessProxyCase{
		{
			name:   "read from a starting Agent",
			path:   "/config",
			agent:  readinessAgent(agentzv1alpha1.ConditionTypeProgressing),
			status: http.StatusConflict,
			want:   gatewayapi.AgentStatusPROGRESSING,
		},
		{
			name:   "events from a degraded Agent",
			path:   "/event",
			agent:  readinessAgent(agentzv1alpha1.ConditionTypeDegraded),
			status: http.StatusConflict,
			want:   gatewayapi.AgentStatusDEGRADED,
		},
		{
			name:   "read from a sleeping Agent",
			path:   "/config",
			agent:  hibernatingAgent(agentzv1alpha1.ReasonAsleep),
			status: http.StatusConflict,
			want:   gatewayapi.AgentStatusSLEEPING,
		},
		{
			name:   "events from a waking Agent",
			path:   "/event",
			agent:  hibernatingAgent(agentzv1alpha1.ReasonWaking),
			status: http.StatusConflict,
			want:   gatewayapi.AgentStatusWAKING,
		},
		{
			name:   "read from a ready Agent",
			path:   "/config",
			agent:  readinessAgent(agentzv1alpha1.ConditionTypeReady),
			status: http.StatusOK,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := newReadinessUpstream(t)
			svc, _, _ := readinessService(t, upstream, tt.agent)
			router := chi.NewRouter()
			router.HandleFunc(opencodePrefix+"/{agentName}/*", svc.handleOpenCodeProxy)
			path := opencodePrefix + "/" + readinessAgentName + tt.path
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req = req.WithContext(context.WithValue(req.Context(), authContextKey{}, requestAuth{
				actorType:       requestActorSystem,
				userID:          testUserID,
				organizationID:  testOrganizationID,
				workspaceID:     testWorkspaceID,
				tenantNamespace: testWorkspaceNS,
			}))
			res := httptest.NewRecorder()
			router.ServeHTTP(res, req)
			if res.Code != tt.status {
				t.Fatalf("status = %d, want %d: %s", res.Code, tt.status, res.Body)
			}
			if tt.status == http.StatusOK {
				return
			}
			if upstream.hits.Load() != 0 {
				t.Fatal("gateway dialed an Agent that is not ready")
			}
			var body gatewayapi.Error
			if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body.Code != agentNotReadyCode || body.AgentStatus == nil || *body.AgentStatus != tt.want {
				t.Fatalf("error = %+v, want %s with %s", body, agentNotReadyCode, tt.want)
			}
		})
	}
}

// TestRepairChatsSkipsAgentNotReady leaves a restarting Agent alone without
// reporting the repair pass as failed.
func TestRepairChatsSkipsAgentNotReady(t *testing.T) {
	upstream := newReadinessUpstream(t)
	svc, _, _ := readinessService(t, upstream, readinessAgent(agentzv1alpha1.ConditionTypeProgressing))
	if _, err := svc.repairChats(t.Context(), ""); err != nil {
		t.Fatalf("repairChats() error = %v", err)
	}
	if upstream.hits.Load() != 0 {
		t.Fatal("chat repair dialed an Agent that is not ready")
	}
}

// TestChatInputQueuesUntilAgentReady accepts a prompt while the Agent restarts
// and delivers it once the Agent is ready.
func TestChatInputQueuesUntilAgentReady(t *testing.T) {
	upstream := newReadinessUpstream(t)
	svc, queries, agents := readinessService(t, upstream, readinessAgent(agentzv1alpha1.ConditionTypeProgressing))
	content := gatewayapi.ChatInputContent{Text: "hello while restarting"}
	content.Model = struct {
		ModelID    string `json:"modelID"`
		ProviderID string `json:"providerID"`
	}{ModelID: "chosen", ProviderID: "provider"}
	ctx := readinessUserContext(t.Context())
	submitChatInput(t, svc, ctx, content)

	if err := svc.deliverChatInput(ctx, queries.input); !agentNotReady(err) {
		t.Fatalf("deliverChatInput() error = %v, want agent not ready", err)
	}
	if upstream.hits.Load() != 0 || queries.input.State != string(gatewayapi.ChatInputStateQueued) {
		t.Fatalf("input %s was dispatched to an Agent that is not ready", queries.input.State)
	}

	if err := agents.Update(readinessAgent(agentzv1alpha1.ConditionTypeReady)); err != nil {
		t.Fatal(err)
	}
	if err := svc.deliverChatInput(ctx, queries.input); err != nil {
		t.Fatalf("deliverChatInput() error = %v", err)
	}
	prompt := upstream.prompt.Load()
	if prompt == nil || !strings.Contains(*prompt, "hello while restarting") {
		t.Fatal("the Agent did not receive the queued text")
	}
	if !strings.Contains(*prompt, `"model":{"modelID":"chosen","providerID":"provider"}`) {
		t.Fatalf("prompt = %s, want the chosen model", *prompt)
	}
	if queries.input.State != string(gatewayapi.ChatInputStateSending) {
		t.Fatalf("input state = %s, want %s", queries.input.State, gatewayapi.ChatInputStateSending)
	}
}
