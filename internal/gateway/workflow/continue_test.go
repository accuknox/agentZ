package workflow

import (
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func continuation() (next, failed *agentzv1alpha1.WorkflowRun) {
	failed = &agentzv1alpha1.WorkflowRun{
		ObjectMeta: metav1.ObjectMeta{Name: "report-1", Namespace: "tenant", UID: "failed"},
		Spec: agentzv1alpha1.WorkflowRunSpec{
			AgentName:    "agent",
			WorkflowName: "report",
			WorkflowUID:  "workflow",
			Delivery:     &agentzv1alpha1.WorkflowDelivery{SessionID: "ses_a", Generation: 1},
			Inputs:       apiextensionsv1.JSON{Raw: []byte(`{"cinema":"north"}`)},
		},
		Status: agentzv1alpha1.WorkflowRunStatus{
			Phase:     agentzv1alpha1.WorkflowRunPhaseFailed,
			SessionID: "ses_run",
		},
	}
	owner := metav1.OwnerReference{Kind: "Workflow", UID: "workflow", Controller: new(true)}
	delivery := failed.Spec.Delivery.DeepCopy()
	next = DirectRun("tenant", "agent", "report", []byte("null"), 3600, "", "key", delivery)
	next.OwnerReferences = []metav1.OwnerReference{owner}
	return next, failed
}

// TestContinueRunKeepsInputs checks that two requests to resume the same work
// cannot start two runs or change the original inputs.
func TestContinueRunKeepsInputs(t *testing.T) {
	t.Parallel()
	next, failed := continuation()
	k8s := fake.NewClientBuilder().WithScheme(scheduleScheme(t)).WithObjects(failed).Build()
	again := next.DeepCopy()
	again.Name = "another-request"
	if err := ContinueRun(t.Context(), k8s, next, failed.Name); err != nil {
		t.Fatal(err)
	}
	continued := next.Annotations[agentzv1alpha1.WorkflowRunAnnotationContinues]
	if continued != failed.Name || string(next.Spec.Inputs.Raw) != `{"cinema":"north"}` {
		t.Fatalf("continues %q with inputs %s", continued, next.Spec.Inputs.Raw)
	}
	err := ContinueRun(t.Context(), k8s, again, failed.Name)
	if err != nil || again.Name != next.Name {
		t.Fatalf("another request = %q, %v, want %q", again.Name, err, next.Name)
	}
}

// TestContinueRunRefusesOtherWork keeps a continuation scoped to the original
// workflow, conversation and inputs.
func TestContinueRunRefusesOtherWork(t *testing.T) {
	t.Parallel()
	edits := map[string]func(next, failed *agentzv1alpha1.WorkflowRun){
		"another agent": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Spec.AgentName = "other"
		},
		"another workflow": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Spec.WorkflowName = "other"
		},
		"recreated workflow": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Spec.WorkflowUID = "replaced"
		},
		"another conversation": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Spec.Delivery.SessionID = "ses_b"
		},
		"deleted conversation": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Spec.Delivery.Generation = 2
		},
		"reported to no conversation": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Spec.Delivery = nil
		},
		"running": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Status.Phase = agentzv1alpha1.WorkflowRunPhaseRunning
		},
		"never started": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Status.SessionID = ""
		},
		"other inputs": func(next, _ *agentzv1alpha1.WorkflowRun) {
			next.Spec.Inputs.Raw = []byte(`{}`)
		},
	}
	for name, edit := range edits {
		t.Run(name, func(t *testing.T) {
			next, failed := continuation()
			edit(next, failed)
			k8s := fake.NewClientBuilder().WithScheme(scheduleScheme(t)).WithObjects(failed).Build()
			if err := ContinueRun(t.Context(), k8s, next, failed.Name); !apierrors.IsInvalid(err) {
				t.Fatalf("expected invalid continuation, got %v", err)
			}
		})
	}
}

// TestRetryUnstartedContinuation resumes the last run that actually did work.
func TestRetryUnstartedContinuation(t *testing.T) {
	t.Parallel()
	next, failed := continuation()
	failed.Annotations = map[string]string{agentzv1alpha1.WorkflowRunAnnotationContinues: "report-0"}
	failed.Status.Phase = agentzv1alpha1.WorkflowRunPhaseCanceled
	failed.Status.SessionID = ""
	k8s := fake.NewClientBuilder().WithScheme(scheduleScheme(t)).WithObjects(failed).Build()
	if err := ContinueRun(t.Context(), k8s, next, failed.Name); err != nil {
		t.Fatal(err)
	}
	if got := next.Annotations[agentzv1alpha1.WorkflowRunAnnotationContinues]; got != "report-0" {
		t.Fatalf("continues %q, want report-0", got)
	}
}
