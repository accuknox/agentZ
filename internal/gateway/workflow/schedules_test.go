package workflow

import (
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type timingCase struct {
	name     string
	schedule *string
	runAt    *time.Time
	zone     *string
	field    string
}

type quietCase struct {
	name      string
	scheduled bool
	baseline  string
	phase     gatewayapi.WorkflowRunTerminalPhase
	quiet     bool
}

func scheduleScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := agentzv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

// TestUpdateScheduleKeepsOmittedFields changes a schedule's cron from chat,
// which sends only the cron, without resetting its time zone, pause, inputs
// or history limits.
func TestUpdateScheduleKeepsOmittedFields(t *testing.T) {
	saved := &agentzv1alpha1.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: "digest", Namespace: "tenant"},
		Spec: agentzv1alpha1.WorkflowScheduleSpec{
			AgentName:                  "a",
			WorkflowName:               "digest",
			Schedule:                   "0 9 * * 1",
			TimeZone:                   "Asia/Kolkata",
			Inputs:                     apiextensionsv1.JSON{Raw: []byte(`{"repo":"golang/go"}`)},
			TimeoutSeconds:             600,
			Suspend:                    true,
			SuccessfulRunsHistoryLimit: new(int32(7)),
			FailedRunsHistoryLimit:     new(int32(9)),
			Delivery:                   &agentzv1alpha1.WorkflowDelivery{SessionID: "ses", Generation: 1},
		},
	}
	k8s := fake.NewClientBuilder().WithScheme(scheduleScheme(t)).WithObjects(saved).Build()

	req := gatewayapi.UpdateWorkflowScheduleRequest{Schedule: new("0 8 * * 1")}
	view, err := UpdateSchedule(t.Context(), k8s, "tenant", "a", "digest", "digest", req, nil)
	if err != nil {
		t.Fatal(err)
	}
	if *view.Schedule != "0 8 * * 1" || *view.TimeZone != "Asia/Kolkata" || !view.Suspend {
		t.Fatalf("schedule = %+v, want only the cron changed", view)
	}
	if view.TimeoutSeconds != 600 || view.SuccessfulRunsHistoryLimit != 7 || view.FailedRunsHistoryLimit != 9 {
		t.Fatalf("schedule = %+v, want limits kept", view)
	}
	current := &agentzv1alpha1.WorkflowSchedule{}
	err = k8s.Get(t.Context(), types.NamespacedName{Namespace: "tenant", Name: "digest"}, current)
	if err != nil {
		t.Fatal(err)
	}
	if string(current.Spec.Inputs.Raw) != `{"repo":"golang/go"}` || current.Spec.Delivery.SessionID != "ses" {
		t.Fatalf("spec = %+v, want inputs and delivery kept", current.Spec)
	}

	resume := gatewayapi.UpdateWorkflowScheduleRequest{Suspend: new(false)}
	view, err = UpdateSchedule(t.Context(), k8s, "tenant", "a", "digest", "digest", resume, nil)
	if err != nil {
		t.Fatal(err)
	}
	if view.Suspend || *view.Schedule != "0 8 * * 1" || view.NextRunAt == nil {
		t.Fatalf("schedule = %+v, want it resumed with a next run", view)
	}
}

