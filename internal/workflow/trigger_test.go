package workflow

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestActiveScheduledRun(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	schedule := &agentzv1alpha1.WorkflowSchedule{ObjectMeta: metav1.ObjectMeta{
		Name:      "nightly",
		Namespace: "workspace",
		UID:       "schedule-uid",
	}}
	next := ScheduledRun(schedule, "nightly-next")
	previous := ScheduledRun(schedule, "nightly-previous")
	previous.Status.Phase = agentzv1alpha1.WorkflowRunPhaseRunning
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(previous).Build()

	got, err := activeScheduledRun(t.Context(), reader, schedule, next)
	if err != nil || got != previous.Name {
		t.Fatalf("previous run = %q, %v, want %q", got, err, previous.Name)
	}
	got, err = activeScheduledRun(t.Context(), reader, schedule, previous)
	if err != nil || got != "" {
		t.Fatalf("retry of previous run was blocked by %q, %v", got, err)
	}
	recreated := schedule.DeepCopy()
	recreated.UID = "new-schedule-uid"
	got, err = activeScheduledRun(t.Context(), reader, recreated, next)
	if err != nil || got != "" {
		t.Fatalf("recreated schedule was blocked by %q, %v", got, err)
	}
}
