package workflow

import (
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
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

// TestWaitForRun returns once the run ends, including when it settles without
// a phase, and gives up on a deleted run instead of waiting forever.
func TestWaitForRun(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	schedule := &agentzv1alpha1.WorkflowSchedule{ObjectMeta: metav1.ObjectMeta{
		Name:      "nightly",
		Namespace: "workspace",
	}}
	settled := ScheduledRun(schedule, "nightly-settled")
	settled.Status.CompletedAt = new(metav1.Now())
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(settled).Build()

	got, err := waitForRun(t.Context(), c, client.ObjectKeyFromObject(settled))
	if err != nil || got.Name != settled.Name {
		t.Fatalf("settled run = %v, %v", got, err)
	}
	_, err = waitForRun(t.Context(), c, client.ObjectKey{Namespace: "workspace", Name: "nightly-deleted"})
	if !errors.Is(err, ErrRunUnsuccessful) {
		t.Fatalf("deleted run error = %v, want ErrRunUnsuccessful", err)
	}
}

// TestTriggerDeadline bounds a trigger by its run's timeout, and leaves it
// unbounded when the run has none.
func TestTriggerDeadline(t *testing.T) {
	t.Parallel()
	if got := TriggerDeadline(0); got != nil {
		t.Fatalf("deadline without a timeout = %d, want none", *got)
	}
	if got := TriggerDeadline(900); got == nil || *got != 2400 {
		t.Fatalf("deadline for 900s = %v, want 2400", got)
	}
}
