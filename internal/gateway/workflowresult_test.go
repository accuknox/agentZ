package gateway

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type workflowResultCase struct {
	name   string
	status agentzv1alpha1.WorkflowRunStatus
}

// TestWorkflowResultCarriesTheFinalMessage hands the conversation the run's
// identity, outcome, session and final message, so answering needs no
// transcript, and tells it not to resume canceled work.
func TestWorkflowResultCarriesTheFinalMessage(t *testing.T) {
	t.Parallel()
	tests := []workflowResultCase{
		{
			name: "reported",
			status: agentzv1alpha1.WorkflowRunStatus{
				Phase:     agentzv1alpha1.WorkflowRunPhaseSucceeded,
				SessionID: "ses_run",
				Message:   "Checked 198 of 200 invoices, 2 unreadable.\nReport: /home/agentz/runs/audit-1/report.md",
			},
		},
		{
			name: "never started",
			status: agentzv1alpha1.WorkflowRunStatus{
				Phase:   agentzv1alpha1.WorkflowRunPhaseFailed,
				Message: "The model provider refused access.",
			},
		},
		{
			name: "canceled",
			status: agentzv1alpha1.WorkflowRunStatus{
				Phase:     agentzv1alpha1.WorkflowRunPhaseCanceled,
				SessionID: "ses_run",
				Message:   "Canceled by Ada",
			},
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
			err := gatewayPrompts.ExecuteTemplate(&text, "workflow-result.tmpl", run)
			if err != nil {
				t.Fatal(err)
			}
			result := text.String()
			facts := []string{"audit", "audit-1", string(tt.status.Phase), tt.status.SessionID, tt.status.Message}
			for _, fact := range facts {
				if !strings.Contains(result, fact) {
					t.Errorf("result lacks %q:\n%s", fact, result)
				}
			}
			canceled := tt.status.Phase == agentzv1alpha1.WorkflowRunPhaseCanceled
			if strings.Contains(result, "Do not resume") != canceled {
				t.Errorf("result tells the conversation not to resume = %t, want %t:\n%s", !canceled, canceled, result)
			}
		})
	}
}
