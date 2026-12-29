package workflow

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestListRunsCoversEveryTrigger lists a workflow's runs of every trigger,
// newest first with their stage counts, and filters them by trigger.
func TestListRunsCoversEveryTrigger(t *testing.T) {
	now := time.Now()
	run := func(name string, age time.Duration, mutate func(*agentzv1alpha1.WorkflowRun)) *agentzv1alpha1.WorkflowRun {
		run := &agentzv1alpha1.WorkflowRun{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				Namespace:         "tenant",
				CreationTimestamp: metav1.NewTime(now.Add(-age)),
			},
			Spec: agentzv1alpha1.WorkflowRunSpec{
				AgentName:    "agent",
				WorkflowName: "triage",
				Definition: apiextensionsv1.JSON{
					Raw: []byte(`{"nodes":[{"name":"fetch"},{"name":"branch"},{"name":"report"},{"name":"notify"}]}`),
				},
			},
		}
		mutate(run)
		return run
	}
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	k8s := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		run("nightly-1", 3*time.Minute, func(run *agentzv1alpha1.WorkflowRun) {
			run.Spec.ScheduleRef = &corev1.LocalObjectReference{Name: "nightly"}
			run.Status.Nodes = []agentzv1alpha1.WorkflowRunNodeStatus{
				{Name: "fetch", Phase: agentzv1alpha1.WorkflowRunNodePhaseSucceeded},
				{Name: "branch", Phase: agentzv1alpha1.WorkflowRunNodePhaseSkipped},
				{Name: "report", Phase: agentzv1alpha1.WorkflowRunNodePhaseFailed},
				{Name: "notify", Phase: agentzv1alpha1.WorkflowRunNodePhaseCanceled},
			}
		}),
		run("triage-hook", 2*time.Minute, func(run *agentzv1alpha1.WorkflowRun) {
			run.Annotations = map[string]string{
				agentzv1alpha1.WorkflowRunAnnotationWebhookAPIKeyID: "key-1",
			}
			run.Status.Nodes = []agentzv1alpha1.WorkflowRunNodeStatus{
				{Name: "fetch", Phase: agentzv1alpha1.WorkflowRunNodePhaseSucceeded},
				{Name: "branch", Phase: agentzv1alpha1.WorkflowRunNodePhaseUnacked},
				{Name: "report", Phase: agentzv1alpha1.WorkflowRunNodePhaseRunning},
			}
		}),
		run("triage-eval", time.Minute, func(run *agentzv1alpha1.WorkflowRun) {
			run.Labels = map[string]string{
				agentzv1alpha1.WorkflowRunLabelEvaluation: "evaluation-1",
			}
			run.Spec.Definition.Raw = []byte(`{"nodes":[{"name":"fetch"},{"name":"report"}]}`)
			run.Status.Nodes = []agentzv1alpha1.WorkflowRunNodeStatus{
				{Name: "fetch", Phase: agentzv1alpha1.WorkflowRunNodePhaseSucceeded},
			}
		}),
		run("triage-manual", 30*time.Second, func(*agentzv1alpha1.WorkflowRun) {}),
		run("other-workflow", 0, func(run *agentzv1alpha1.WorkflowRun) {
			run.Spec.WorkflowName = "other"
		}),
	).Build()

	list := func(params gatewayapi.ListWorkflowRunsParams) []gatewayapi.WorkflowRunSummary {
		t.Helper()
		undelivered := func(d *agentzv1alpha1.WorkflowDelivery) bool { return d == nil }
		runs, _, err := ListRuns(t.Context(), k8s, "tenant", "agent", "triage", params, 50, 0, undelivered)
		if err != nil {
			t.Fatal(err)
		}
		items := make([]gatewayapi.WorkflowRunSummary, len(runs))
		for i, run := range runs {
			items[i] = RunSummary(run)
		}
		return items
	}

	all := list(gatewayapi.ListWorkflowRunsParams{})
	got := make([]string, 0, len(all))
	for _, item := range all {
		got = append(got, item.Name+":"+string(item.TriggerType))
	}
	want := []string{
		"triage-manual:Manual",
		"triage-eval:Evaluation",
		"triage-hook:Webhook",
		"nightly-1:Schedule",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("runs = %v, want %v", got, want)
	}

	counts := []gatewayapi.WorkflowRunStageCounts{
		{Total: 4},
		{Total: 2, Succeeded: 1},
		{Total: 4, Running: 1, Succeeded: 1, Unacked: 1},
		{Total: 4, Succeeded: 1, Failed: 1, Skipped: 1, Canceled: 1},
	}
	for i, want := range counts {
		if got := all[i].StageCounts; got != want {
			t.Errorf("%s stage counts = %+v, want %+v", all[i].Name, got, want)
		}
	}

	triggers := map[gatewayapi.WorkflowRunTriggerType]string{
		gatewayapi.WorkflowRunTriggerTypeSchedule:   "nightly-1",
		gatewayapi.WorkflowRunTriggerTypeWebhook:    "triage-hook",
		gatewayapi.WorkflowRunTriggerTypeEvaluation: "triage-eval",
		gatewayapi.WorkflowRunTriggerTypeManual:     "triage-manual",
	}
	for trigger, name := range triggers {
		items := list(gatewayapi.ListWorkflowRunsParams{TriggerType: &trigger})
		if len(items) != 1 || items[0].Name != name {
			t.Errorf("trigger %s lists %+v, want only %s", trigger, items, name)
		}
	}
}

