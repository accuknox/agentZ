package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	readinessAgentName = "agent"
	readinessSessionID = "ses_test"
	readinessAgentUID  = "agent-uid"
)

// agentStatusCase is an Agent's Ready, Progressing and Degraded conditions,
// as status and reason, and what the API reports for them.
type agentStatusCase struct {
	conditions [3][2]string
	status     gatewayapi.AgentStatus
	since      bool
	stage      gatewayapi.AgentWakeStage
}

type readinessProxyCase struct {
	path  string
	agent *agentzv1alpha1.Agent
}

// readinessQueries stores one conversation in checkout repo, its mirrored busy
// status and its queued input.
type readinessQueries struct {
	sandboxQueries
	busy         bool
	input        gatewaydb.ChatInput
	pendingTitle pgtype.Text
	deleting     bool
	cleaned      bool
	orphaned     bool
}

// GatewayRenameChatSession records the title awaiting the Agent.
func (q *readinessQueries) GatewayRenameChatSession(_ context.Context, arg gatewaydb.GatewayRenameChatSessionParams) (int64, error) {
	q.pendingTitle = pgtype.Text{String: arg.Title, Valid: true}
	return 1, nil
}

// GatewayMarkChatDeleting marks the conversation for cleanup.
func (q *readinessQueries) GatewayMarkChatDeleting(context.Context, gatewaydb.GatewayMarkChatDeletingParams) (gatewaydb.GatewayMarkChatDeletingRow, error) {
	q.deleting = true
	return gatewaydb.GatewayMarkChatDeletingRow{}, nil
}

// GatewayDeleteChatSession accepts the deletion.
func (*readinessQueries) GatewayDeleteChatSession(context.Context, gatewaydb.GatewayDeleteChatSessionParams) error {
	return nil
}

// GatewayFinishChatCleanup records that cleanup finished.
func (q *readinessQueries) GatewayFinishChatCleanup(context.Context, gatewaydb.GatewayFinishChatCleanupParams) error {
	q.cleaned = true
	return nil
}

// GatewaySettleChatTitle clears the pending title the Agent received.
func (q *readinessQueries) GatewaySettleChatTitle(_ context.Context, arg gatewaydb.GatewaySettleChatTitleParams) error {
	if q.pendingTitle == arg.Title {
		q.pendingTitle = pgtype.Text{}
	}
	return nil
}

// GatewayMarkChatSessionBusy records the mirrored busy status.
func (q *readinessQueries) GatewayMarkChatSessionBusy(context.Context, gatewaydb.GatewayMarkChatSessionBusyParams) error {
	q.busy = true
	return nil
}

// GatewayListAgentRelationships reports the fixture user as the Agent's owner.
func (*readinessQueries) GatewayListAgentRelationships(context.Context, gatewaydb.GatewayListAgentRelationshipsParams) ([]gatewaydb.GatewayListAgentRelationshipsRow, error) {
	owner := gatewaydb.GatewayListAgentRelationshipsRow{
		AgentName:   readinessAgentName,
		OwnerUserID: testUserID,
	}
	return []gatewaydb.GatewayListAgentRelationshipsRow{owner}, nil
}

// GatewayGetChatSession returns the conversation with its pending title.
func (q *readinessQueries) GatewayGetChatSession(context.Context, gatewaydb.GatewayGetChatSessionParams) (gatewaydb.ChatSession, error) {
	chat := readinessChat()
	chat.PendingTitle = q.pendingTitle
	return chat, nil
}

// GatewayChatRoot returns the conversation as its own root.
func (*readinessQueries) GatewayChatRoot(context.Context, gatewaydb.GatewayChatRootParams) (gatewaydb.ChatSession, error) {
	return readinessChat(), nil
}

// GatewayResolveCodingSession places the conversation in the ready checkout.
func (*readinessQueries) GatewayResolveCodingSession(context.Context, gatewaydb.GatewayResolveCodingSessionParams) (gatewaydb.GatewayResolveCodingSessionRow, error) {
	return gatewaydb.GatewayResolveCodingSessionRow{
		CodingWorktree: gatewaydb.CodingWorktree{Directory: "repo", Ready: true},
		CodingProject:  gatewaydb.CodingProject{ID: "project"},
	}, nil
}

