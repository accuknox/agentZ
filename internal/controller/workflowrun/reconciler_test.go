package workflowrun

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	namespace = "ws"
	sessionID = "ses_1"
)

// fakeGateway stands in for the gateway's OpenCode proxy, which refuses
// traffic with 409 agent_not_ready until the Agent is ready.
type fakeGateway struct {
	*httptest.Server
	ready atomic.Bool
	// createFailure, when set, is the code of a 502 for session creates.
	createFailure atomic.Pointer[string]
	mu            sync.Mutex
	calls         []string
}

func newFakeGateway(t *testing.T) *fakeGateway {
	t.Helper()
	gateway := &fakeGateway{}
	gateway.Server = httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := r.Method + " " + r.URL.Path
		gateway.mu.Lock()
		gateway.calls = append(gateway.calls, call)
		gateway.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if !gateway.ready.Load() {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(gatewayapi.Error{Code: apiutil.AgentNotReadyCode, Message: "Agent is not ready"})
			return
		}
		switch call {
		case "POST /api/opencode/agent/session":
			if code := gateway.createFailure.Load(); code != nil {
				w.WriteHeader(http.StatusBadGateway)
				json.NewEncoder(w).Encode(gatewayapi.Error{Code: *code, Message: "session create failed"})
				return
			}
			json.NewEncoder(w).Encode(map[string]string{"id": sessionID})
		case "POST /api/opencode/agent/session/" + sessionID + "/prompt_async":
			w.WriteHeader(http.StatusNoContent)
		case "POST /api/opencode/agent/session/" + sessionID + "/abort",
			"DELETE /api/opencode/agent/session/" + sessionID:
			json.NewEncoder(w).Encode(true)
		case "GET /api/opencode/agent/session/status":
			json.NewEncoder(w).Encode(map[string]any{})
		default:
			t.Errorf("unexpected gateway call %s", call)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	return gateway
}

func (g *fakeGateway) count(call string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.calls {
		if c == call {
			n++
		}
	}
	return n
}

func (g *fakeGateway) called(call string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Contains(g.calls, call)
}

// timeoutCase reconciles run once; message is the timeout failure it must
// get, or empty when it must stay live.
type timeoutCase struct {
	run     *agentzv1alpha1.WorkflowRun
	ready   bool
	message string
}

type harness struct {
	t       *testing.T
	r       *Reconciler
	c       client.Client
	run     *agentzv1alpha1.WorkflowRun
	gateway *fakeGateway
}

// newHarness seeds a Workspace, its Sandbox, an Agent and the run.
func newHarness(t *testing.T, run *agentzv1alpha1.WorkflowRun) *harness {
	t.Helper()
	scheme := runtime.NewScheme()
	utilruntime.Must(corev1.AddToScheme(scheme))
	utilruntime.Must(agentzv1alpha1.AddToScheme(scheme))
	agt := &agentzv1alpha1.Agent{
		ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: namespace},
		Spec: agentzv1alpha1.AgentSpec{SandboxRef: agentzv1alpha1.ResourceReference{
			Scope: agentzv1alpha1.ResourceScopeWorkspace,
			Name:  "sandbox",
		}},
	}
	run.Namespace = namespace
	run.Name = "run"
	run.Finalizers = []string{agentzv1alpha1.WorkflowRunSessionFinalizer}
	run.Spec.AgentName = agt.Name
	run.Spec.WorkflowName = "workflow"
	run.Spec.TimeoutSeconds = 3600
	if run.CreationTimestamp.IsZero() {
		run.CreationTimestamp = metav1.Now()
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&agentzv1alpha1.WorkflowRun{}).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   namespace,
			Labels: map[string]string{agentzv1alpha1.WorkspaceNameLabel: namespace},
		}},
		&agentzv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{Name: namespace},
			Spec:       agentzv1alpha1.WorkspaceSpec{Type: agentzv1alpha1.WorkspaceTypeGeneral},
		},
		&agentzv1alpha1.Sandbox{ObjectMeta: metav1.ObjectMeta{Name: "sandbox", Namespace: namespace}},
		agt,
		run,
	).Build()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("manager-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	gateway := newFakeGateway(t)
	httpClient := gateway.Client()
	gatewayClient, err := gatewayapi.NewClientWithResponses(gateway.URL, gatewayapi.WithHTTPClient(httpClient))
	if err != nil {
		t.Fatal(err)
	}
	return &harness{
		t:       t,
		r:       &Reconciler{Client: c, GatewayClient: gatewayClient, TokenPath: token},
		c:       c,
		run:     run,
		gateway: gateway,
	}
}

func (h *harness) reconcile() ctrl.Result {
	h.t.Helper()
	result, err := h.r.Reconcile(h.t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(h.run)})
	if err != nil {
		h.t.Fatalf("Reconcile() error = %v", err)
	}
	return result
}

// current returns the stored run, or nil once its finalizer released it.
func (h *harness) current() *agentzv1alpha1.WorkflowRun {
	h.t.Helper()
	run := &agentzv1alpha1.WorkflowRun{}
	err := h.c.Get(h.t.Context(), client.ObjectKeyFromObject(h.run), run)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return run
}

func pendingRun(created time.Time) *agentzv1alpha1.WorkflowRun {
	return &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(created)},
		Status:     agentzv1alpha1.WorkflowRunStatus{Phase: agentzv1alpha1.WorkflowRunPhasePending},
	}
}

