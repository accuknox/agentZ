package gateway

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestWorkflowResultCarriesTheFinalMessage hands the conversation the run's
// identity and final message, so answering needs no transcript.
func TestWorkflowResultCarriesTheFinalMessage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status agentzv1alpha1.WorkflowRunStatus
		want   string
	}{
		{
			name: "reported",
			status: agentzv1alpha1.WorkflowRunStatus{
				Phase:     agentzv1alpha1.WorkflowRunPhaseSucceeded,
				SessionID: "ses_run",
				Message:   "Checked 198 of 200 invoices, 2 unreadable.\nReport: /home/agentz/runs/audit-1/report.md",
			},
			want: "Workflow audit run audit-1 ended with status Succeeded. Execution session: ses_run.\n\n" +
				"Final message:\nChecked 198 of 200 invoices, 2 unreadable.\nReport: /home/agentz/runs/audit-1/report.md\n",
		},
		{
			name: "never started",
			status: agentzv1alpha1.WorkflowRunStatus{
				Phase:   agentzv1alpha1.WorkflowRunPhaseFailed,
				Message: "The model provider refused access.",
			},
			want: "Workflow audit run audit-1 ended with status Failed. It never started an execution session.\n\n" +
				"Final message:\nThe model provider refused access.\n",
		},
		{
			name: "canceled",
			status: agentzv1alpha1.WorkflowRunStatus{
				Phase:     agentzv1alpha1.WorkflowRunPhaseCanceled,
				SessionID: "ses_run",
				Message:   "Canceled by Ada",
			},
			want: "Workflow audit run audit-1 ended with status Canceled. Execution session: ses_run. " +
				"Cancellation was requested. Do not resume or repair this canceled work.\n\n" +
				"Final message:\nCanceled by Ada\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			run := &agentzv1alpha1.WorkflowRun{
				ObjectMeta: metav1.ObjectMeta{Name: "audit-1"},
				Spec:       agentzv1alpha1.WorkflowRunSpec{WorkflowName: "audit"},
				Status:     tt.status,
			}
			var text strings.Builder
			if err := gatewayPrompts.ExecuteTemplate(&text, "workflow-result.tmpl", run); err != nil {
				t.Fatal(err)
			}
			if text.String() != tt.want {
				t.Fatalf("result =\n%s\nwant\n%s", text.String(), tt.want)
			}
		})
	}
}
