package workflow

import (
	"testing"
	"time"

	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func TestScheduleViewNextRun(t *testing.T) {
	schedule := &agentzv1alpha1.WorkflowSchedule{
		Spec: agentzv1alpha1.WorkflowScheduleSpec{Schedule: "30 3 * * *", TimeZone: "Asia/Kolkata"},
	}
	view, err := scheduleViewFromCRD(schedule)
	if err != nil {
		t.Fatal(err)
	}
	if view.NextRunAt == nil {
		t.Fatal("active schedule has no next run")
	}
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	next := view.NextRunAt.In(kolkata)
	if until := time.Until(next); until <= 0 || until > 24*time.Hour || next.Hour() != 3 || next.Minute() != 30 {
		t.Fatalf("next run = %s, want the coming 03:30 in Asia/Kolkata", next)
	}

	schedule.Spec.Suspend = true
	view, err = scheduleViewFromCRD(schedule)
	if err != nil {
		t.Fatal(err)
	}
	if view.NextRunAt != nil {
		t.Fatalf("suspended schedule next run = %s, want none", view.NextRunAt)
	}
}
