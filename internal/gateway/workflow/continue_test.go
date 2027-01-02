package workflow

import (
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// editRuns changes the run being started and the one it names.
type editRuns func(next, failed *agentzv1alpha1.WorkflowRun)

// continueRun starts a run that continues another after edit, and returns both.
func continueRun(t *testing.T, edit editRuns) (next, failed *agentzv1alpha1.WorkflowRun, err error) {
	t.Helper()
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
	edit(next, failed)
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	k8s := fake.NewClientBuilder().WithScheme(scheme).WithObjects(failed).Build()
	return next, failed, ContinueRun(t.Context(), k8s, next, "report-1")
}

// TestContinueRunKeepsInputs reuses the inputs of the run it continues, under
// one name for every request, so its effects are never repeated twice.
func TestContinueRunKeepsInputs(t *testing.T) {
	t.Parallel()
	edits := map[string]editRuns{
		"failed": func(_, _ *agentzv1alpha1.WorkflowRun) {},
		"ended without a report": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Status.Phase = agentzv1alpha1.WorkflowRunPhaseUnacked
		},
		"no conversation on either": func(next, failed *agentzv1alpha1.WorkflowRun) {
			next.Spec.Delivery, failed.Spec.Delivery = nil, nil
		},
	}
	for name, edit := range edits {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			next, failed, err := continueRun(t, edit)
			if err != nil {
				t.Fatal(err)
			}
			continued := next.Annotations[agentzv1alpha1.WorkflowRunAnnotationContinues]
			if continued != failed.Name || string(next.Spec.Inputs.Raw) != `{"cinema":"north"}` {
				t.Fatalf("continues %q with inputs %s", continued, next.Spec.Inputs.Raw)
			}
			again, _, err := continueRun(t, func(next, failed *agentzv1alpha1.WorkflowRun) {
				edit(next, failed)
				next.Name = "another-request"
			})
			if err != nil || again.Name != next.Name {
				t.Fatalf("another request = %q, %v, want %q", again.Name, err, next.Name)
			}
		})
	}
}

// TestContinueRunRefusesOtherWork refuses a run of other work, of another
// conversation, or with nothing to continue.
func TestContinueRunRefusesOtherWork(t *testing.T) {
	t.Parallel()
	edits := map[string]editRuns{
		"missing": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Name = "other"
		},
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
		"started outside the conversation": func(next, _ *agentzv1alpha1.WorkflowRun) {
			next.Spec.Delivery = nil
		},
		"reported to no conversation": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Spec.Delivery = nil
		},
		"succeeded": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
		},
		"canceled": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Status.Phase = agentzv1alpha1.WorkflowRunPhaseCanceled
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
			t.Parallel()
			next, _, err := continueRun(t, edit)
			_, continued := next.Annotations[agentzv1alpha1.WorkflowRunAnnotationContinues]
			if !apierrors.IsInvalid(err) || continued {
				t.Fatalf("err %v, continued %t", err, continued)
			}
		})
	}
}

// TestContinuationCanBeContinued keeps a failed run's single continuation from
// becoming a dead end, whichever way that continuation ended short.
func TestContinuationCanBeContinued(t *testing.T) {
	t.Parallel()
	// Each edit ends report-1, which itself continued report-0. The run that
	// continues it is pointed at the latest record there is.
	edits := map[string]editRuns{
		"report-1": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Status.Phase = agentzv1alpha1.WorkflowRunPhaseCanceled
		},
		"report-0": func(_, failed *agentzv1alpha1.WorkflowRun) {
			failed.Status.SessionID = ""
		},
	}
	for record, edit := range edits {
		t.Run(record, func(t *testing.T) {
			t.Parallel()
			next, _, err := continueRun(t, func(next, failed *agentzv1alpha1.WorkflowRun) {
				failed.Annotations = map[string]string{
					agentzv1alpha1.WorkflowRunAnnotationContinues: "report-0",
				}
				edit(next, failed)
			})
			continued := next.Annotations[agentzv1alpha1.WorkflowRunAnnotationContinues]
			if err != nil || continued != record {
				t.Fatalf("continues %q, %v, want %q", continued, err, record)
			}
		})
	}
}