// TestLatestRunsPicksNewestVisibleRunPerWorkflow hides runs delivered to chats
// the caller cannot see and agents outside the destinations.
func TestLatestRunsPicksNewestVisibleRunPerWorkflow(t *testing.T) {
	now := time.Now()
	run := func(name, agent, workflow string, age time.Duration, delivery *agentzv1alpha1.WorkflowDelivery) *agentzv1alpha1.WorkflowRun {
		return &agentzv1alpha1.WorkflowRun{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				Namespace:         "tenant",
				CreationTimestamp: metav1.NewTime(now.Add(-age)),
			},
			Spec: agentzv1alpha1.WorkflowRunSpec{
				AgentName:    agent,
				WorkflowName: workflow,
				Delivery:     delivery,
			},
		}
	}
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	k8s := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		run("triage-old", "a", "triage", 2*time.Hour, nil),
		run("triage-new", "a", "triage", time.Hour, nil),
		run("triage-gone-chat", "a", "triage", time.Minute, &agentzv1alpha1.WorkflowDelivery{SessionID: "gone", Generation: 1}),
		run("report-chat", "a", "report", time.Minute, &agentzv1alpha1.WorkflowDelivery{SessionID: "chat", Generation: 2}),
		run("report-stale-chat", "a", "report", 0, &agentzv1alpha1.WorkflowDelivery{SessionID: "chat", Generation: 1}),
		run("same-name-b", "b", "triage", 0, nil),
		run("hidden-agent", "c", "triage", 0, nil),
	).Build()

	runs, err := LatestRuns(t.Context(), k8s, "tenant", map[string]map[string]int64{
		"a": {"chat": 2},
		"b": {},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[Key]string{}
	for key, run := range runs {
		got[key] = run.Name
	}
	want := map[Key]string{
		{AgentName: "a", WorkflowName: "triage"}: "triage-new",
		{AgentName: "a", WorkflowName: "report"}: "report-chat",
		{AgentName: "b", WorkflowName: "triage"}: "same-name-b",
	}
	if !maps.Equal(got, want) {
		t.Fatalf("latest runs = %v, want %v", got, want)
	}
}

// TestCancelRun cancels an active run idempotently, records who canceled it,
// and refuses a finished run.
func TestCancelRun(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	run := func(name string, phase agentzv1alpha1.WorkflowRunPhase) *agentzv1alpha1.WorkflowRun {
		return &agentzv1alpha1.WorkflowRun{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "tenant"},
			Spec:       agentzv1alpha1.WorkflowRunSpec{AgentName: "agent", WorkflowName: "triage"},
			Status: agentzv1alpha1.WorkflowRunStatus{
				Phase:     phase,
				SessionID: "session-" + name,
				Nodes: []agentzv1alpha1.WorkflowRunNodeStatus{
					{Name: "classify", Phase: agentzv1alpha1.WorkflowRunNodePhaseRunning},
				},
			},
		}
	}
	k8s := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&agentzv1alpha1.WorkflowRun{}).
		WithObjects(
			run("active", agentzv1alpha1.WorkflowRunPhaseRunning),
			run("done", agentzv1alpha1.WorkflowRunPhaseSucceeded),
		).
		Build()
	ctx := t.Context()

	for range 2 {
		if err := CancelRun(ctx, k8s, run("active", ""), "ada", "Canceled by Ada"); err != nil {
			t.Fatalf("cancel active run: %v", err)
		}
	}
	canceled := &agentzv1alpha1.WorkflowRun{}
	err := k8s.Get(ctx, types.NamespacedName{Namespace: "tenant", Name: "active"}, canceled)
	if err != nil {
		t.Fatal(err)
	}
	detail := RunDetail(canceled)
	canceledBy := detail.CanceledBy != nil && detail.CanceledBy.Id == "ada"
	status := detail.Status == gatewayapi.WorkflowRunStatusCanceled && detail.Reason == gatewayapi.WorkflowRunReasonCanceled
	nodeCanceled := detail.NodeStatuses[0].Phase == gatewayapi.WorkflowRunNodePhaseCanceled
	if !status || !canceledBy || detail.Message != "Canceled by Ada" || !nodeCanceled {
		t.Fatalf("canceled run = %+v", detail)
	}
	if !apimeta.IsStatusConditionFalse(canceled.Status.Conditions, agentzv1alpha1.WorkflowRunConditionSessionAborted) {
		t.Fatalf("session abort is not pending: %+v", canceled.Status.Conditions)
	}

	err = CancelRun(ctx, k8s, run("done", ""), "ada", "Canceled by Ada")
	if !errors.Is(err, ErrWorkflowRunTerminal) {
		t.Fatalf("cancel finished run: %v, want ErrWorkflowRunTerminal", err)
	}
}