// GatewayPendingChatCleanup returns the conversation until its cleanup finishes.
func (q *readinessQueries) GatewayPendingChatCleanup(_ context.Context, cursor gatewaydb.GatewayPendingChatCleanupParams) ([]gatewaydb.GatewayPendingChatCleanupRow, error) {
	if cursor.SessionID != "" || q.cleaned {
		return nil, nil
	}
	chat := readinessChat()
	chat.PendingTitle = q.pendingTitle
	chat.Deleting = q.deleting
	row := gatewaydb.GatewayPendingChatCleanupRow{
		ChatSession:    chat,
		OrganizationID: testOrganizationID,
		Namespace:      testWorkspaceNS,
		AuthorID:       testUserID,
		Pending:        true,
	}
	if !q.orphaned {
		return []gatewaydb.GatewayPendingChatCleanupRow{row}, nil
	}
	orphan := row
	orphan.ChatSession.AgentName = "missing"
	orphan.ChatSession.PendingTitle = pgtype.Text{String: "Lost", Valid: true}
	return []gatewaydb.GatewayPendingChatCleanupRow{orphan, row}, nil
}

// GatewayCreateChatInput stores the queued input.
func (q *readinessQueries) GatewayCreateChatInput(_ context.Context, arg gatewaydb.GatewayCreateChatInputParams) (gatewaydb.ChatInput, error) {
	q.input = gatewaydb.ChatInput{
		ID:             arg.ID,
		WorkspaceID:    arg.WorkspaceID,
		AgentName:      arg.AgentName,
		SessionID:      arg.SessionID,
		OrganizationID: arg.OrganizationID,
		AuthorID:       arg.AuthorID,
		AuthorName:     arg.AuthorName,
		AgentUid:       readinessAgentUID,
		Generation:     arg.Generation,
		Directory:      arg.Directory,
		Content:        arg.Content,
		Delivery:       arg.Delivery,
		State:          string(gatewayapi.ChatInputStateQueued),
		Revision:       1,
		Origin:         gatewaydb.ChatInputOriginUser,
	}
	return q.input, nil
}

// GatewayGetChatInput returns the stored input.
func (q *readinessQueries) GatewayGetChatInput(context.Context, gatewaydb.GatewayGetChatInputParams) (gatewaydb.ChatInput, error) {
	return q.input, nil
}

// GatewayHeadChatInput returns the stored input as the queue head.
func (q *readinessQueries) GatewayHeadChatInput(context.Context, gatewaydb.GatewayHeadChatInputParams) (gatewaydb.ChatInput, error) {
	return q.input, nil
}

// GatewayUnprocessedSteps reports no pending steps.
func (*readinessQueries) GatewayUnprocessedSteps(context.Context, uuid.UUID) ([]string, error) {
	return nil, nil
}

// GatewayUpdateChatInput applies a delivery transition to the stored input.
func (q *readinessQueries) GatewayUpdateChatInput(_ context.Context, arg gatewaydb.GatewayUpdateChatInputParams) (gatewaydb.GatewayUpdateChatInputRow, error) {
	if q.input.ID != arg.ID || q.input.Revision != arg.Revision {
		return gatewaydb.GatewayUpdateChatInputRow{}, pgx.ErrNoRows
	}
	if arg.State == "sending" {
		q.input.DispatchID++
		q.busy = true
	}
	q.input.Content = arg.Content
	q.input.State = arg.State
	q.input.MessageID = arg.MessageID
	q.input.Error = arg.Error
	q.input.Revision++
	return gatewaydb.GatewayUpdateChatInputRow(q.input), nil
}

// GatewayChatInputsStopping reports that no input is stopping.
func (*readinessQueries) GatewayChatInputsStopping(context.Context, gatewaydb.GatewayChatInputsStoppingParams) (bool, error) {
	return false, nil
}

// GatewayNotifyChatInputs accepts the notification.
func (*readinessQueries) GatewayNotifyChatInputs(context.Context, gatewaydb.GatewayNotifyChatInputsParams) error {
	return nil
}

