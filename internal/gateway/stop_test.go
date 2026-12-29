package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// stopQueries keeps the CP's Stop barrier across gateway restarts.
type stopQueries struct {
	*readinessQueries
	stopping bool
}

func (*stopQueries) GatewayChatSessionExists(context.Context, gatewaydb.GatewayChatSessionExistsParams) (bool, error) {
	return true, nil
}

func (q *stopQueries) GatewayStopChatInputs(_ context.Context, arg gatewaydb.GatewayStopChatInputsParams) error {
	q.stopping = arg.Stopping
	return nil
}

func (q *stopQueries) GatewayChatInputsStopping(context.Context, gatewaydb.GatewayChatInputsStoppingParams) (bool, error) {
	return q.stopping, nil
}

func (q *stopQueries) GatewayLastChatDispatch(context.Context, gatewaydb.GatewayLastChatDispatchParams) (gatewaydb.ChatInput, error) {
	if q.input.DispatchID == 0 {
		return gatewaydb.ChatInput{}, pgx.ErrNoRows
	}
	return q.input, nil
}

func (*stopQueries) GatewayRecoverChatInputs(context.Context, gatewaydb.GatewayRecoverChatInputsParams) error {
	return nil
}

func (*stopQueries) GatewayResourceBusy(context.Context, string) (bool, error) { return false, nil }

func (*stopQueries) GatewaySyncAgentChatSessionStatuses(context.Context, gatewaydb.GatewaySyncAgentChatSessionStatusesParams) error {
	return nil
}

func stopChat(svc *Service) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	path := opencodePrefix + "/" + readinessAgentName + "/api/session/" + readinessSessionID + "/interrupt"
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
	router := chi.NewRouter()
	router.HandleFunc(opencodePrefix+"/{agentName}/*", svc.handleOpenCodeProxy)
	router.ServeHTTP(res, req.WithContext(readinessUserContext(req.Context())))
	return res
}