type nodePatch struct {
	node     string
	phase    gatewayapi.WorkflowRunNodePatchPhase
	conflict bool
}

// TestPatchRunNodeStatusSkipped lets a node be skipped only before it runs.
func TestPatchRunNodeStatusSkipped(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	run := &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "triage-1", Namespace: "tenant"},
		Spec: agentzv1alpha1.WorkflowRunSpec{
			AgentName:    "agent",
			WorkflowName: "triage",
			Definition: apiextensionsv1.JSON{
				Raw: []byte(`{"nodes":[{"name":"classify"},{"name":"escalate"},{"name":"reply"}]}`),
			},
		},
		Status: agentzv1alpha1.WorkflowRunStatus{Phase: agentzv1alpha1.WorkflowRunPhaseRunning},
	}
	k8s := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(run).WithObjects(run).Build()
	ctx := t.Context()
	patch := func(node string, phase gatewayapi.WorkflowRunNodePatchPhase) error {
		req := gatewayapi.PatchWorkflowRunNodeStatusRequest{Phase: phase}
		return PatchRunNodeStatus(ctx, k8s, "tenant", "agent", "triage", "triage-1", node, req, "")
	}

	steps := []nodePatch{
		{node: "classify", phase: gatewayapi.WorkflowRunNodePatchPhaseRunning},
		{node: "classify", phase: gatewayapi.WorkflowRunNodePatchPhaseSucceeded},
		{node: "escalate", phase: gatewayapi.WorkflowRunNodePatchPhaseSkipped},
		{node: "escalate", phase: gatewayapi.WorkflowRunNodePatchPhaseSkipped},
		{
			node:     "escalate",
			phase:    gatewayapi.WorkflowRunNodePatchPhaseRunning,
			conflict: true,
		},
		{node: "reply", phase: gatewayapi.WorkflowRunNodePatchPhaseRunning},
		{
			node:     "reply",
			phase:    gatewayapi.WorkflowRunNodePatchPhaseSkipped,
			conflict: true,
		},
	}
	for _, step := range steps {
		var conflict *NodePhaseConflictError
		err := patch(step.node, step.phase)
		if step.conflict != errors.As(err, &conflict) || (!step.conflict && err != nil) {
			t.Fatalf("%s %s: %v", step.node, step.phase, err)
		}
	}

	current := &agentzv1alpha1.WorkflowRun{}
	err := k8s.Get(ctx, types.NamespacedName{Namespace: "tenant", Name: "triage-1"}, current)
	if err != nil {
		t.Fatal(err)
	}
	detail := RunDetail(current)
	phases := make([]string, 0, len(detail.NodeStatuses))
	for _, node := range detail.NodeStatuses {
		phases = append(phases, node.Name+":"+string(node.Phase))
	}
	got, want := strings.Join(phases, " "), "classify:Succeeded escalate:Skipped reply:Running"
	if got != want {
		t.Fatalf("nodes = %s, want %s", got, want)
	}
}

