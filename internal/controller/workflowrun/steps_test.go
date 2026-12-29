package workflowrun

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// notification is one synthetic message OpenCode admitted.
type notification struct {
	session string
	body    gatewayapi.SessionSyntheticJSONRequestBody
}

// SessionSyntheticWithResponse keeps the first admission of each id, as
// OpenCode does.
func (a *v2Agent) SessionSyntheticWithResponse(_ context.Context, _ string, sessionID gatewayapi.OpencodeSessionID, body gatewayapi.SessionSyntheticJSONRequestBody, _ ...gatewayapi.RequestEditorFn) (*gatewayapi.SessionSyntheticResp, error) {
	a.synthetics++
	if a.deleted {
		return &gatewayapi.SessionSyntheticResp{HTTPResponse: reply(http.StatusNotFound)}, nil
	}
	admitted := slices.ContainsFunc(a.notifications, func(n notification) bool { return *n.body.Id == *body.Id })
	if !admitted {
		a.notifications = append(a.notifications, notification{session: sessionID, body: body})
	}
	if a.loseSynthetic {
		a.loseSynthetic = false
		return nil, errors.New("connection reset")
	}
	return &gatewayapi.SessionSyntheticResp{HTTPResponse: reply(http.StatusOK)}, nil
}

// scriptTemplate is an Agent's step template as far as compiling needs it.
var scriptTemplate = &wfv1.WorkflowTemplate{
	Spec: wfv1.WorkflowSpec{
		Templates: []wfv1.Template{{Name: string(agentzv1alpha1.StepKindScript)}},
	},
}

func (h *harness) stepRun(parent *agentzv1alpha1.WorkflowRun) *agentzv1alpha1.StepRun {
	h.t.Helper()
	run, err := steps.ForWorkflow(h.t.Context(), h.r.Client, parent)
	if err != nil {
		h.t.Fatal(err)
	}
	if run == nil {
		run = steps.WorkflowOwner(parent)
		run.UID = "steps-" + parent.UID
		if err := h.r.Create(h.t.Context(), run); err != nil {
			h.t.Fatal(err)
		}
	}
	return run
}

// batch submits one batch of steps for the run, all running.
func (h *harness) batch(run *agentzv1alpha1.WorkflowRun, names ...string) *wfv1.Workflow {
	h.t.Helper()
	b := steps.Batch{Key: "fetch", Rationale: "fetch sources"}
	for _, name := range names {
		b.Steps = append(b.Steps, steps.Step{
			Name:    name,
			Node:    "collect",
			Kind:    agentzv1alpha1.StepKindScript,
			Script:  gatewayapi.StepScript{Interpreter: "bash", Source: "echo " + name},
			Timeout: 60,
		})
	}
	wf := steps.Compile(h.stepRun(run), "acme", b, scriptTemplate, "")
	if err := h.r.Create(h.t.Context(), wf); err != nil {
		h.t.Fatal(err)
	}
	for _, name := range names {
		h.step(wf, name, wfv1.NodeRunning)
	}
	return wf
}

// step moves one step's Argo node to phase.
func (h *harness) step(wf *wfv1.Workflow, name string, phase wfv1.NodePhase) {
	h.t.Helper()
	if err := h.r.Get(h.t.Context(), client.ObjectKeyFromObject(wf), wf); err != nil {
		h.t.Fatal(err)
	}
	if wf.Status.Nodes == nil {
		wf.Status.Nodes = wfv1.Nodes{}
	}
	id := wf.Name + "-" + name
	node := wfv1.NodeStatus{ID: id, Name: wf.Name + "." + name, Phase: phase}
	if phase.Fulfilled(nil) {
		node.FinishedAt = metav1.Now()
	}
	wf.Status.Nodes[id] = node
	if err := h.r.Update(h.t.Context(), wf); err != nil {
		h.t.Fatal(err)
	}
}

// mustReconcile runs one reconciliation that must succeed and returns the
// stored run.
func (h *harness) mustReconcile() *agentzv1alpha1.WorkflowRun {
	h.t.Helper()
	run, err := h.reconcile()
	if err != nil {
		h.t.Fatal(err)
	}
	return run
}