// TestScheduleSwitchesBetweenCronAndOnce makes a recurring schedule one-off
// and back, keeping exactly one of the two timings.
func TestScheduleSwitchesBetweenCronAndOnce(t *testing.T) {
	schedule := &agentzv1alpha1.WorkflowSchedule{
		Spec: agentzv1alpha1.WorkflowScheduleSpec{
			Schedule: "0 9 * * *",
			TimeZone: "Europe/Berlin",
		},
	}
	spec := &schedule.Spec
	at := time.Now().Add(time.Hour).Truncate(time.Second)
	err := inputworkflow.EditSchedule(schedule, gatewayapi.UpdateWorkflowScheduleRequest{RunAt: &at}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if spec.Schedule != "" || !spec.RunAt.Time.Equal(at) || spec.TimeZone != "Europe/Berlin" {
		t.Fatalf("spec = %+v, want a one-off at %s", spec, at)
	}

	err = inputworkflow.EditSchedule(schedule, gatewayapi.UpdateWorkflowScheduleRequest{Schedule: new("0 9 * * *")}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if spec.RunAt != nil || spec.Schedule != "0 9 * * *" {
		t.Fatalf("spec = %+v, want recurring again", spec)
	}
}

// TestResumingPassedOneOffAsksForANewTime refuses to resume a one-off whose
// time passed while it was paused, which could no longer run as asked.
func TestResumingPassedOneOffAsksForANewTime(t *testing.T) {
	saved := &agentzv1alpha1.WorkflowSchedule{
		ObjectMeta: metav1.ObjectMeta{Name: "call", Namespace: "tenant"},
		Spec: agentzv1alpha1.WorkflowScheduleSpec{
			AgentName:    "a",
			WorkflowName: "call",
			RunAt:        new(metav1.NewTime(time.Now().Add(-time.Hour))),
			Suspend:      true,
		},
	}
	k8s := fake.NewClientBuilder().WithScheme(scheduleScheme(t)).WithObjects(saved).Build()
	resume := gatewayapi.UpdateWorkflowScheduleRequest{Suspend: new(false)}
	_, err := UpdateSchedule(t.Context(), k8s, "tenant", "a", "call", "call", resume, nil)
	if !errors.Is(err, inputworkflow.ErrRunAtPassed) {
		t.Fatalf("err = %v, want ErrRunAtPassed", err)
	}
	resume.RunAt = new(time.Now().Add(time.Hour))
	_, err = UpdateSchedule(t.Context(), k8s, "tenant", "a", "call", "call", resume, nil)
	if err != nil {
		t.Fatal(err)
	}
}

// TestScheduleTimingValidation asks for exactly one timing, and a one-off time
// still ahead.
func TestScheduleTimingValidation(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	future, past := now.Add(5*time.Hour), now.Add(-time.Minute)
	cron := new("0 9 * * *")
	tests := []timingCase{
		{name: "cron", schedule: cron},
		{name: "once", runAt: &future},
		{name: "neither", field: "schedule"},
		{name: "both", schedule: cron, runAt: &future, field: "run_at"},
		{name: "past", runAt: &past, field: "run_at"},
		{name: "zone", schedule: cron, zone: new("Mars/Olympus"), field: "time_zone"},
		{name: "server zone", schedule: cron, zone: new("Local"), field: "time_zone"},
	}
	for _, tt := range tests {
		req := gatewayapi.CreateWorkflowScheduleRequest{
			Name:     "a",
			Schedule: tt.schedule,
			RunAt:    tt.runAt,
			TimeZone: tt.zone,
		}
		fields := ValidateScheduleCreateRequest("agent", "wf", &req, now)
		got := ""
		if len(fields) > 0 {
			got = fields[0].Field
		}
		if got != tt.field || len(fields) > 1 {
			t.Errorf("%s: fields = %+v, want %q", tt.name, fields, tt.field)
		}
	}
}

// TestQuietRunsAreOnlySucceededScheduledRuns keeps failures, first runs and
// runs someone started from going quiet.
func TestQuietRunsAreOnlySucceededScheduledRuns(t *testing.T) {
	succeeded, failed := gatewayapi.WorkflowRunTerminalPhaseSucceeded, gatewayapi.WorkflowRunTerminalPhaseFailed
	tests := []quietCase{
		{
			name:      "scheduled success",
			scheduled: true,
			baseline:  "newest issue #77001",
			phase:     succeeded,
			quiet:     true,
		},
		{name: "first scheduled run", scheduled: true, phase: succeeded},
		{
			name:      "scheduled failure",
			scheduled: true,
			baseline:  "newest issue #77001",
			phase:     failed,
		},
		{name: "manual success", phase: succeeded},
	}
	for _, tt := range tests {
		run := &agentzv1alpha1.WorkflowRun{
			ObjectMeta: metav1.ObjectMeta{Name: "digest-1", Namespace: "tenant"},
			Spec: agentzv1alpha1.WorkflowRunSpec{
				AgentName:    "a",
				WorkflowName: "digest",
				Baseline:     tt.baseline,
			},
			Status: agentzv1alpha1.WorkflowRunStatus{Phase: agentzv1alpha1.WorkflowRunPhaseRunning},
		}
		if tt.scheduled {
			run.Spec.ScheduleRef = &corev1.LocalObjectReference{Name: "digest"}
		}
		k8s := fake.NewClientBuilder().WithScheme(scheduleScheme(t)).WithStatusSubresource(run).WithObjects(run).Build()
		req := gatewayapi.PatchWorkflowRunStatusRequest{
			Phase:       tt.phase,
			Observation: new("  newest issue #77012  "),
			Quiet:       new(true),
		}
		for range 2 {
			err := PatchRunStatus(t.Context(), k8s, "tenant", "a", "digest", "digest-1", req, "No new issues.")
			if err != nil {
				t.Fatalf("%s: %v", tt.name, err)
			}
		}
		current := &agentzv1alpha1.WorkflowRun{}
		err := k8s.Get(t.Context(), types.NamespacedName{Namespace: "tenant", Name: "digest-1"}, current)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status.Quiet != tt.quiet || current.Status.Observation != "newest issue #77012" {
			t.Errorf("%s: status = %+v, want quiet %v", tt.name, current.Status, tt.quiet)
		}
	}
}