// TestStopSurvivesUnreachableAgent accepts Stop while the Agent restarts,
// restarts the gateway, and confirms only once the turn OpenCode resumed by
// itself has ended.
func TestStopSurvivesUnreachableAgent(t *testing.T) {
	upstream := newReadinessUpstream(t)
	svc, q, agents := readinessService(t, upstream, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	q.input = chatInputRow(t, gatewaydb.ChatInputOriginUser)
	_, err := svc.admitChatInput(t.Context(), resourceAccess{namespace: testWorkspaceNS}, q.input, false)
	if err != nil {
		t.Fatal(err)
	}
	queries := &stopQueries{readinessQueries: q}
	svc.db.queries = queries
	down := readinessAgent(agentzv1alpha1.ConditionTypeReady)
	down.Status.Conditions[0].Status = "False"
	if err := agents.Update(down); err != nil {
		t.Fatal(err)
	}
	if res := stopChat(svc); res.Code != http.StatusConflict || !queries.stopping {
		t.Fatalf("Stop on an unreachable agent = %d %s, saved %v", res.Code, res.Body, queries.stopping)
	}
	batch := []*wfv1.Workflow{{ObjectMeta: metav1.ObjectMeta{Name: "late", UID: "late"}}}
	err = svc.execution().Register(t.Context(), chatTarget(testWorkspaceNS, q.input), q.input.DispatchID, batch)
	if !errors.Is(err, agentexec.ErrClosed) {
		t.Fatalf("late step while the agent is unreachable: %v", err)
	}

	restarted, _, _ := readinessService(t, upstream, readinessAgent(agentzv1alpha1.ConditionTypeReady))
	restarted.db.queries, restarted.kube.clientset = queries, svc.kube.clientset
	repair := func() {
		t.Helper()
		_, err := restarted.repairChats(readinessUserContext(t.Context()), gatewaydb.GatewayPendingChatCleanupParams{})
		if err != nil {
			t.Fatal(err)
		}
	}
	upstream.setActive(`{"` + readinessSessionID + `":{"type":"running"}}`)
	repair()
	if !queries.stopping {
		t.Fatal("confirmed Stop while the resumed turn was running")
	}
	upstream.setActive("{}")
	repair()
	if queries.stopping {
		t.Fatal("Stop stayed pending after the turn settled")
	}
	if res := stopChat(restarted); res.Code != http.StatusOK {
		t.Fatalf("repeated Stop = %d %s", res.Code, res.Body)
	}
}

type remoteStopQueries struct {
	*stopQueries
	saved gatewaydb.ChatInputSession
	uid   string
}

func (q *remoteStopQueries) GatewayGetAgentForDeletion(context.Context, gatewaydb.GatewayGetAgentForDeletionParams) (gatewaydb.Agent, error) {
	return gatewaydb.Agent{KubernetesUid: q.uid}, nil
}
func (q *remoteStopQueries) GatewayStopChatInputs(_ context.Context, p gatewaydb.GatewayStopChatInputsParams) error {
	if p.Stopping && !q.saved.Stopping {
		q.saved = gatewaydb.ChatInputSession{
			WorkspaceID:  p.WorkspaceID,
			AgentName:    p.AgentName,
			SessionID:    p.SessionID,
			StopAgentUid: q.uid,
			StopActor:    p.StopActor,
			StopThrough:  q.input.DispatchID + 1,
		}
	}
	q.stopping, q.saved.Stopping = p.Stopping, p.Stopping
	return nil
}
func (q *remoteStopQueries) GatewayChatStop(context.Context, gatewaydb.GatewayChatStopParams) (gatewaydb.ChatInputSession, error) {
	if q.saved.StopThrough == 0 {
		return gatewaydb.ChatInputSession{}, pgx.ErrNoRows
	}
	return q.saved, nil
}

func TestStopRemoteWhileDisconnected(t *testing.T) {
	ctx := readinessUserContext(t.Context())
	first, q, _ := readinessService(t, newReadinessUpstream(t), readinessAgent(agentzv1alpha1.ConditionTypeReady))
	saved := &remoteStopQueries{
		stopQueries: &stopQueries{readinessQueries: q},
		uid:         string(readinessAgentUID),
	}
	first.db.queries = saved
	id := uuid.New()
	ns := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, testWorkspaceID)
	ws := &agentzv1alpha1.Workspace{
		ObjectMeta: metav1.ObjectMeta{Name: ns, UID: "ws-uid"},
		Spec: agentzv1alpha1.WorkspaceSpec{
			WorkspaceID:    testWorkspaceID,
			OrganizationID: testOrganizationID,
			Type:           agentzv1alpha1.WorkspaceTypeGeneral,
		},
		Status: agentzv1alpha1.WorkspaceStatus{
			State:     agentzv1alpha1.WorkspaceStateReady,
			Namespace: ns,
		},
	}
	agent := readinessAgent(agentzv1alpha1.ConditionTypeReady)
	agent.Namespace = ns
	agent.Status.Conditions = nil
	cluster := newTestCluster(t, testOrganizationID, id, interceptor.Funcs{}, ws, agent)
	cluster.offline = true
	first.clusters = testClusters{id: cluster}
	access := resourceAccess{
		workspaceID:    testWorkspaceID,
		organizationID: testOrganizationID,
		namespace:      ns,
		installationID: id.String(),
		userID:         testUserID,
	}
	access.owner.UID = ws.UID
	res := httptest.NewRecorder()
	first.stopRemoteSession(res, httptest.NewRequestWithContext(ctx, "POST", "/", nil), access, agent.Name, readinessSessionID)
	pending := res.Code == http.StatusServiceUnavailable && strings.Contains(res.Body.String(), stopPendingCode)
	if !pending || !saved.stopping || saved.saved.StopActor != testUserID {
		t.Fatalf("Stop refused offline: %d %s %+v", res.Code, res.Body, saved.saved)
	}
	second, _, _ := readinessService(t, newReadinessUpstream(t), readinessAgent(agentzv1alpha1.ConditionTypeReady))
	second.db.queries = saved
	second.clusters = first.clusters
	cluster.offline = false
	if err := second.repairChatStop(ctx, access, readinessChat()); err == nil || !saved.stopping {
		t.Fatalf("confirmed Stop against sleeping agent: %v", err)
	}
	remote, err := second.remoteChat(ctx, access, agent.Name, readinessSessionID, 0)
	if err != nil {
		t.Fatal(err)
	}
	state, err := remote.inspect(ctx)
	if err != nil || state.ClosedThrough != saved.saved.StopThrough {
		t.Fatalf("repair did not deliver original closure: %v %v", state, err)
	}
	saved.uid = "replacement"
	_, err = second.settleRemoteStop(ctx, access, saved.saved)
	if !errors.Is(err, agentexec.ErrConflict) {
		t.Fatalf("Stop crossed agent replacement: %v", err)
	}
	saved.input = gatewaydb.ChatInput{
		MessageID:  "newer",
		DispatchID: saved.saved.StopThrough + 1,
		AgentUid:   saved.saved.StopAgentUid,
	}
	_, err = second.holdChatInput(ctx, access, agent.Name, readinessSessionID, &saved.saved)
	if !errors.Is(err, agentexec.ErrConflict) {
		t.Fatalf("held a later input: %v", err)
	}
}

type stopPoll struct {
	*remoteStopQueries
	grpc.ClientConnInterface
	draft   gatewaydb.ChatInput
	inspect func() int64
	active  bool
}

func (q *stopPoll) GatewayGetChatSession(context.Context, gatewaydb.GatewayGetChatSessionParams) (gatewaydb.ChatSession, error) {
	row := readinessChat()
	row.Status = gatewaydb.ChatSessionStatusIdle
	if q.busy {
		row.Status = gatewaydb.ChatSessionStatusBusy
	}
	return row, nil
}

func (q *stopPoll) GatewayListChatInputs(context.Context, gatewaydb.GatewayListChatInputsParams) ([]gatewaydb.ChatInput, error) {
	return []gatewaydb.ChatInput{q.draft}, nil
}

