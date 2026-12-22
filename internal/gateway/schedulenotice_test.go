package gateway

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/accuknox/agentz/internal/gateway/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestSkippedRunNoticeNamesScheduleAndReason tells the conversation which
// schedule skipped a run and why, so its notice can say so.
func TestSkippedRunNoticeNamesScheduleAndReason(t *testing.T) {
	run := &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "digest-29457600"},
		Spec: agentzv1alpha1.WorkflowRunSpec{
			WorkflowName: "digest",
			ScheduleRef:  &corev1.LocalObjectReference{Name: "weekly-digest"},
		},
	}
	reason := "Skipped the run due Mon 21 Dec 09:00 UTC because the previous run, digest-1, was still going."
	run.Status.Fail(1, agentzv1alpha1.WorkflowRunReasonSkipped, reason, metav1.NewTime(time.Now()))
	want := "Workflow digest run digest-29457600 of schedule weekly-digest ended with status Failed (Skipped). It never started an execution session.\n\nFinal message:\n" + reason
	if got := renderResult(t, run); got != want {
		t.Fatalf("notice:\n%s\nwant:\n%s", got, want)
	}
}

// TestFirstScheduledRunSaysItSetTheBaseline lets the conversation post a
// first result even when the person asked to hear only about changes.
func TestFirstScheduledRunSaysItSetTheBaseline(t *testing.T) {
	run := &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "newest-1"},
		Spec: agentzv1alpha1.WorkflowRunSpec{
			WorkflowName: "newest",
			ScheduleRef:  &corev1.LocalObjectReference{Name: "newest"},
		},
		Status: agentzv1alpha1.WorkflowRunStatus{
			Phase:     agentzv1alpha1.WorkflowRunPhaseSucceeded,
			SessionID: "ses",
		},
	}
	const first = "It had no earlier result to compare against"
	if got := renderResult(t, run); !strings.Contains(got, first) {
		t.Fatalf("first run notice:\n%s", got)
	}
	run.Spec.Baseline = "newest issue #84268"
	if got := renderResult(t, run); strings.Contains(got, first) {
		t.Fatalf("later run notice:\n%s", got)
	}
}

func renderResult(t *testing.T, run *agentzv1alpha1.WorkflowRun) string {
	t.Helper()
	var text strings.Builder
	err := gatewayPrompts.ExecuteTemplate(&text, "workflow-result.tmpl", workflowResult{run, workflow.RunSummary(run).Reason})
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(text.String())
}

// TestSenderTimeZone passes on only time zones the gateway can resolve.
func TestSenderTimeZone(t *testing.T) {
	zones := map[string]bool{
		"Asia/Kolkata": true,
		"UTC":          true,
		"Local":        false,
		"":             false,
		"Mars/Olympus": false,
	}
	for zone, want := range zones {
		if got := knownTimeZone(&zone) != nil; got != want {
			t.Errorf("knownTimeZone(%q) = %v, want %v", zone, got, want)
		}
	}
	if knownTimeZone(nil) != nil {
		t.Error("knownTimeZone(nil) is not nil")
	}
}