// TestRetriedDirectRunReturnsFirstRun replays a Run now whose response was
// lost instead of starting a second run.
func TestRetriedDirectRunReturnsFirstRun(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	k8s := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&agentzv1alpha1.Agent{
			ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "tenant"},
		},
	).Build()
	start := func(key, inputs string) string {
		t.Helper()
		run, err := CreateDirectRun(t.Context(), k8s, "tenant", "agent", "triage", []byte(inputs), 3600, "", key, nil)
		if err != nil {
			t.Fatal(err)
		}
		return run.Name
	}

	first := start("user\nclick-1", `{"n":1}`)
	if retried := start("user\nclick-1", `{"n":1}`); retried != first {
		t.Fatalf("retry started %s, want %s", retried, first)
	}
	if edited := start("user\nclick-1", `{"n":2}`); edited == first {
		t.Fatal("different inputs returned the first run")
	}
	if a, b := start("", `{"n":1}`), start("", `{"n":1}`); a == b {
		t.Fatal("unkeyed runs share a name")
	}
	runs := &agentzv1alpha1.WorkflowRunList{}
	if err := k8s.List(t.Context(), runs); err != nil {
		t.Fatal(err)
	}
	if len(runs.Items) != 4 {
		t.Fatalf("%d runs, want 4", len(runs.Items))
	}
}