func deliveries(run *agentzv1alpha1.WorkflowRun) map[string]agentzv1alpha1.StepDeliveryState {
	states := map[string]agentzv1alpha1.StepDeliveryState{}
	for _, d := range run.Status.Deliveries {
		states[d.Step] = d.State
	}
	return states
}

// TestStepNotifiedOnce delivers each finished step once into the run's
// session, retrying a lost response under the same message id.
func TestStepNotifiedOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	h.idle(gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded, nil)
	wf := h.batch(run, "a", "b")

	run = h.mustReconcile()
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || h.agent.synthetics != 0 {
		t.Fatalf("phase %q with %d notifications while steps run", run.Status.Phase, h.agent.synthetics)
	}

	h.step(wf, "a", wfv1.NodeSucceeded)
	run = h.mustReconcile()
	if len(h.agent.notifications) != 1 || deliveries(run)[wf.Name+".a"] != agentzv1alpha1.StepDeliveryNotified {
		t.Fatalf("notifications %d, ledger %v", len(h.agent.notifications), run.Status.Deliveries)
	}
	first := h.agent.notifications[0]
	queued := first.session == run.Status.SessionID &&
		*first.body.Delivery == gatewayapi.OpencodeSessionInboxDeliveryQueue
	if !queued {
		t.Fatalf("notification = %+v %q", first, first.body.Text)
	}
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
		t.Fatalf("phase %q while b runs", run.Status.Phase)
	}

	h.agent.loseSynthetic = true
	h.step(wf, "b", wfv1.NodeFailed)
	run, err := h.reconcile()
	if err == nil || deliveries(run)[wf.Name+".b"] != agentzv1alpha1.StepDeliveryPending {
		t.Fatalf("lost notification: err %v, ledger %v", err, run.Status.Deliveries)
	}
	run = h.mustReconcile()
	notified := deliveries(run)[wf.Name+".b"] == agentzv1alpha1.StepDeliveryNotified
	if h.agent.synthetics != 3 || len(h.agent.notifications) != 2 || !notified {
		t.Fatalf("sent %d, admitted %d, ledger %v", h.agent.synthetics, len(h.agent.notifications), run.Status.Deliveries)
	}

	// With everything delivered, only the run's outcome is missing.
	run = h.mustReconcile()
	running := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseRunning
	if h.agent.synthetics != 4 || len(h.resumes()) != 1 || !running {
		t.Fatalf("sent %d, resumed %d, phase %q once everything was delivered", h.agent.synthetics, len(h.resumes()), run.Status.Phase)
	}
}

// TestNotificationNamesAttempts names a retried step with its attempt.
func TestNotificationNamesAttempts(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	h.idle(gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded, nil)
	first := h.batch(run, "a")
	h.step(first, "a", wfv1.NodeFailed)
	h.mustReconcile()
	retry := steps.Batch{
		Key:       "retry",
		Rationale: "retry a",
		Steps: []steps.Step{{
			Name:    "a",
			Node:    "collect",
			Kind:    agentzv1alpha1.StepKindScript,
			Script:  gatewayapi.StepScript{Interpreter: "bash", Source: "true"},
			Timeout: 60,
			RetryOf: first.Name + ".a",
		}},
	}
	second := steps.Compile(h.stepRun(run), "acme", retry, scriptTemplate, "")
	if err := h.r.Create(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	h.step(second, "a", wfv1.NodeSucceeded)
	h.mustReconcile()
	if len(h.agent.notifications) != 2 {
		t.Fatalf("notifications %d", len(h.agent.notifications))
	}
	body := h.agent.notifications[1].body
	listed := strings.Contains(body.Text, "\n- a #2 [Succeeded] "+second.Name+".a\n")
	if !listed || *body.Description != "a #2 finished" {
		t.Fatalf("notification %q (%s), want the second attempt of a", body.Text, *body.Description)
	}
}

// TestBusySessionHoldsNotifications never interrupts a turn. Steps that
// finish meanwhile reach the session together once it settles.
func TestBusySessionHoldsNotifications(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	wf := h.batch(run, "a", "b")
	h.agent.active[run.Status.SessionID] = true
	h.step(wf, "a", wfv1.NodeSucceeded)
	h.mustReconcile()
	h.step(wf, "b", wfv1.NodeSucceeded)
	if run = h.mustReconcile(); h.agent.synthetics != 0 || len(run.Status.Deliveries) != 0 {
		t.Fatalf("notified a working session: %d, ledger %v", h.agent.synthetics, run.Status.Deliveries)
	}
	h.agent.active[run.Status.SessionID] = false
	h.idle(gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded, nil)
	run = h.mustReconcile()
	if len(h.agent.notifications) != 1 || run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
		t.Fatalf("notifications %d, phase %q", len(h.agent.notifications), run.Status.Phase)
	}
	states := deliveries(run)
	notified := states[wf.Name+".a"] == agentzv1alpha1.StepDeliveryNotified
	if !notified || states[wf.Name+".b"] != agentzv1alpha1.StepDeliveryNotified {
		t.Fatalf("ledger %v, want both steps in the one notification", run.Status.Deliveries)
	}
}

