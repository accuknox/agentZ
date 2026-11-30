package workflow

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestListRunsCoversEveryTrigger(t *testing.T) {
	now := time.Now()
	run := func(name string, age time.Duration, mutate func(*agentzv1alpha1.WorkflowRun)) *agentzv1alpha1.WorkflowRun {
		run := &agentzv1alpha1.WorkflowRun{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				Namespace:         "tenant",
				CreationTimestamp: metav1.NewTime(now.Add(-age)),
			},
			Spec: agentzv1alpha1.WorkflowRunSpec{AgentName: "agent", WorkflowName: "triage"},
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
				{Name: "branch", Phase: agentzv1alpha1.WorkflowRunNodePhaseDisabled},
				{Name: "report", Phase: agentzv1alpha1.WorkflowRunNodePhaseFailed},
			}
		}),
		run("triage-hook", 2*time.Minute, func(run *agentzv1alpha1.WorkflowRun) {
			run.Annotations = map[string]string{agentzv1alpha1.WorkflowRunAnnotationWebhookAPIKeyID: "key-1"}
			run.Status.Nodes = []agentzv1alpha1.WorkflowRunNodeStatus{
				{Name: "fetch", Phase: agentzv1alpha1.WorkflowRunNodePhaseRunning},
			}
		}),
		run("triage-eval", time.Minute, func(run *agentzv1alpha1.WorkflowRun) {
			run.Labels = map[string]string{agentzv1alpha1.WorkflowRunLabelEvaluation: "evaluation-1"}
		}),
		run("triage-manual", 30*time.Second, func(*agentzv1alpha1.WorkflowRun) {}),
		run("other-workflow", 0, func(run *agentzv1alpha1.WorkflowRun) {
			run.Spec.WorkflowName = "other"
		}),
	).Build()

	list := func(params gatewayapi.ListWorkflowRunsParams) []gatewayapi.WorkflowRunSummary {
		t.Helper()
		items, _, err := ListRuns(context.Background(), k8s, "tenant", "agent", "triage", params, 50, 0, nil)
		if err != nil {
			t.Fatal(err)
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
	if len(got) != len(want) {
		t.Fatalf("runs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("runs = %v, want %v", got, want)
		}
	}

	if hook := all[2]; hook.WebhookApiKeyId == nil || *hook.WebhookApiKeyId != "key-1" {
		t.Fatalf("webhook run key = %v, want key-1", hook.WebhookApiKeyId)
	}
	if counts := all[3].StepCounts; counts != (gatewayapi.WorkflowRunStepCounts{Total: 2, Succeeded: 1, Failed: 1}) {
		t.Fatalf("scheduled step counts = %+v", counts)
	}
	if counts := all[2].StepCounts; counts != (gatewayapi.WorkflowRunStepCounts{Total: 1, Running: 1}) {
		t.Fatalf("webhook step counts = %+v", counts)
	}

	for trigger, name := range map[gatewayapi.WorkflowRunTriggerType]string{
		gatewayapi.WorkflowRunTriggerTypeSchedule:   "nightly-1",
		gatewayapi.WorkflowRunTriggerTypeWebhook:    "triage-hook",
		gatewayapi.WorkflowRunTriggerTypeEvaluation: "triage-eval",
		gatewayapi.WorkflowRunTriggerTypeManual:     "triage-manual",
	} {
		items := list(gatewayapi.ListWorkflowRunsParams{TriggerType: &trigger})
		if len(items) != 1 || items[0].Name != name {
			t.Errorf("trigger %s lists %+v, want only %s", trigger, items, name)
		}
	}
}