// TestRetriedScheduledRunReturnsFirstRun replays a schedule's Run now whose
// response was lost, through an edit and a replacement of the schedule.
func TestRetriedScheduledRunReturnsFirstRun(t *testing.T) {
	ctx := t.Context()
	schedule := &agentzv1alpha1.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "tenant", UID: "first"},
		Spec: agentzv1alpha1.WorkflowScheduleSpec{
			AgentName:      "agent",
			WorkflowName:   "triage",
			TimeoutSeconds: 60,
		},
	}
	lost := errors.New("connection lost")
	loseReply := true
	k8s := fake.NewClientBuilder().WithScheme(scheduleScheme(t)).WithObjects(schedule).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c ctrlclient.WithWatch, obj ctrlclient.Object, opts ...ctrlclient.CreateOption) error {
			err := c.Create(ctx, obj, opts...)
			if loseReply && err == nil {
				loseReply = false
				return lost
			}
			return err
		},
	}).Build()
	runs := func() []agentzv1alpha1.WorkflowRun {
		t.Helper()
		list := &agentzv1alpha1.WorkflowRunList{}
		if err := k8s.List(ctx, list); err != nil {
			t.Fatal(err)
		}
		return list.Items
	}
	start := func(key string) string {
		t.Helper()
		run, err := CreateScheduledRun(ctx, k8s, "tenant", "agent", "triage", "nightly", key)
		if err != nil {
			t.Fatal(err)
		}
		return run.Name
	}

	_, err := CreateScheduledRun(ctx, k8s, "tenant", "agent", "triage", "nightly", "agent\ncall-1")
	if !errors.Is(err, lost) {
		t.Fatalf("start = %v, want the lost reply", err)
	}
	key := types.NamespacedName{Namespace: "tenant", Name: "nightly"}
	if err := k8s.Get(ctx, key, schedule); err != nil {
		t.Fatal(err)
	}
	schedule.Spec.TimeoutSeconds = 90
	if err := k8s.Update(ctx, schedule); err != nil {
		t.Fatal(err)
	}
	first := start("agent\ncall-1")
	if got := runs(); len(got) != 1 || got[0].Name != first || got[0].Spec.TimeoutSeconds != 60 {
		t.Fatalf("runs after a retry = %+v, want only %s with its first settings", got, first)
	}
	_, err = CreateScheduledRun(ctx, k8s, "tenant", "agent", "other", "nightly", "agent\ncall-1")
	if !errors.Is(err, ErrWorkflowRunScopeMismatch) {
		t.Fatalf("key reused for another workflow = %v", err)
	}
	a, b, c := start("agent\ncall-2"), start(""), start("")
	if a == first || b == c || len(runs()) != 4 {
		t.Fatalf("separate starts = %s, %s and %s with %d runs", a, b, c, len(runs()))
	}

	if err := k8s.Delete(ctx, schedule); err != nil {
		t.Fatal(err)
	}
	schedule.UID, schedule.ResourceVersion = "second", ""
	if err := k8s.Create(ctx, schedule); err != nil {
		t.Fatal(err)
	}
	if replaced := start("agent\ncall-1"); replaced == first {
		t.Fatal("a replacement schedule returned a run of the schedule it replaced")
	}
}

// TestNextRunsPicksSoonestActiveVisibleSchedulePerWorkflow ignores suspended
// schedules and schedules delivering to chats the caller cannot see.
func TestNextRunsPicksSoonestActiveVisibleSchedulePerWorkflow(t *testing.T) {
	schedule := func(name, workflow, cron string, suspend bool, delivery *agentzv1alpha1.WorkflowDelivery) *agentzv1alpha1.WorkflowSchedule {
		return &agentzv1alpha1.WorkflowSchedule{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "tenant"},
			Spec: agentzv1alpha1.WorkflowScheduleSpec{
				AgentName:    "a",
				WorkflowName: workflow,
				Schedule:     cron,
				Suspend:      suspend,
				Delivery:     delivery,
			},
		}
	}
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	k8s := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		schedule("yearly", "triage", "@yearly", false, nil),
		schedule("minutely", "triage", "* * * * *", false, nil),
		schedule("paused", "report", "* * * * *", true, nil),
		schedule("gone-chat", "report", "* * * * *", false, &agentzv1alpha1.WorkflowDelivery{SessionID: "gone", Generation: 1}),
	).Build()

	next, err := NextRuns(t.Context(), k8s, "tenant", map[string]map[string]int64{"a": {}})
	if err != nil {
		t.Fatal(err)
	}
	triage := next[Key{AgentName: "a", WorkflowName: "triage"}]
	if len(next) != 1 || triage == nil || time.Until(*triage) > time.Minute {
		t.Fatalf("next runs = %v, want only triage within a minute", next)
	}
}

