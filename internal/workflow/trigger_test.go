package workflow

import (
	"context"
	"errors"
	"testing"
	"time"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestActiveScheduledRun prevents a second run from overlapping an active one.
func TestActiveScheduledRun(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	schedule := &agentzv1alpha1.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nightly",
			Namespace: "workspace",
			UID:       "schedule-uid",
		},
	}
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

// TestWaitForRun returns once the run ends and gives up on a deleted run
// instead of waiting forever.
func TestWaitForRun(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	schedule := &agentzv1alpha1.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nightly",
			Namespace: "workspace",
		},
	}
	ended := ScheduledRun(schedule, "nightly-ended")
	ended.Status.Phase = agentzv1alpha1.WorkflowRunPhaseFailed
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ended).Build()

	got, err := waitForRun(t.Context(), c, client.ObjectKeyFromObject(ended))
	if err != nil || got.Name != ended.Name {
		t.Fatalf("ended run = %v, %v", got, err)
	}
	_, err = waitForRun(t.Context(), c, client.ObjectKey{Namespace: "workspace", Name: "nightly-deleted"})
	if !errors.Is(err, ErrRunUnsuccessful) {
		t.Fatalf("deleted run error = %v, want ErrRunUnsuccessful", err)
	}
}

// TestSkipStreakGetsOneNotice notifies the first tick skipped while a run is
// still going, records later ticks of the streak without a notice, and starts
// a new streak once the schedule changes.
func TestSkipStreakGetsOneNotice(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	schedule := &agentzv1alpha1.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "nightly",
			Namespace:  "workspace",
			UID:        "schedule-uid",
			Generation: 1,
		},
	}
	schedule.Spec.Delivery = &agentzv1alpha1.WorkflowDelivery{SessionID: "ses"}
	previous := ScheduledRun(schedule, "nightly-1")
	previous.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(previous).Build()

	skip := func(i int, name string) *agentzv1alpha1.WorkflowRun {
		t.Helper()
		// The fake client leaves creation times to its callers.
		run := ScheduledRun(schedule, name)
		run.CreationTimestamp = metav1.NewTime(time.Now().Add(time.Duration(i) * time.Minute))
		if err := recordSkip(t.Context(), c, schedule, run, "still going"); err != nil {
			t.Fatal(err)
		}
		stored := &agentzv1alpha1.WorkflowRun{}
		if err := c.Get(t.Context(), client.ObjectKeyFromObject(run), stored); err != nil {
			t.Fatal(err)
		}
		return stored
	}
	if first := skip(0, "nightly-2"); first.Spec.Delivery == nil {
		t.Fatal("the streak's first skip has no notice")
	}
	if later := skip(1, "nightly-3"); later.Spec.Delivery != nil || len(later.Finalizers) != 0 {
		t.Fatalf("a later skip in the streak notifies: %+v", later.Spec.Delivery)
	}
	schedule.Generation = 2
	if resumed := skip(2, "nightly-4"); resumed.Spec.Delivery == nil {
		t.Fatal("a skip after the schedule changed has no notice")
	}
}

// TestSkipRecordIsNotTheRunStillGoing lets a tick run while a skip record
// waits for the run controller to end it.
func TestSkipRecordIsNotTheRunStillGoing(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	schedule := &agentzv1alpha1.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "nightly",
			Namespace: "workspace",
			UID:       "schedule-uid",
		},
	}
	record := ScheduledRun(schedule, "nightly-1")
	record.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkipped] = "still going"
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(record).Build()
	previous, err := activeScheduledRun(t.Context(), c, schedule, ScheduledRun(schedule, "nightly-2"))
	if err != nil || previous != "" {
		t.Fatalf("previous = %q, %v", previous, err)
	}
}

// TestOneOffNextRun reports a one-off schedule's time until it passes.
func TestOneOffNextRun(t *testing.T) {
	t.Parallel()
	now := time.Now()
	schedule := &agentzv1alpha1.WorkflowSchedule{}
	schedule.Spec.RunAt = new(metav1.NewTime(now.Add(time.Hour)))
	if next := NextRun(schedule, now); next == nil || !next.Equal(schedule.Spec.RunAt.Time) {
		t.Fatalf("next = %v", next)
	}
	if next := NextRun(schedule, now.Add(2*time.Hour)); next != nil {
		t.Fatalf("next after it ran = %v", next)
	}
	schedule.Spec.Suspend = true
	if next := NextRun(schedule, now); next != nil {
		t.Fatalf("next while paused = %v", next)
	}
}