// TestRestartResendsClaimedNotification resends a notification a previous
// manager claimed but may not have sent, under the claimed id.
func TestRestartResendsClaimedNotification(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	h.idle(gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded, nil)
	wf := h.batch(run, "a")
	h.step(wf, "a", wfv1.NodeSucceeded)
	h.patch(run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.Deliveries = []agentzv1alpha1.StepDelivery{{
			Step:    wf.Name + ".a",
			State:   agentzv1alpha1.StepDeliveryPending,
			Message: "msg_claimed",
		}}
	})
	run = h.mustReconcile()
	resent := len(h.agent.notifications) == 1 && *h.agent.notifications[0].body.Id == "msg_claimed"
	if !resent || deliveries(run)[wf.Name+".a"] != agentzv1alpha1.StepDeliveryNotified {
		t.Fatalf("notifications %+v, ledger %v", h.agent.notifications, run.Status.Deliveries)
	}
}

// TestInlineStepIsNeverNotified loses the race to wait_steps, which
// claims the step between the reconciler's read and its write.
func TestInlineStepIsNeverNotified(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	h.idle(gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded, nil)
	wf := h.batch(run, "a")
	h.step(wf, "a", wfv1.NodeSucceeded)
	raced := false
	h.r.Client = interceptor.NewClient(h.cluster, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if !raced {
				raced = true
				current := &agentzv1alpha1.WorkflowRun{}
				if err := c.Get(ctx, h.key, current); err != nil {
					return err
				}
				current.Status.Deliveries = append(current.Status.Deliveries, agentzv1alpha1.StepDelivery{
					Step:  wf.Name + ".a",
					State: agentzv1alpha1.StepDeliveryInline,
				})
				if err := c.Status().Update(ctx, current); err != nil {
					return err
				}
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	run = h.mustReconcile()
	notified := len(h.agent.notifications) - len(h.resumes())
	if !raced || notified != 0 || deliveries(run)[wf.Name+".a"] != agentzv1alpha1.StepDeliveryInline {
		t.Fatalf("raced %v, notified %d, ledger %v", raced, notified, run.Status.Deliveries)
	}
	if len(h.resumes()) != 1 {
		t.Fatalf("resumed %d times with nothing outstanding", len(h.resumes()))
	}
}

// TestRestartedAgentWakesOnNextStep keeps a run whose turn died with its pod
// open while steps run, and wakes it with the next result.
func TestRestartedAgentWakesOnNextStep(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	wf := h.batch(run, "a")
	h.idle(gatewayapi.OpencodeSessionMessageIdleOutcomeInterrupted, nil)
	for range 2 {
		if run = h.mustReconcile(); run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
			t.Fatalf("phase %q while a step runs", run.Status.Phase)
		}
	}
	h.step(wf, "a", wfv1.NodeSucceeded)
	run = h.mustReconcile()
	if len(h.agent.notifications) != 1 || run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
		t.Fatalf("notifications %d, phase %q", len(h.agent.notifications), run.Status.Phase)
	}
}