func (q *stopPoll) Invoke(_ context.Context, _ string, _, reply any, _ ...grpc.CallOption) error {
	state := reply.(*pb.ConversationState)
	state.ClosedThrough, state.StepsActive = q.inspect(), q.active
	return nil
}

// newStopPoll is a chat on a customer cluster and one read of its queue.
func newStopPoll(t *testing.T) (*Service, *stopPoll, func() gatewayapi.ChatInputs) {
	s, queries, _ := readinessService(t, newReadinessUpstream(t), readinessAgent(agentzv1alpha1.ConditionTypeReady))
	id := uuid.New()
	queries.workspace.InstallationID = pgtype.UUID{Bytes: id, Valid: true}
	queries.workspace.WorkerUid = pgtype.Text{String: "worker", Valid: true}
	queries.busy = true
	queries.input = chatInputRow(t, gatewaydb.ChatInputOriginUser)
	q := &stopPoll{
		remoteStopQueries: &remoteStopQueries{
			stopQueries: &stopQueries{readinessQueries: queries},
			uid:         string(readinessAgentUID),
		},
	}
	q.draft = gatewaydb.ChatInput{
		ID:       uuid.New(),
		AuthorID: testUserID,
		Content:  queries.input.Content,
		State:    "queued",
		Delivery: "queue",
	}
	s.db.queries = q
	s.clusters = testClusters{id: {ClientConnInterface: q}}
	s.chat.cleanupWake = make(chan struct{}, 1)
	s.chat.stops, _ = lru.New[int64, *sync.Once](1024)
	ctx := placedAgents(readinessUserContext(t.Context()))
	return s, q, func() gatewayapi.ChatInputs {
		t.Helper()
		w := httptest.NewRecorder()
		s.ListChatInputs(w, httptest.NewRequestWithContext(ctx, "GET", "/", nil), readinessAgentName, readinessSessionID)
		var result gatewayapi.ChatInputs
		decoded := w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &result) == nil
		if !decoded || result.Remote == nil || len(result.Items) != 1 {
			t.Fatalf("poll: %d %s", w.Code, w.Body)
		}
		return result
	}
}

func TestListChatInputsDuringRemoteStop(t *testing.T) {
	_, q, poll := newStopPoll(t)
	q.inspect = func() int64 { return q.input.DispatchID }
	if result := poll(); !result.Stopping || !q.saved.Stopping {
		t.Fatal("a Stop first observed on the worker must be recorded and visible")
	}

	q.inspect = func() int64 {
		q.busy = false
		q.draft.State = "recovered"
		q.saved.Stopping, q.stopping = false, false
		q.saved.StoppedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
		return q.saved.StopThrough
	}
	result := poll()
	active := result.Remote.StoppedAt == nil && result.Remote.Active
	if !result.Stopping || !active || result.Items[0].State != "queued" {
		t.Fatalf("settlement during Inspect: stopping=%v remote=%+v draft=%s", result.Stopping, result.Remote, result.Items[0].State)
	}
	q.inspect = func() int64 { return q.saved.StopThrough }
	result = poll()
	stopped := result.Remote.StoppedAt != nil && !result.Remote.Active
	if result.Stopping || !stopped || result.Items[0].State != "recovered" {
		t.Fatalf("after settlement: stopping=%v remote=%+v draft=%s", result.Stopping, result.Remote, result.Items[0].State)
	}
}

// stopWakeStep is one state of a Stop and the wakes that ten reads of it cause.
type stopWakeStep struct {
	name             string
	stopping, active bool
	later            int64
	want             int
}

// TestStopWakesRepairOnce repairs a pending Stop when a read first sees its
// steps end. No other read may cause repair, however often a browser polls.
func TestStopWakesRepairOnce(t *testing.T) {
	s, q, poll := newStopPoll(t)
	q.inspect = func() int64 { return q.saved.StopThrough }
	q.saved.StopThrough = q.input.DispatchID + 1
	steps := []stopWakeStep{
		{name: "steps running", active: true},
		{name: "steps ended"},
		{name: "Stop without steps", stopping: true},
		{name: "Stop with steps", stopping: true, active: true},
		{name: "steps ended after Stop", stopping: true, want: 1},
		{name: "late read of running steps", stopping: true, active: true},
		{name: "ended again", stopping: true},
		{name: "settled"},
		{name: "next Stop", stopping: true, active: true, later: 1},
		{name: "next Stop's steps ended", stopping: true, want: 1},
	}
	for _, step := range steps {
		q.saved.StopThrough += step.later
		q.saved.Stopping, q.stopping, q.active = step.stopping, step.stopping, step.active
		wakes := 0
		for range 10 {
			poll()
			wakes += len(s.chat.cleanupWake)
			for len(s.chat.cleanupWake) > 0 {
				<-s.chat.cleanupWake
			}
		}
		if wakes != step.want {
			t.Fatalf("%s: %d wakes from 10 reads, want %d", step.name, wakes, step.want)
		}
	}
}