// GatewayTouchChatSessionParticipant accepts the participant update.
func (*readinessQueries) GatewayTouchChatSessionParticipant(context.Context, gatewaydb.GatewayTouchChatSessionParticipantParams) error {
	return nil
}

// readinessLocks grants every advisory lock without a database.
type readinessLocks struct{}

// Exec accepts every statement.
func (readinessLocks) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

// Query returns no rows.
func (readinessLocks) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return emptyRows{}, nil
}

type emptyRows struct{ pgx.Rows }

// Close releases nothing.
func (emptyRows) Close() {}

// Err reports no error.
func (emptyRows) Err() error { return nil }

// Next reports the end of the rows.
func (emptyRows) Next() bool { return false }

// QueryRow answers a lock attempt.
func (readinessLocks) QueryRow(context.Context, string, ...any) pgx.Row {
	return readinessUnlock{}
}

type readinessUnlock struct{}

// Scan reports the lock as acquired.
func (readinessUnlock) Scan(dest ...any) error {
	*dest[0].(*bool) = true
	return nil
}

// readinessUpstream is a native Agent that records the prompt, titles and
// project removal it receives.
type readinessUpstream struct {
	*httptest.Server
	hits           atomic.Int32
	prompt         atomic.Pointer[string]
	synthetic      atomic.Pointer[string]
	sends          atomic.Int32
	reject         atomic.Bool
	lose           atomic.Bool
	projectRemoved atomic.Bool
	removed        atomic.Pointer[string]
	mu             sync.Mutex
	titles         []string
	// active answers GET /api/session/active with the sessions it maps.
	active string
	// browser answers the gateway's GET /activity.
	browser string
}

func (u *readinessUpstream) setBrowser(activity string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.browser = activity
}

func (u *readinessUpstream) setActive(sessions string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.active = sessions
}

func (u *readinessUpstream) renames() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Clone(u.titles)
}