type capacityCase struct {
	// queued and admitted are how long ago the only step reached the queue and
	// got capacity. It is still queued without admitted.
	queued, admitted time.Duration
	unreachable      bool
	want             agentzv1alpha1.WorkflowRunPhase
}

// TestQueuedTimeIsNotCounted reconciles a run for the first time an hour after it
// started, as after a manager outage. Only its time with capacity counts toward
// its timeout, whether or not its conversation can be reached.
func TestQueuedTimeIsNotCounted(t *testing.T) {
	t.Parallel()
	running, failed := agentzv1alpha1.WorkflowRunPhaseRunning, agentzv1alpha1.WorkflowRunPhaseFailed
	cases := map[string]capacityCase{
		"still queued":                       {queued: time.Hour, want: running},
		"admitted within the timeout":        {queued: time.Hour, admitted: 30 * time.Second, want: running},
		"admitted longer than the timeout":   {queued: time.Hour, admitted: 90 * time.Second, want: failed},
		"queued after longer than a timeout": {queued: 50 * time.Minute, want: failed},
		"queued during a control plane outage": {
			queued:      time.Hour,
			unreachable: true,
			want:        running,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t, &agentzv1alpha1.WorkflowRun{
				ObjectMeta: metav1.ObjectMeta{Name: "run"},
				Spec:       agentzv1alpha1.WorkflowRunSpec{TimeoutSeconds: 60},
			})
			run := h.start()
			h.agent.active[run.Status.SessionID] = true
			ago := func(d time.Duration) metav1.Time { return metav1.NewTime(time.Now().Add(-d)) }
			h.patch(run, func(status *agentzv1alpha1.WorkflowRunStatus) { status.StartedAt = new(ago(time.Hour)) })
			key := h.gatedBatch("fetch", "a")
			h.queuedSince(key, "a", ago(tc.queued))
			if tc.admitted != 0 {
				h.admit(key, "a", ago(tc.admitted))
			}
			switch {
			case tc.unreachable:
				run.Spec.Delivery = &agentzv1alpha1.WorkflowDelivery{}
				h.r.GatewayClient = &unreachableGateway{ClientWithResponsesInterface: h.r.GatewayClient}
				if _, err := h.r.reconcileDelivery(t.Context(), run); err == nil {
					t.Fatal("delivered without a control plane")
				}
			default:
				h.mustReconcile()
			}
			if err := h.r.Get(t.Context(), h.key, run); err != nil {
				t.Fatal(err)
			}
			if run.Status.Phase != tc.want {
				t.Fatalf("phase %q, want %q: %s", run.Status.Phase, tc.want, run.Status.Message)
			}
		})
	}
}

type timeoutStage struct {
	name  string
	enter func()
	lasts time.Duration
	// left is how much of its timeout the run has on entering the stage, which
	// uses it up unless it is paused.
	left   time.Duration
	paused bool
}

