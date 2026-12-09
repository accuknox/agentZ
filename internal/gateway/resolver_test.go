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
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
	listersv1alpha1 "github.com/accuknox/agentz/pkg/controller/listers/agentz/v1alpha1"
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
}

func (q *readinessQueries) GatewayRenameChatSession(_ context.Context, arg gatewaydb.GatewayRenameChatSessionParams) (int64, error) {
	q.pendingTitle = pgtype.Text{String: arg.Title, Valid: true}
	return 1, nil
}

func (*readinessQueries) GatewayMarkChatDeleting(context.Context, gatewaydb.GatewayMarkChatDeletingParams) (gatewaydb.GatewayMarkChatDeletingRow, error) {
	return gatewaydb.GatewayMarkChatDeletingRow{}, nil
}

func (q *readinessQueries) GatewaySettleChatTitle(_ context.Context, arg gatewaydb.GatewaySettleChatTitleParams) error {
	if q.pendingTitle == arg.Title {
		q.pendingTitle = pgtype.Text{}
	}
	return nil
}

func (q *readinessQueries) GatewayMarkChatSessionBusy(context.Context, gatewaydb.GatewayMarkChatSessionBusyParams) error {
	q.busy = true
	return nil
}

func (*readinessQueries) GatewayListAgentRelationships(context.Context, gatewaydb.GatewayListAgentRelationshipsParams) ([]gatewaydb.GatewayListAgentRelationshipsRow, error) {
	return []gatewaydb.GatewayListAgentRelationshipsRow{{AgentName: readinessAgentName, OwnerUserID: testUserID}}, nil
}

func (q *readinessQueries) GatewayGetChatSession(context.Context, gatewaydb.GatewayGetChatSessionParams) (gatewaydb.ChatSession, error) {
	chat := readinessChat()
	chat.PendingTitle = q.pendingTitle
	return chat, nil
}

func (*readinessQueries) GatewayChatRoot(context.Context, gatewaydb.GatewayChatRootParams) (gatewaydb.ChatSession, error) {
	return readinessChat(), nil
}

func (*readinessQueries) GatewayResolveCodingSession(context.Context, gatewaydb.GatewayResolveCodingSessionParams) (gatewaydb.GatewayResolveCodingSessionRow, error) {
	return gatewaydb.GatewayResolveCodingSessionRow{
		CodingWorktree: gatewaydb.CodingWorktree{Directory: "repo", Ready: true},
		CodingProject:  gatewaydb.CodingProject{ID: "project"},
	}, nil
}

func (q *readinessQueries) GatewayPendingChatCleanup(_ context.Context, cursor string) ([]gatewaydb.GatewayPendingChatCleanupRow, error) {
	if cursor != "" {
		return nil, nil
	}
	chat := readinessChat()
	chat.PendingTitle = q.pendingTitle
	row := gatewaydb.GatewayPendingChatCleanupRow{
		ChatSession:    chat,
		OrganizationID: testOrganizationID,
		Namespace:      testWorkspaceNS,
		AuthorID:       testUserID,
	}
	return []gatewaydb.GatewayPendingChatCleanupRow{row}, nil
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
	return emptyRows{}, nil
}

type emptyRows struct{ pgx.Rows }

func (emptyRows) Close()     {}
func (emptyRows) Err() error { return nil }
func (emptyRows) Next() bool { return false }

func (readinessLocks) QueryRow(context.Context, string, ...any) pgx.Row {
	return readinessUnlock{}
}

type readinessUnlock struct{}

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
	projectRemoved atomic.Bool
	mu             sync.Mutex
	titles         []string
	// active answers GET /api/session/active with the sessions it maps.
	active string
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
		json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"id":       r.PathValue("id"),
			"location": map[string]string{"directory": "/home/agentz"},
		}})
	})
	mux.HandleFunc("GET /api/session/active", func(w http.ResponseWriter, _ *http.Request) {
		upstream.mu.Lock()
		active := upstream.active
		upstream.mu.Unlock()
		io.WriteString(w, `{"data":`+active+`}`)
	})
	static := map[string]string{
		"GET /api/session/{id}/permission": `{"data":[]}`,
		"GET /api/session/{id}/form":       `{"data":[]}`,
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
	mux.HandleFunc("POST /api/session/{id}/prompt", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		upstream.prompt.Store(new(string(body)))
		io.WriteString(w, `{"data":{}}`)
	})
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
		ObjectMeta: metav1.ObjectMeta{Name: readinessAgentName, Namespace: testWorkspaceNS, UID: readinessAgentUID},
		Status: agentzv1alpha1.AgentStatus{Conditions: []metav1.Condition{{
			Type:   condition.String(),
			Status: metav1.ConditionTrue,
		}}},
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
		if err := svc.k8sClient.Create(t.Context(), object); err != nil {
			t.Fatal(err)
		}
	}
	svc.agentHTTP = upstream.Client()
	svc.k8s = k8sfake.NewClientset(&coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: activityLeaseName, Namespace: testWorkspaceNS},
		Spec:       coordinationv1.LeaseSpec{RenewTime: &metav1.MicroTime{Time: time.Now().Add(-time.Hour)}},
	})
	svc.resolver = &resolver{
		targetOverride: strings.TrimPrefix(upstream.URL, "http://"),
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
		svc.proxyFilesystem(w, r, readinessAgentName, "/file")
	})
	res := httptest.NewRecorder()
	router.ServeHTTP(res, systemRequest(httptest.NewRequest(method, path, strings.NewReader("{}")), ""))
	return res
}