func newReadinessUpstream(t *testing.T) *readinessUpstream {
	t.Helper()
	upstream := &readinessUpstream{active: "{}"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/session/{id}", func(w http.ResponseWriter, r *http.Request) {
		session := map[string]any{
			"id":       r.PathValue("id"),
			"location": map[string]string{"directory": "/home/agentz"},
		}
		json.NewEncoder(w).Encode(map[string]any{"data": session})
	})
	mux.HandleFunc("GET /api/session/active", func(w http.ResponseWriter, _ *http.Request) {
		upstream.mu.Lock()
		active := upstream.active
		upstream.mu.Unlock()
		io.WriteString(w, `{"data":`+active+`}`)
	})
	mux.HandleFunc("GET /activity", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer browser-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		upstream.mu.Lock()
		defer upstream.mu.Unlock()
		io.WriteString(w, upstream.browser)
	})
	static := map[string]string{
		"GET /api/session/{id}/permission": `{"data":[]}`,
		"GET /api/session/{id}/form":       `{"data":[]}`,
		"GET /api/experimental/job":        `{"data":[]}`,
		"GET /api/info":                    `{"pid":1,"urls":[],"version":"test","paths":{"tmp":"/tmp"}}`,
	}
	for pattern, body := range static {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, body)
		})
	}
	for _, pattern := range []string{"POST /api/session/{id}/model", "DELETE /api/debug/location"} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
	}
	mux.HandleFunc("POST /api/session/{id}/interrupt", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"data":{"interrupted":false}}`)
	})
	mux.HandleFunc("GET /api/session", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"data":[]}`)
	})
	mux.HandleFunc("DELETE /api/session/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("DELETE /entry", func(w http.ResponseWriter, r *http.Request) {
		upstream.removed.Store(new(r.URL.Query().Get("path")))
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("DELETE /project", func(w http.ResponseWriter, _ *http.Request) {
		upstream.projectRemoved.Store(true)
		io.WriteString(w, "{}")
	})
	mux.HandleFunc("PATCH /api/session/{id}", func(w http.ResponseWriter, r *http.Request) {
		var body gatewayapi.SessionUpdateJSONRequestBody
		json.NewDecoder(r.Body).Decode(&body)
		upstream.mu.Lock()
		upstream.titles = append(upstream.titles, *body.Title)
		upstream.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /api/session/{id}/message/{message}", func(w http.ResponseWriter, r *http.Request) {
		body := upstream.prompt.Load()
		if body == nil {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, "{}")
			return
		}
		var message map[string]any
		json.Unmarshal([]byte(*body), &message)
		message["type"] = "user"
		json.NewEncoder(w).Encode(map[string]any{"data": message})
	})
	mux.HandleFunc("GET /api/session/{id}/inbox", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{"data":[]}`) })
	endpoints := map[string]*atomic.Pointer[string]{
		"prompt":    &upstream.prompt,
		"synthetic": &upstream.synthetic,
	}
	for path, store := range endpoints {
		mux.HandleFunc("POST /api/session/{id}/"+path, func(w http.ResponseWriter, r *http.Request) {
			upstream.sends.Add(1)
			if upstream.reject.Load() {
				w.WriteHeader(http.StatusBadRequest)
				io.WriteString(w, "{}")
				return
			}
			body, _ := io.ReadAll(r.Body)
			store.Store(new(string(body)))
			if upstream.lose.Load() {
				panic(http.ErrAbortHandler)
			}
			var request gatewayapi.SessionPromptJSONRequestBody
			json.Unmarshal(body, &request)
			receipt := map[string]any{
				"id":        request.Id,
				"sessionID": r.PathValue("id"),
				"payload":   json.RawMessage(body),
			}
			json.NewEncoder(w).Encode(map[string]any{"data": receipt})
		})
	}
	upstream.Server = httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		mux.ServeHTTP(w, r)
	}))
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
		ObjectMeta: metav1.ObjectMeta{
			Name:      readinessAgentName,
			Namespace: testWorkspaceNS,
			UID:       readinessAgentUID,
		},
		Status: agentzv1alpha1.AgentStatus{
			Conditions: []metav1.Condition{{
				Type:   condition.String(),
				Status: metav1.ConditionTrue,
			}},
		},
	}
}

// hibernatingAgent is asleep or waking, as reason says.
func hibernatingAgent(reason string) *agentzv1alpha1.Agent {
	agt := readinessAgent(agentzv1alpha1.ConditionTypeReady)
	agt.Status.Conditions[0].Status = metav1.ConditionFalse
	agt.Status.Conditions[0].Reason = reason
	return agt
}

// readinessService serves agent with its OpenCode credential, routes its pod
// traffic to upstream and keeps its activity Lease an hour old.
func readinessService(t *testing.T, upstream *readinessUpstream, agent *agentzv1alpha1.Agent) (*Service, *readinessQueries, agentStore) {
	t.Helper()
	queries := &readinessQueries{
		sandboxQueries: sandboxQueries{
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
		},
	}
	svc := sandboxTestService(t, queries)
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      readinessAgentName + agentzv1alpha1.OpenCodeSecretSuffix,
			Namespace: testWorkspaceNS,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
				Kind:       "Agent",
				Name:       readinessAgentName,
				UID:        readinessAgentUID,
				Controller: new(true),
			}},
		},
		Data: map[string][]byte{agentzv1alpha1.OpenCodePasswordKey: []byte("agent-password")},
	}
	for _, object := range []ctrlclient.Object{agent.DeepCopy(), secret} {
		if err := svc.kube.client.Create(t.Context(), object); err != nil {
			t.Fatal(err)
		}
	}
	svc.agents.http = upstream.Client()
	renewed := &metav1.MicroTime{Time: time.Now().Add(-time.Hour)}
	svc.kube.clientset = k8sfake.NewClientset(&coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: activityLeaseName, Namespace: testWorkspaceNS},
		Spec:       coordinationv1.LeaseSpec{RenewTime: renewed},
	})
	svc.kube.resolver = &resolver{
		targetOverride: strings.TrimPrefix(upstream.URL, "http://"),
		cache:          svc.kube.client,
	}
	svc.streams.resetAuthority(t.Context())
	return svc, queries, agentStore{svc.kube.client}
}

// agentStore replaces the Agent a test service reads.
type agentStore struct{ client ctrlclient.Client }

// Update replaces the stored Agent with agent.
func (s agentStore) Update(agent *agentzv1alpha1.Agent) error {
	current := &agentzv1alpha1.Agent{}
	err := s.client.Get(context.Background(), ctrlclient.ObjectKeyFromObject(agent), current)
	if err != nil {
		return err
	}
	agent = agent.DeepCopy()
	agent.ResourceVersion = current.ResourceVersion
	return s.client.Update(context.Background(), agent)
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

// callAgent sends a system call through the OpenCode or filesystem proxy.
func callAgent(svc *Service, method, path string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.HandleFunc(opencodePrefix+"/{agentName}/*", svc.handleOpenCodeProxy)
	router.HandleFunc("/fs/file", func(w http.ResponseWriter, r *http.Request) {
		operation := pb.AgentFileOperation_AGENT_FILE_OPERATION_READ_TEXT
		if r.Method != http.MethodGet {
			operation = pb.AgentFileOperation_AGENT_FILE_OPERATION_WRITE_TEXT
		}
		svc.serveAgentFile(w, r, readinessAgentName, operation)
	})
	res := httptest.NewRecorder()
	req := systemRequest(httptest.NewRequest(method, path, strings.NewReader("{}")), "")
	auth, _ := requestAuthState(req.Context())
	auth.authority = svc.streams.authority.Load()
	router.ServeHTTP(res, req.WithContext(context.WithValue(req.Context(), authContextKey{}, auth)))
	return res
}

func TestAgentStatus(t *testing.T) {
	cases := map[string]agentStatusCase{
		"asleep": {
			conditions: [3][2]string{{"False", "Asleep"}, {"False", "Asleep"}, {"False", "Asleep"}},
			status:     gatewayapi.SLEEPING,
		},
		"pulling the image": {
			conditions: [3][2]string{{"False", "Waking"}, {"True", "Loading"}, {"False", "Loading"}},
			status:     gatewayapi.WAKING,
			since:      true,
			stage:      gatewayapi.AgentWakeStageLOADING,
		},
		"wake failed": {
			conditions: [3][2]string{{"False", "Waking"}, {"False", "WakeFailed"}, {"True", "WakeFailed"}},
			status:     gatewayapi.DEGRADED,
			since:      true,
		},
		"rolling out": {
			conditions: [3][2]string{{"False", "DeploymentNotReady"}, {"True", "DeploymentUpdating"}, {"False", "DeploymentUpdating"}},
			status:     gatewayapi.PROGRESSING,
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
			status := agentStatus(agt)
			since, stage := agentStatusDetail(agt, status)
			if status != tc.status {
				t.Fatalf("status = %s, want %s", status, tc.status)
			}
			atBegan := since != nil && since.Equal(began.Time)
			if (since != nil) != tc.since || since != nil && !atBegan {
				t.Errorf("since = %v, want it %t at %s", since, tc.since, began)
			}
			if got := ptr.Deref(stage, ""); got != tc.stage {
				t.Errorf("wake stage = %q, want %q", got, tc.stage)
			}
		})
	}
}

// TestOpenCodeProxyAgentNotReady keeps reads and event streams from dialing a
// pod that is not ready, and tells the client why.
func TestOpenCodeProxyAgentNotReady(t *testing.T) {
	cases := map[string]readinessProxyCase{
		"read from a sleeping Agent": {
			path:  "/api/config",
			agent: hibernatingAgent(agentzv1alpha1.ReasonAsleep),
		},
		"events from a waking Agent": {
			path:  "/api/event",
			agent: hibernatingAgent(agentzv1alpha1.ReasonWaking),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			upstream := newReadinessUpstream(t)
			svc, _, _ := readinessService(t, upstream, tc.agent)
			res := callAgent(svc, http.MethodGet, opencodePrefix+"/"+readinessAgentName+tc.path)
			var body gatewayapi.Error
			if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if res.Code != http.StatusConflict || body.Code != apiutil.AgentNotReadyCode {
				t.Fatalf("response = %d %+v, want 409 %s", res.Code, body, apiutil.AgentNotReadyCode)
			}
			if upstream.hits.Load() != 0 {
				t.Fatal("gateway dialed an Agent that is not ready")
			}
		})
	}
}

func renameChat(t *testing.T, svc *Service, title string) {
	t.Helper()
	body := strings.NewReader(`{"title":"` + title + `"}`)
	req := httptest.NewRequestWithContext(readinessUserContext(t.Context()), http.MethodPatch, "/", body)
	res := httptest.NewRecorder()
	svc.UpdateChatSession(res, req, readinessAgentName, readinessSessionID)
	if res.Code != http.StatusNoContent {
		t.Fatalf("rename status = %d, want %d: %s", res.Code, http.StatusNoContent, res.Body)
	}
}

// TestRenameChat accepts a rename without waking a sleeping Agent, and gives
// each title to the Agent once, as soon as it is ready.
func TestRenameChat(t *testing.T) {
	upstream := newReadinessUpstream(t)
	svc, _, agents := readinessService(t, upstream, hibernatingAgent(agentzv1alpha1.ReasonAsleep))
	ctx := readinessUserContext(t.Context())
	slept := renewedAt(t, svc)

	renameChat(t, svc, "Launch plan")
	if _, err := svc.repairChats(ctx, gatewaydb.GatewayPendingChatCleanupParams{}); err != nil {
		t.Fatalf("repairChats() error = %v", err)
	}
	if upstream.hits.Load() != 0 || !renewedAt(t, svc).Equal(slept) {
		t.Fatal("renaming a chat reached or woke a sleeping Agent")
	}

	if err := agents.Update(readinessAgent(agentzv1alpha1.ConditionTypeReady)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := svc.repairChats(ctx, gatewaydb.GatewayPendingChatCleanupParams{}); err != nil {
			t.Fatalf("repairChats() error = %v", err)
		}
	}
	renameChat(t, svc, "Launch review")
	if _, err := svc.repairChats(ctx, gatewaydb.GatewayPendingChatCleanupParams{}); err != nil {
		t.Fatalf("repairChats() error = %v", err)
	}
	want := []string{"Launch plan", "Launch review"}
	if got := upstream.renames(); !slices.Equal(got, want) {
		t.Fatalf("Agent received titles %q, want %q", got, want)
	}
}

// TestRenameChatAfterFailedChat keeps repairing the rest of a pass after a
// chat whose Agent cannot be reached.
func TestRenameChatAfterFailedChat(t *testing.T) {
	upstream := newReadinessUpstream(t)
	svc, readiness, _ := readinessService(t, upstream, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	readiness.orphaned = true

	renameChat(t, svc, "Launch plan")
	_, err := svc.repairChats(readinessUserContext(t.Context()), gatewaydb.GatewayPendingChatCleanupParams{})
	if err != nil {
		t.Fatalf("repairChats() error = %v", err)
	}
	if got, want := upstream.renames(), []string{"Launch plan"}; !slices.Equal(got, want) {
		t.Fatalf("Agent received titles %q, want %q", got, want)
	}
}

// TestDeleteChatWhileAsleep removes a chat at once without waking its Agent,
// and deletes its native session and attachments once the Agent is ready.
func TestDeleteChatWhileAsleep(t *testing.T) {
	upstream := newReadinessUpstream(t)
	svc, readiness, agents := readinessService(t, upstream, hibernatingAgent(agentzv1alpha1.ReasonAsleep))
	svc.cfg.FilesystemTargetOverride = upstream.URL
	slept := renewedAt(t, svc)
	router := chi.NewRouter()
	router.HandleFunc(opencodePrefix+"/{agentName}/*", svc.handleOpenCodeProxy)
	path := opencodePrefix + "/" + readinessAgentName + "/api/session/" + readinessSessionID
	req := httptest.NewRequestWithContext(readinessUserContext(t.Context()), http.MethodDelete, path, nil)
	res := httptest.NewRecorder()
	router.ServeHTTP(res, req)

	if res.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d: %s", res.Code, http.StatusNoContent, res.Body)
	}
	ctx := readinessUserContext(t.Context())
	if _, err := svc.repairChats(ctx, gatewaydb.GatewayPendingChatCleanupParams{}); err != nil {
		t.Fatalf("repairChats() error = %v", err)
	}
	if upstream.hits.Load() != 0 || !renewedAt(t, svc).Equal(slept) {
		t.Fatal("deleting a chat reached or woke a sleeping Agent")
	}

	if err := agents.Update(readinessAgent(agentzv1alpha1.ConditionTypeReady)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.repairChats(ctx, gatewaydb.GatewayPendingChatCleanupParams{}); err != nil {
		t.Fatalf("repairChats() error = %v", err)
	}
	removed := upstream.removed.Load()
	if removed == nil || *removed != ".agentz/attachments/"+readinessSessionID {
		t.Fatalf("Agent removed %v, want the chat's attachments", removed)
	}
	if !readiness.cleaned {
		t.Fatal("chat cleanup did not finish")
	}
}

// projectQueries stores one coding project with one checkout on the Agent.
type projectQueries struct {
	*readinessQueries
	deleting bool
}

func readinessProject() gatewaydb.CodingProject {
	return gatewaydb.CodingProject{
		ID:          "project",
		WorkspaceID: testWorkspaceID,
		OwnerID:     testUserID,
	}
}

// GatewayGetCodingProject returns the project with its deletion state.
func (q *projectQueries) GatewayGetCodingProject(context.Context, gatewaydb.GatewayGetCodingProjectParams) (gatewaydb.CodingProject, error) {
	project := readinessProject()
	project.Deleting = q.deleting
	return project, nil
}

// GatewayCodingProjectAgents reports the fixture Agent as holding a checkout.
func (*projectQueries) GatewayCodingProjectAgents(context.Context, gatewaydb.GatewayCodingProjectAgentsParams) ([]gatewaydb.GatewayCodingProjectAgentsRow, error) {
	agent := gatewaydb.GatewayCodingProjectAgentsRow{
		AgentName:   readinessAgentName,
		AgentExists: true,
	}
	return []gatewaydb.GatewayCodingProjectAgentsRow{agent}, nil
}

// GatewayBeginCodingProjectDeletion marks the project deleting.
func (q *projectQueries) GatewayBeginCodingProjectDeletion(context.Context, string) error {
	q.deleting = true
	return nil
}

// GatewayDeletingCodingProjects returns the project while it is deleting.
func (q *projectQueries) GatewayDeletingCodingProjects(context.Context) ([]gatewaydb.GatewayDeletingCodingProjectsRow, error) {
	if !q.deleting {
		return nil, nil
	}
	project := readinessProject()
	project.Deleting = true
	row := gatewaydb.GatewayDeletingCodingProjectsRow{
		CodingProject: project,
		Namespace:     testWorkspaceNS,
	}
	return []gatewaydb.GatewayDeletingCodingProjectsRow{row}, nil
}

// GatewayListCodingWorktrees returns the project's one ready checkout.
func (*projectQueries) GatewayListCodingWorktrees(context.Context, gatewaydb.GatewayListCodingWorktreesParams) ([]gatewaydb.CodingWorktree, error) {
	tree := gatewaydb.CodingWorktree{
		ID:          "tree",
		ProjectID:   "project",
		WorkspaceID: testWorkspaceID,
		AgentName:   readinessAgentName,
		Directory:   "repo",
		Ready:       true,
	}
	return []gatewaydb.CodingWorktree{tree}, nil
}

// TestDeleteCodingProjectWhileAsleep removes a project at once without waking
// its Agent, and deletes its files on the Agent once the Agent is ready.
func TestDeleteCodingProjectWhileAsleep(t *testing.T) {
	upstream := newReadinessUpstream(t)
	svc, readiness, agents := readinessService(t, upstream, hibernatingAgent(agentzv1alpha1.ReasonAsleep))
	readiness.workspace.Type = gatewaydb.WorkspaceTypeCoding
	svc.db.queries = &projectQueries{readinessQueries: readiness}
	svc.cfg.FilesystemTargetOverride = upstream.URL
	slept := renewedAt(t, svc)
	ctx := readinessUserContext(t.Context())

	req := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/", nil)
	res := httptest.NewRecorder()
	svc.DeleteCodingProject(res, req, "project")
	if res.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d: %s", res.Code, http.StatusNoContent, res.Body)
	}
	svc.finishCodingProjectDeletions(ctx)
	if upstream.hits.Load() != 0 || !renewedAt(t, svc).Equal(slept) {
		t.Fatal("deleting a project reached or woke a sleeping Agent")
	}

	if err := agents.Update(readinessAgent(agentzv1alpha1.ConditionTypeReady)); err != nil {
		t.Fatal(err)
	}
	svc.finishCodingProjectDeletions(ctx)
	if !upstream.projectRemoved.Load() {
		t.Fatal("the Agent never removed the project's files")
	}
}

// TestBroadcastCoalescesABurst publishes a burst of changes: the watcher
// wakes once and takes each matching object's latest change.
func TestBroadcastCoalescesABurst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b broadcaster[*agentzv1alpha1.WorkflowRun]
		ctx, cancel := context.WithCancel(t.Context())
		wake := make(chan struct{}, 1)
		match := func(run *agentzv1alpha1.WorkflowRun) bool { return run.Name != "skipped" }
		w := b.watch(ctx, "tenant", match, wake)
		run := func(namespace, name string, phase agentzv1alpha1.WorkflowRunPhase) *agentzv1alpha1.WorkflowRun {
			object := &agentzv1alpha1.WorkflowRun{
				ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
			}
			object.Status.Phase = phase
			return object
		}
		b.publish(run("tenant", "a", agentzv1alpha1.WorkflowRunPhaseRunning), false)
		b.publish(run("tenant", "a", agentzv1alpha1.WorkflowRunPhaseSucceeded), false)
		b.publish(run("tenant", "b", agentzv1alpha1.WorkflowRunPhaseRunning), true)
		b.publish(run("tenant", "skipped", agentzv1alpha1.WorkflowRunPhaseRunning), false)
		b.publish(run("other", "c", agentzv1alpha1.WorkflowRunPhaseRunning), false)
		if len(wake) != 1 {
			t.Fatal("burst did not wake the watcher")
		}
		changes := w.take()
		slices.SortFunc(changes, func(x, y change[*agentzv1alpha1.WorkflowRun]) int {
			return strings.Compare(x.object.Name, y.object.Name)
		})
		succeeded := len(changes) == 2 && changes[0].object.Status.Phase == agentzv1alpha1.WorkflowRunPhaseSucceeded
		deletedB := succeeded && changes[1].object.Name == "b" && changes[1].deleted
		if !deletedB || changes[0].deleted {
			t.Fatalf("changes = %+v, want a's latest change and b's deletion", changes)
		}
		if len(w.take()) != 0 {
			t.Fatal("taken changes were returned again")
		}

		cancel()
		synctest.Wait()
		if len(b.watchers) != 0 {
			t.Fatal("canceled watcher was retained")
		}
	})
}

// TestAgentStatusMessage keeps the written explanations when the cluster is
// offline, and never shows an internal error.
func TestAgentStatusMessage(t *testing.T) {
	t.Parallel()
	reasons := map[string]bool{
		agentzv1alpha1.ReasonWakeFailed:      true,
		agentzv1alpha1.ReasonHomeUnavailable: true,
		agentzv1alpha1.ReasonHomeRegressed:   true,
		agentzv1alpha1.ReasonReconcileFailed: false,
	}
	for reason, shown := range reasons {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			agt := &agentzv1alpha1.Agent{}
			agt.Status.Conditions = []metav1.Condition{{
				Type:    agentzv1alpha1.ConditionTypeDegraded.String(),
				Status:  metav1.ConditionTrue,
				Reason:  reason,
				Message: "explanation",
			}}
			summary, err := agentSummary(agt)
			if err != nil {
				t.Fatal(err)
			}
			for source, target := range map[string]*agentzv1alpha1.Agent{"online": agt, "offline": nil} {
				view, err := agentView(gatewaydb.Agent{Observation: summary}, target)
				if err != nil {
					t.Fatal(err)
				}
				if got := ptr.Deref(view.StatusMessage, ""); (got == "explanation") != shown {
					t.Errorf("%s message = %q, want it shown: %t", source, got, shown)
				}
			}
		})
	}
}