// TestRestartsKeepTheRemainingTimeout takes a run from waking its Agent to its
// last step. The manager is down for every transition, and a new one must find
// exactly the time the run has left.
func TestRestartsKeepTheRemainingTimeout(t *testing.T) {
	t.Parallel()
	const timeout, down = time.Minute, 2 * time.Second
	timeline := func(h *harness, key *client.ObjectKey) []timeoutStage {
		ctx := h.t.Context()
		node := func(task string, change func(*wfv1.NodeStatus)) {
			wf, id := &wfv1.Workflow{}, key.Name+"-"+task
			if err := h.r.Get(ctx, *key, wf); err != nil {
				h.t.Fatal(err)
			}
			current := wf.Status.Nodes[id]
			change(&current)
			wf.Status.Nodes[id] = current
			if err := h.r.Update(ctx, wf); err != nil {
				h.t.Fatal(err)
			}
		}
		run := func(task string) func() {
			return func() { node(task, func(n *wfv1.NodeStatus) { n.Phase = wfv1.NodeRunning }) }
		}
		finish := func(task string) func() {
			return func() {
				node(task, func(n *wfv1.NodeStatus) { n.Phase, n.FinishedAt = wfv1.NodeSucceeded, metav1.Now() })
				pod := metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name + "-script-" + task}
				workload := metav1.ObjectMeta{Namespace: key.Namespace, Name: "pod-" + pod.Name}
				for _, obj := range []client.Object{&corev1.Pod{ObjectMeta: pod}, &kueue.Workload{ObjectMeta: workload}} {
					if err := h.r.Delete(ctx, obj); err != nil {
						h.t.Fatal(err)
					}
				}
			}
		}
		admit := func(task string) func() { return func() { h.admit(*key, task, metav1.Now()) } }
		return []timeoutStage{
			{
				name:  "waking",
				enter: func() { h.agent.asleep = true },
				lasts: 40 * time.Second,
				left:  timeout,
			},
			// The run starts, with a timeout of its own, once the manager is back.
			{
				name:  "started",
				enter: func() { h.agent.asleep = false },
				lasts: 12 * time.Second,
				left:  timeout + down,
			},
			{
				name:  "submitted",
				enter: func() { *key = h.gatedBatch("fetch", "a", "b") },
				lasts: 5 * time.Second,
				left:  50 * time.Second,
			},
			{
				name: "both queued",
				enter: func() {
					h.queuedSince(*key, "a", metav1.Now())
					h.queuedSince(*key, "b", metav1.Now())
				},
				lasts:  100 * time.Second,
				paused: true,
			},
			{
				name:  "one starting, one queued",
				enter: admit("a"),
				lasts: 5 * time.Second,
				left:  45 * time.Second,
			},
			{
				name:  "one running, one queued",
				enter: run("a"),
				lasts: 10 * time.Second,
				left:  40 * time.Second,
			},
			{
				name:   "one finished, one queued",
				enter:  finish("a"),
				lasts:  200 * time.Second,
				paused: true,
			},
			{
				name:  "last starting",
				enter: admit("b"),
				lasts: 10 * time.Second,
				left:  30 * time.Second,
			},
			{
				name:  "last running",
				enter: run("b"),
				lasts: 5 * time.Second,
				left:  20 * time.Second,
			},
			{name: "all finished", enter: finish("b"), left: 15 * time.Second},
		}
	}
	for last, stage := range timeline(&harness{t: t}, nil) {
		t.Run(stage.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				h := newHarness(t, &agentzv1alpha1.WorkflowRun{
					ObjectMeta: metav1.ObjectMeta{Name: "run"},
					Spec:       agentzv1alpha1.WorkflowRunSpec{TimeoutSeconds: int32(timeout / time.Second)},
				})
				var key client.ObjectKey
				reconcile := func() *agentzv1alpha1.WorkflowRun {
					t.Helper()
					if key.Name != "" {
						h.reconcileBatch(key)
					}
					run := h.mustReconcile()
					if run.Status.SessionID != "" {
						h.agent.active[run.Status.SessionID] = true
					}
					return run
				}
				for i, s := range timeline(h, &key)[:last+1] {
					s.enter()
					time.Sleep(down)
					h.r = &Reconciler{
						ReadRevision:  h.r.ReadRevision,
						Client:        h.cluster,
						APIReader:     h.cluster,
						GatewayClient: h.agent,
						TokenPath:     h.r.TokenPath,
					}
					// Admitting the run takes more than one reconciliation.
					for range 3 {
						reconcile()
					}
					if i < last {
						time.Sleep(s.lasts - down)
						reconcile()
					}
				}

				elapsed := stage.left - down
				if stage.paused {
					elapsed = time.Hour
				}
				time.Sleep(elapsed)
				run := reconcile()
				if run.Status.Phase.Terminal() {
					t.Fatalf("ended with time left: %s", run.Status.Message)
				}
				if stage.paused {
					return
				}
				time.Sleep(time.Second)
				run = reconcile()
				ready := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
				failed := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseFailed
				if !failed || ready.Reason != agentzv1alpha1.WorkflowRunReasonTimedOut {
					t.Fatalf("phase %q (%s) after its timeout", run.Status.Phase, ready.Reason)
				}
			})
		})
	}
}