func TestAgentStatus(t *testing.T) {
	cases := map[string]agentStatusCase{
		"ready": {
			conditions: [3][2]string{{"True", "DeploymentReady"}, {"False", "DeploymentReady"}, {"False", "DeploymentReady"}},
			status:     gatewayapi.IDLE,
		},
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

// TestOpenCodeProxyAgentNotReady keeps reads and event streams from dialing a
// pod that is not ready, and tells the client why.
func TestOpenCodeProxyAgentNotReady(t *testing.T) {
	cases := map[string]readinessProxyCase{
		"read from a starting Agent": {
			path:  "/api/config",
			agent: readinessAgent(agentzv1alpha1.ConditionTypeProgressing),
		},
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
	if _, err := svc.repairChats(ctx, ""); err != nil {
		t.Fatalf("repairChats() error = %v", err)
	}
	if upstream.hits.Load() != 0 || !renewedAt(t, svc).Equal(slept) {
		t.Fatal("renaming a chat reached or woke a sleeping Agent")
	}

	if err := agents.Update(readinessAgent(agentzv1alpha1.ConditionTypeReady)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := svc.repairChats(ctx, ""); err != nil {
			t.Fatalf("repairChats() error = %v", err)
		}
	}
	renameChat(t, svc, "Launch review")
	if _, err := svc.repairChats(ctx, ""); err != nil {
		t.Fatalf("repairChats() error = %v", err)
	}
	want := []string{"Launch plan", "Launch review"}
	if got := upstream.renames(); !slices.Equal(got, want) {
		t.Fatalf("Agent received titles %q, want %q", got, want)
	}
}

// TestDeleteChatWhileAsleep removes a chat at once without waking its Agent.
func TestDeleteChatWhileAsleep(t *testing.T) {
	upstream := newReadinessUpstream(t)
	svc, _, _ := readinessService(t, upstream, hibernatingAgent(agentzv1alpha1.ReasonAsleep))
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
	if upstream.hits.Load() != 0 || !renewedAt(t, svc).Equal(slept) {
		t.Fatal("deleting a chat reached or woke a sleeping Agent")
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

func (q *projectQueries) GatewayGetCodingProject(context.Context, gatewaydb.GatewayGetCodingProjectParams) (gatewaydb.CodingProject, error) {
	project := readinessProject()
	project.Deleting = q.deleting
	return project, nil
}

func (*projectQueries) GatewayCodingProjectAgents(context.Context, string) ([]string, error) {
	return []string{readinessAgentName}, nil
}

func (*projectQueries) GatewayAgentExists(context.Context, gatewaydb.GatewayAgentExistsParams) (bool, error) {
	return true, nil
}

func (q *projectQueries) GatewayBeginCodingProjectDeletion(context.Context, string) error {
	q.deleting = true
	return nil
}

func (q *projectQueries) GatewayDeletingCodingProjects(context.Context) ([]gatewaydb.GatewayDeletingCodingProjectsRow, error) {
	if !q.deleting {
		return nil, nil
	}
	project := readinessProject()
	project.Deleting = true
	return []gatewaydb.GatewayDeletingCodingProjectsRow{{CodingProject: project, Namespace: testWorkspaceNS}}, nil
}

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
	svc.queries = &projectQueries{readinessQueries: readiness}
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

func TestBroadcastDisconnectsAWatcherThatFallsBehind(t *testing.T) {
	r := &resolver{runWatchers: map[chan workflowRunWatchEvent]struct{}{}}
	slow, cancelSlow := r.watchWorkflowRuns()
	defer cancelSlow()
	run := &agentzv1alpha1.WorkflowRun{}
	for range cap(slow) + 1 {
		r.broadcastWorkflowRunEvent(workflowRunWatchEventChanged, run)
	}
	received := 0
	for range slow {
		received++
	}
	if received != cap(slow) {
		t.Fatalf("received %d events before the channel closed, want %d", received, cap(slow))
	}
	if len(r.runWatchers) != 0 {
		t.Fatalf("%d watchers remain, want the slow one dropped", len(r.runWatchers))
	}
}