// TestRunDetailOrchestratorTokens shows recorded usage, never a zero the
// provider substituted for usage it did not report.
func TestRunDetailOrchestratorTokens(t *testing.T) {
	for _, recorded := range []*int64{nil, new(int64(0))} {
		run := &agentzv1alpha1.WorkflowRun{
			Status: agentzv1alpha1.WorkflowRunStatus{OrchestratorTokens: recorded},
		}
		if got := RunDetail(run).OrchestratorTokens; got != nil {
			t.Fatalf("orchestrator tokens = %d, want none", *got)
		}
	}
	run := &agentzv1alpha1.WorkflowRun{
		Status: agentzv1alpha1.WorkflowRunStatus{OrchestratorTokens: new(int64(1200))},
	}
	if got := RunDetail(run).OrchestratorTokens; got == nil || *got != 1200 {
		t.Fatalf("orchestrator tokens = %v, want 1200", got)
	}
}

type tokensPendingCase struct {
	name    string
	status  agentzv1alpha1.WorkflowRunStatus
	pending bool
}

// TestRunDetailOrchestratorTokensPending reports tokens pending only while a
// run with a session may still record them.
func TestRunDetailOrchestratorTokensPending(t *testing.T) {
	ended := metav1.Now()
	expired := metav1.NewTime(ended.Add(-agentzv1alpha1.WorkflowRunTokenWindow))
	tests := []tokensPendingCase{
		{
			name:    "active",
			status:  agentzv1alpha1.WorkflowRunStatus{SessionID: "ses"},
			pending: true,
		},
		{
			name:    "settling",
			status:  agentzv1alpha1.WorkflowRunStatus{SessionID: "ses", CompletedAt: &ended},
			pending: true,
		},
		{
			name: "recorded",
			status: agentzv1alpha1.WorkflowRunStatus{
				SessionID:          "ses",
				CompletedAt:        &ended,
				OrchestratorTokens: new(int64(0)),
			},
		},
		{
			name:   "never settled",
			status: agentzv1alpha1.WorkflowRunStatus{SessionID: "ses", CompletedAt: &expired},
		},
		{
			name:   "ended without a session",
			status: agentzv1alpha1.WorkflowRunStatus{CompletedAt: &ended},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pending := RunDetail(&agentzv1alpha1.WorkflowRun{Status: tt.status}).OrchestratorTokensPending
			if (pending != nil) != tt.pending || (pending != nil && !*pending) {
				t.Fatalf("orchestrator tokens pending = %v, want %v", pending, tt.pending)
			}
		})
	}
}

// TestReportedRunShowsItsReport shows the agent's terminal report before the
// controller copies it into the Ready condition.
func TestReportedRunShowsItsReport(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	run := &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "audit-1", Namespace: "tenant"},
		Spec:       agentzv1alpha1.WorkflowRunSpec{AgentName: "agent", WorkflowName: "audit"},
		Status: agentzv1alpha1.WorkflowRunStatus{
			Phase:     agentzv1alpha1.WorkflowRunPhaseRunning,
			SessionID: "ses_run",
			Conditions: []metav1.Condition{{
				Type:    agentzv1alpha1.WorkflowRunConditionReady,
				Status:  metav1.ConditionFalse,
				Reason:  agentzv1alpha1.WorkflowRunReasonSessionRunning,
				Message: "workflow session is running",
			}},
		},
	}
	k8s := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(run).WithObjects(run).Build()
	ctx := t.Context()
	report := "Checked 198 of 200 invoices. 2 unreadable. Report: /home/agentz/runs/audit-1/report.md"
	req := gatewayapi.PatchWorkflowRunStatusRequest{
		Phase: gatewayapi.WorkflowRunTerminalPhaseSucceeded,
	}
	err := PatchRunStatus(ctx, k8s, "tenant", "agent", "audit", "audit-1", req, report)
	if err != nil {
		t.Fatal(err)
	}

	current := &agentzv1alpha1.WorkflowRun{}
	err = k8s.Get(ctx, types.NamespacedName{Namespace: "tenant", Name: "audit-1"}, current)
	if err != nil {
		t.Fatal(err)
	}
	if got := RunSummary(current).Message; got != report {
		t.Fatalf("message = %q, want the agent's report", got)
	}
}