func TestPendingRunWaitsForItsAgentToWake(t *testing.T) {
	h := newHarness(t, pendingRun(time.Now()))

	if result := h.reconcile(); result.RequeueAfter == 0 {
		t.Fatal("waiting run was not requeued")
	}
	run := h.current()
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhasePending || run.Status.SessionID != "" {
		t.Fatalf("waiting run = phase %q session %q, want Pending without a session", run.Status.Phase, run.Status.SessionID)
	}
	if !h.gateway.called("POST /api/opencode/agent/session") {
		t.Fatal("run did not ask the gateway for a session, which wakes the Agent")
	}

	h.gateway.ready.Store(true)
	h.reconcile()
	run = h.current()
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || run.Status.SessionID != sessionID {
		t.Fatalf("woken run = phase %q session %q, want Running with %q", run.Status.Phase, run.Status.SessionID, sessionID)
	}
	if !h.gateway.called("POST /api/opencode/agent/session/" + sessionID + "/prompt_async") {
		t.Fatal("woken run did not send its prompt")
	}
}

func TestRunTimeout(t *testing.T) {
	now := time.Now()
	running := func(created, started time.Time) *agentzv1alpha1.WorkflowRun {
		return &agentzv1alpha1.WorkflowRun{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(created)},
			Status: agentzv1alpha1.WorkflowRunStatus{
				Phase:     agentzv1alpha1.WorkflowRunPhaseRunning,
				SessionID: sessionID,
				StartedAt: &metav1.Time{Time: started},
			},
		}
	}
	cases := map[string]timeoutCase{
		"Agent still waking": {run: pendingRun(now.Add(-time.Minute))},
		"Agent never wakes": {
			run:     pendingRun(now.Add(-2 * time.Hour)),
			message: "workflow run timed out waiting for its Agent to become ready",
		},
		"slow wake": {run: running(now.Add(-2*time.Hour), now)},
		"execution runs over": {
			run:     running(now.Add(-3*time.Hour), now.Add(-2*time.Hour)),
			ready:   true,
			message: "workflow run timed out",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, tc.run)
			h.gateway.ready.Store(tc.ready)
			h.reconcile()
			run := h.current()
			ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
			if tc.message == "" {
				if run.Status.Phase.Terminal() {
					t.Fatalf("run = phase %q message %q, want it still live", run.Status.Phase, run.Status.Message)
				}
				return
			}
			timedOut := ready != nil && ready.Reason == agentzv1alpha1.WorkflowRunReasonTimedOut
			if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseFailed || !timedOut {
				t.Fatalf("run = phase %q ready %+v, want Failed with TimedOut", run.Status.Phase, ready)
			}
			if run.Status.Message != tc.message {
				t.Fatalf("message = %q, want %q", run.Status.Message, tc.message)
			}
		})
	}
}

func deletedRun() *agentzv1alpha1.WorkflowRun {
	now := metav1.Now()
	return &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &now},
		Status: agentzv1alpha1.WorkflowRunStatus{
			Phase:     agentzv1alpha1.WorkflowRunPhaseSucceeded,
			SessionID: sessionID,
		},
	}
}

// TestDeletingARunOfASleepingAgentAbortsOnceReady keeps the finalizer until
// the woken Agent's session is aborted and deleted.
func TestDeletingARunOfASleepingAgentAbortsOnceReady(t *testing.T) {
	h := newHarness(t, deletedRun())

	if result := h.reconcile(); result.RequeueAfter == 0 {
		t.Fatal("finalizer was not requeued while the Agent wakes")
	}
	if h.current() == nil {
		t.Fatal("finalizer released the run before aborting its session")
	}

	h.gateway.ready.Store(true)
	h.reconcile()
	if h.current() != nil {
		t.Fatal("finalizer still holds the run")
	}
	calls := []string{
		"POST /api/opencode/agent/session/" + sessionID + "/abort",
		"DELETE /api/opencode/agent/session/" + sessionID,
	}
	for _, call := range calls {
		if !h.gateway.called(call) {
			t.Fatalf("finalizer did not call %s", call)
		}
	}
}

// TestSessionCreateRetriesOnlyUndeliveredCalls retries a session create the
// gateway could not deliver to the Agent, and fails the run rather than make a
// second session when the Agent may already have made one.
func TestSessionCreateRetriesOnlyUndeliveredCalls(t *testing.T) {
	cases := map[string]bool{
		apiutil.AgentUnreachableCode: true,
		"session_persistence_failed": false,
		"proxy_error":                false,
	}
	for code, retried := range cases {
		t.Run(code, func(t *testing.T) {
			h := newHarness(t, pendingRun(time.Now()))
			h.gateway.ready.Store(true)
			h.gateway.createFailure.Store(&code)
			h.reconcile()
			h.gateway.createFailure.Store(nil)
			h.reconcile()

			run := h.current()
			creates := h.gateway.count("POST /api/opencode/agent/session")
			switch {
			case retried && (run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || creates != 2):
				t.Fatalf("phase %q after %d creates, want Running after a retry", run.Status.Phase, creates)
			case !retried && (run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseFailed || creates != 1):
				t.Fatalf("phase %q after %d creates, want Failed without another create", run.Status.Phase, creates)
			}
		})
	}
}