// TestWorkKeyFollowsTheWork changes the key when a prompt or the inputs
// change, but not when only the title does or JSON is re-encoded.
func TestWorkKeyFollowsTheWork(t *testing.T) {
	t.Parallel()
	definition := &gatewayapi.Workflow{
		Title: "Digest",
		Nodes: []gatewayapi.WorkflowNode{{Name: "run", Instructions: "List issues"}},
	}
	retitled := *definition
	retitled.Title = "Weekly digest"
	reprompted := &gatewayapi.Workflow{
		Nodes: []gatewayapi.WorkflowNode{{Name: "run", Instructions: "List pull requests"}},
	}
	key := WorkKey(definition, []byte(`{"repo":"golang/go","limit":5}`))
	if key != WorkKey(&retitled, []byte(`{"limit":5,"repo":"golang/go"}`)) {
		t.Fatal("key changed with the title or the JSON encoding")
	}
	prompt := WorkKey(reprompted, []byte(`{"repo":"golang/go","limit":5}`))
	inputs := WorkKey(definition, []byte(`{"repo":"golang/tools","limit":5}`))
	if key == prompt || key == inputs {
		t.Fatal("key ignores a changed prompt or inputs")
	}
}

type runTickCase struct {
	name    string
	change  func(*agentzv1alpha1.WorkflowSchedule)
	uid     string
	started bool
}

// TestRunTick covers the schedule changing between a tick's Job and its run.
func TestRunTick(t *testing.T) {
	t.Parallel()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	const job = "nightly-29712345"
	cases := []runTickCase{
		{
			name:    "unchanged",
			change:  func(*agentzv1alpha1.WorkflowSchedule) {},
			uid:     "uid",
			started: true,
		},
		{
			name:   "paused",
			change: func(s *agentzv1alpha1.WorkflowSchedule) { s.Spec.Suspend = true },
			uid:    "uid",
		},
		{
			name: "made one-off",
			change: func(s *agentzv1alpha1.WorkflowSchedule) {
				s.Spec.RunAt = new(metav1.NewTime(time.Now().Add(time.Hour)))
			},
			uid: "uid",
		},
		{
			name: "being deleted",
			change: func(s *agentzv1alpha1.WorkflowSchedule) {
				s.DeletionTimestamp = new(metav1.Now())
				s.Finalizers = []string{"test/hold"}
			},
			uid: "uid",
		},
		{
			name:   "replaced",
			change: func(*agentzv1alpha1.WorkflowSchedule) {},
			uid:    "earlier-uid",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			schedule := &agentzv1alpha1.WorkflowSchedule{
				ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "workspace", UID: "uid"},
			}
			schedule.Spec = NewScheduleSpec("helper", "digest", nil)
			schedule.Spec.Schedule = "* * * * *"
			schedule.Spec.TimeoutSeconds = 60
			tc.change(schedule)
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(schedule).Build()
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			err := runTick(ctx, c, Config{
				Namespace:    "workspace",
				JobName:      job,
				ScheduleName: "nightly",
				ScheduleUID:  tc.uid,
			})
			run := &agentzv1alpha1.WorkflowRun{}
			getErr := c.Get(t.Context(), client.ObjectKey{Namespace: "workspace", Name: job}, run)
			if !tc.started {
				if err != nil || !apierrors.IsNotFound(getErr) {
					t.Fatalf("tick = %v, run = %v, want no run", err, getErr)
				}
				return
			}
			if getErr != nil || run.Spec.TimeoutSeconds != 60 || run.Spec.AgentName != "helper" {
				t.Fatalf("run = %+v, %v", run.Spec, getErr)
			}
			want := time.Unix(29712345*60, 0).UTC().Format(time.RFC3339)
			got := run.Annotations[agentzv1alpha1.WorkflowRunAnnotationScheduledFor]
			if got != want {
				t.Fatalf("scheduled for %q, want %q", got, want)
			}
		})
	}
}