type unreachableGateway struct {
	gatewayapi.ClientWithResponsesInterface
}

// DeliverWorkflowSessionWithResponse simulates an unreachable gateway during delivery.
func (*unreachableGateway) DeliverWorkflowSessionWithResponse(context.Context, string, string, string, ...gatewayapi.RequestEditorFn) (*gatewayapi.DeliverWorkflowSessionResp, error) {
	return nil, errors.New("connection refused")
}

// TestNotificationSummarizesResults shows each step's outputs and the start of
// its result, within a budget for the whole message.
func TestNotificationSummarizesResults(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	run := h.start()
	h.idle(gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded, nil)
	b := steps.Batch{Key: "fetch", Rationale: "fetch sources"}
	for i := range 20 {
		b.Steps = append(b.Steps, steps.Step{
			Name:    fmt.Sprintf("s%02d", i),
			Node:    "collect",
			Kind:    agentzv1alpha1.StepKindScript,
			Script:  gatewayapi.StepScript{Interpreter: "bash", Source: "echo"},
			Outputs: []gatewayapi.StepOutput{{Name: "report", Type: gatewayapi.StepOutputTypeFile}},
			Timeout: 60,
		})
	}
	wf := steps.Compile(h.stepRun(run), "acme", b, scriptTemplate, "")
	wf.Status.Nodes = wfv1.Nodes{}
	result := strings.Repeat("\u00e9", 400)
	for _, step := range b.Steps {
		id := wf.Name + "-" + step.Name
		wf.Status.Nodes[id] = wfv1.NodeStatus{
			ID:         id,
			Name:       wf.Name + "." + step.Name,
			Phase:      wfv1.NodeSucceeded,
			FinishedAt: metav1.Now(),
			Outputs: &wfv1.Outputs{
				Parameters: []wfv1.Parameter{{Name: "result", Value: wfv1.AnyStringPtr(result)}},
			},
		}
	}
	if err := h.r.Create(t.Context(), wf); err != nil {
		t.Fatal(err)
	}

	h.mustReconcile()
	if len(h.agent.notifications) != 1 {
		t.Fatalf("notifications %d", len(h.agent.notifications))
	}
	text := h.agent.notifications[0].body.Text
	shown := strings.Count(text, "... (truncated, use get_steps)")
	hidden := strings.Count(text, "result: not shown, use get_steps")
	refs := strings.Count(text, "/report\n")
	listed := strings.Contains(text, "  outputs: "+wf.Name+".s07/report\n")
	if !listed || refs != 20 || shown == 0 || hidden == 0 || shown+hidden != 20 {
		t.Fatalf("outputs %d, shown %d, hidden %d in %q", refs, shown, hidden, text)
	}
	if !utf8.ValidString(text) || len(text) > 2*steps.SummaryBudget {
		t.Fatalf("notification of %d bytes is not bounded valid UTF-8", len(text))
	}
}

// TestReportBeatsResume never resumes a run whose agent reported its outcome
// between the reconciler's read and its claim.
func TestReportBeatsResume(t *testing.T) {
	t.Parallel()
	h := newHarness(t, &agentzv1alpha1.WorkflowRun{ObjectMeta: metav1.ObjectMeta{Name: "run"}})
	h.start()
	h.idle(gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded, nil)
	raced := false
	h.r.Client = interceptor.NewClient(h.cluster, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if !raced {
				raced = true
				current := &agentzv1alpha1.WorkflowRun{}
				if err := c.Get(ctx, h.key, current); err != nil {
					return err
				}
				current.Status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
				if err := c.Status().Update(ctx, current); err != nil {
					return err
				}
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	run := h.mustReconcile()
	succeeded := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseSucceeded
	if !raced || len(h.resumes()) != 0 || len(run.Status.Resumes) != 0 || !succeeded {
		t.Fatalf("raced %v, sent %d resumes, status %+v", raced, len(h.resumes()), run.Status)
	}
}
