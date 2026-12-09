package workflowrun

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
	namespace     = "ws"
	sessionID     = "ses_1"
	createSession = "POST /api/opencode/agent/session"
	abortSession  = "POST /api/opencode/agent/session/" + sessionID + "/abort"
	deleteSession = "DELETE /api/opencode/agent/session/" + sessionID
)

// fakeGateway stands in for the gateway's OpenCode proxy, which refuses
// traffic with 409 agent_not_ready until the Agent is ready.
type fakeGateway struct {
	mu    sync.Mutex
	ready bool
	// createFailure, when set, is the code of a 502 for session creates.
	createFailure string
	calls         map[string]int
}

func (g *fakeGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	call := r.Method + " " + r.URL.Path
	g.calls[call]++
	w.Header().Set("Content-Type", "application/json")
	switch {
	case !g.ready:
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(gatewayapi.Error{Code: apiutil.AgentNotReadyCode})
	case call == createSession && g.createFailure != "":
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(gatewayapi.Error{Code: g.createFailure, Message: "session create failed"})
	case call == createSession:
		_ = json.NewEncoder(w).Encode(map[string]string{"id": sessionID})
	case call == "POST /api/opencode/agent/session/"+sessionID+"/prompt_async":
		w.WriteHeader(http.StatusNoContent)
	case call == "GET /api/opencode/agent/session/status":
		_ = json.NewEncoder(w).Encode(map[string]any{})
	default:
		_ = json.NewEncoder(w).Encode(true)
	}
}

func (g *fakeGateway) set(ready bool, createFailure string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ready, g.createFailure = ready, createFailure
}

func (g *fakeGateway) count(call string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls[call]
}

type harness struct {
	r       *Reconciler
	run     *agentzv1alpha1.WorkflowRun
	gateway *fakeGateway
}

// timeoutCase reconciles run once; message is the timeout failure it must
// get, or empty when it must stay live.
type timeoutCase struct {
	run     *agentzv1alpha1.WorkflowRun
	ready   bool
	message string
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
	gateway := &fakeGateway{calls: map[string]int{}}
	server := httptest.NewTestServer(t, gateway)
	gatewayClient, err := gatewayapi.NewClientWithResponses(server.URL, gatewayapi.WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return &harness{r: &Reconciler{Client: c, GatewayClient: gatewayClient, TokenPath: token}, run: run, gateway: gateway}
}

func (h *harness) reconcile(t *testing.T) ctrl.Result {
	t.Helper()
	result, err := h.r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(h.run)})
	if err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	return result
}

// current returns the stored run, or nil once its finalizer released it.
func (h *harness) current(t *testing.T) *agentzv1alpha1.WorkflowRun {
	t.Helper()
	run := &agentzv1alpha1.WorkflowRun{}
	err := h.r.Get(t.Context(), client.ObjectKeyFromObject(h.run), run)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func pendingRun(created time.Time) *agentzv1alpha1.WorkflowRun {
	return &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(created)},
		Status:     agentzv1alpha1.WorkflowRunStatus{Phase: agentzv1alpha1.WorkflowRunPhasePending},
	}
}

func runningRun(created, started time.Time) *agentzv1alpha1.WorkflowRun {
	return &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(created)},
		Status: agentzv1alpha1.WorkflowRunStatus{
			Phase:     agentzv1alpha1.WorkflowRunPhaseRunning,
			SessionID: sessionID,
			StartedAt: &metav1.Time{Time: started},
		},
	}
}

func TestPendingRunWaitsForItsAgentToWake(t *testing.T) {
	h := newHarness(t, pendingRun(time.Now()))

	if result := h.reconcile(t); result.RequeueAfter == 0 {
		t.Fatal("waiting run was not requeued")
	}
	run := h.current(t)
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhasePending || h.gateway.count(createSession) != 1 {
		t.Fatalf("waiting run = phase %q, want Pending after asking for a session, which wakes the Agent", run.Status.Phase)
	}

	h.gateway.set(true, "")
	h.reconcile(t)
	run = h.current(t)
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || run.Status.SessionID != sessionID {
		t.Fatalf("woken run = phase %q session %q, want Running with %q", run.Status.Phase, run.Status.SessionID, sessionID)
	}
}

// TestRunTimeout times the wait for the Agent from creation and execution from
// the start, so a slow wake doesn't eat into execution.
func TestRunTimeout(t *testing.T) {
	now := time.Now()
	cases := map[string]timeoutCase{
		"Agent still waking": {run: pendingRun(now.Add(-time.Minute))},
		"Agent never wakes": {
			run:     pendingRun(now.Add(-2 * time.Hour)),
			message: "workflow run timed out waiting for its Agent to become ready",
		},
		"slow wake": {run: runningRun(now.Add(-2*time.Hour), now)},
		"execution runs over": {
			run:     runningRun(now.Add(-3*time.Hour), now.Add(-2*time.Hour)),
			ready:   true,
			message: "workflow run timed out",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, tc.run)
			h.gateway.set(tc.ready, "")
			h.reconcile(t)
			run := h.current(t)
			if tc.message == "" && run.Status.Phase.Terminal() {
				t.Fatalf("run = phase %q message %q, want it still live", run.Status.Phase, run.Status.Message)
			}
			if tc.message == "" {
				return
			}
			if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseFailed || run.Status.Message != tc.message {
				t.Fatalf("run = phase %q message %q, want Failed with %q", run.Status.Phase, run.Status.Message, tc.message)
			}
		})
	}
}

// TestDeletingARunOfASleepingAgentAbortsOnceReady keeps the finalizer until
// the woken Agent's session is aborted and deleted.
func TestDeletingARunOfASleepingAgentAbortsOnceReady(t *testing.T) {
	run := runningRun(time.Now(), time.Now())
	run.DeletionTimestamp = new(metav1.Now())
	h := newHarness(t, run)

	if result := h.reconcile(t); result.RequeueAfter == 0 || h.current(t) == nil {
		t.Fatal("finalizer released the run before aborting its session")
	}

	h.gateway.set(true, "")
	h.reconcile(t)
	if h.current(t) != nil {
		t.Fatal("finalizer still holds the run")
	}
	if h.gateway.count(abortSession) == 0 || h.gateway.count(deleteSession) == 0 {
		t.Fatal("finalizer did not abort and delete the session")
	}
}

// TestSessionCreateRetriesOnlyUndeliveredCalls retries a session create the
// gateway could not deliver to the Agent, and fails the run rather than make a
// second session when the Agent may already have made one.
func TestSessionCreateRetriesOnlyUndeliveredCalls(t *testing.T) {
	cases := map[string]bool{
		apiutil.AgentUnreachableCode: true,
		"session_persistence_failed": false,
	}
	for code, retried := range cases {
		t.Run(code, func(t *testing.T) {
			h := newHarness(t, pendingRun(time.Now()))
			h.gateway.set(true, code)
			h.reconcile(t)
			h.gateway.set(true, "")
			h.reconcile(t)

			phase := h.current(t).Status.Phase
			creates := h.gateway.count(createSession)
			switch {
			case retried && (phase != agentzv1alpha1.WorkflowRunPhaseRunning || creates != 2):
				t.Fatalf("phase %q after %d creates, want Running after a retry", phase, creates)
			case !retried && (phase != agentzv1alpha1.WorkflowRunPhaseFailed || creates != 1):
				t.Fatalf("phase %q after %d creates, want Failed without another create", phase, creates)
			}
		})
	}
}
