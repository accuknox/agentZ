package workflowschedule

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/robfig/cron/v3"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	workflowstore "github.com/accuknox/agentz/internal/gateway/workflow"
	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// TestMissedTicksExplainWhy names the skipped ticks in the schedule's time
// zone, and the run that held them up when there was one.
func TestMissedTicksExplainWhy(t *testing.T) {
	hourly, err := cron.ParseStandard("0 * * * *")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	missed := missedTicks(hourly, from, from.Add(3*time.Hour), everyTick)
	if missed.count != 3 || !missed.first.Equal(from.Add(time.Hour)) || !missed.last.Equal(from.Add(3*time.Hour)) {
		t.Fatalf("missed = %+v, want 09:00 to 11:00", missed)
	}
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	got := missed.reason("digest-29457600", kolkata)
	want := "Skipped 3 runs due from Mon 21 Dec 14:30 IST to Mon 21 Dec 16:30 IST because the previous run, digest-29457600, was still going. Space the schedule out so each run can finish before the next is due."
	if got != want {
		t.Fatalf("reason = %q, want %q", got, want)
	}
	one := missedTicks(hourly, from, from.Add(time.Hour+time.Minute), everyTick)
	got = one.reason("", time.UTC)
	want = "Skipped the run due Mon 21 Dec 09:00 UTC because it could not start within a minute of its time, usually because the cluster was busy or restarting. Run it now if its result is still needed."
	if got != want {
		t.Fatalf("reason = %q", got)
	}
}

func everyTick(time.Time) bool { return true }

// TestCronJobRecoveryPassesOverMissedTicks counts the ticks a recovering
// CronJob passed over when it started only its newest due tick, but not a
// tick whose trigger Job is still starting.
func TestCronJobRecoveryPassesOverMissedTicks(t *testing.T) {
	r, schedule := newSchedule("* * * * *")
	if err := r.Create(t.Context(), schedule); err != nil {
		t.Fatal(err)
	}
	outage := time.Date(2026, 12, 21, 17, 2, 0, 0, time.UTC)
	schedule.Status.LastScheduledAt = new(metav1.NewTime(outage))
	schedule.Status.MissedThrough = new(metav1.NewTime(outage.Add(-time.Hour)))
	cronJob := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "daily"}}
	cronJob.Status.LastScheduleTime = new(metav1.NewTime(outage.Add(5 * time.Minute)))
	jobs := map[string]bool{
		workflow.TickRunName("daily", outage.Add(5*time.Minute)): true,
		workflow.TickRunName("daily", outage.Add(4*time.Minute)): true,
	}
	watermark, _, err := r.recordMissedTicks(t.Context(), schedule, cronJob, jobs, outage.Add(5*time.Minute+30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	runs := &agentzv1alpha1.WorkflowRunList{}
	if err := r.List(t.Context(), runs, client.InNamespace("workspace")); err != nil {
		t.Fatal(err)
	}
	if len(runs.Items) != 1 || !watermark.Time.Equal(outage.Add(3*time.Minute)) {
		t.Fatalf("runs = %d, watermark = %v", len(runs.Items), watermark)
	}
	reason := runs.Items[0].Annotations[agentzv1alpha1.WorkflowRunAnnotationSkipped]
	if !strings.HasPrefix(reason, "Skipped 3 runs due from Mon 21 Dec 17:03 UTC to Mon 21 Dec 17:05 UTC") {
		t.Fatalf("reason = %q", reason)
	}

	// A reconcile that still sees the old watermark finds the streak recorded.
	_, _, err = r.recordMissedTicks(t.Context(), schedule, cronJob, jobs, outage.Add(5*time.Minute+40*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.List(t.Context(), runs, client.InNamespace("workspace")); err != nil {
		t.Fatal(err)
	}
	later := runs.Items[0].Annotations[agentzv1alpha1.WorkflowRunAnnotationSkippedLater]
	if len(runs.Items) != 1 || later != "" {
		t.Fatalf("runs = %d, later = %q", len(runs.Items), later)
	}
}

// TestStartedTickBeforeItsJobIsCached trusts the CronJob's status that it
// started a tick whose Job the cache has not seen yet.
func TestStartedTickBeforeItsJobIsCached(t *testing.T) {
	r, schedule := newSchedule("* * * * *")
	tick := time.Date(2026, 12, 21, 17, 2, 0, 0, time.UTC)
	schedule.Status.LastScheduledAt = new(metav1.NewTime(tick.Add(-time.Minute)))
	schedule.Status.MissedThrough = new(metav1.NewTime(tick.Add(-time.Hour)))
	cronJob := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "daily"}}
	cronJob.Status.LastScheduleTime = new(metav1.NewTime(tick))
	watermark, _, err := r.recordMissedTicks(t.Context(), schedule, cronJob, nil, tick.Add(time.Second))
	if err != nil || watermark != nil {
		t.Fatalf("watermark = %v, %v: want the started tick not missed", watermark, err)
	}
}

// TestBlockingRunIsTheOneStillGoing blames a run that started before the tick
// and ended after it, or has not ended.
func TestBlockingRunIsTheOneStillGoing(t *testing.T) {
	tick := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	run := func(name string, created time.Time, completed *time.Time) agentzv1alpha1.WorkflowRun {
		r := agentzv1alpha1.WorkflowRun{
			ObjectMeta: metav1.ObjectMeta{
				Name:              name,
				CreationTimestamp: metav1.NewTime(created),
			},
		}
		r.Status.Phase = agentzv1alpha1.WorkflowRunPhaseRunning
		if completed != nil {
			r.Status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
			r.Status.CompletedAt = new(metav1.NewTime(*completed))
		}
		return r
	}
	ended := tick.Add(-time.Minute)
	done := []agentzv1alpha1.WorkflowRun{run("done", tick.Add(-time.Hour), &ended)}
	if got := blockingRun(done, tick); got != "" {
		t.Fatalf("blocking = %q, want none", got)
	}
	runs := []agentzv1alpha1.WorkflowRun{
		run("later", tick.Add(time.Minute), nil),
		run("long", tick.Add(-time.Hour), nil),
	}
	if got := blockingRun(runs, tick); got != "long" {
		t.Fatalf("blocking = %q, want long", got)
	}
}

// TestRecordMissedTicks records ticks the CronJob never started as one skipped
// run, once per streak, and ignores ticks before the schedule took effect.
func TestRecordMissedTicks(t *testing.T) {
	r, schedule := newSchedule("0 * * * *")
	schedule.Generation = 2
	now := time.Date(2026, 12, 21, 12, 5, 0, 0, time.UTC)
	cronJob := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "daily"}}
	cronJob.Status.LastScheduleTime = new(metav1.NewTime(now.Add(-4 * time.Hour)))
	schedule.Status.LastScheduledAt = cronJob.Status.LastScheduleTime

	schedule.Status.ObservedGeneration = 2
	watermark, _, err := r.recordMissedTicks(t.Context(), schedule, cronJob, nil, now)
	if err != nil || !watermark.Time.Equal(now) {
		t.Fatalf("watermark = %v, %v: want a schedule without one to start from now", watermark, err)
	}

	schedule.Status.ObservedGeneration = 1
	schedule.Status.MissedThrough = new(metav1.NewTime(now.Add(-5 * time.Hour)))
	watermark, _, err = r.recordMissedTicks(t.Context(), schedule, cronJob, nil, now)
	if err != nil || watermark != nil {
		t.Fatalf("watermark = %v, %v: want none before the edit is observed", watermark, err)
	}

	schedule.Status.ObservedGeneration = 2
	watermark, recheck, err := r.recordMissedTicks(t.Context(), schedule, cronJob, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if !watermark.Time.Equal(now.Truncate(time.Hour)) || recheck != 56*time.Minute+30*time.Second {
		t.Fatalf("watermark = %v, recheck = %v", watermark, recheck)
	}
	// With no tick missed since, the watermark stays put and the status unwritten.
	schedule.Status.MissedThrough = watermark
	moved, _, err := r.recordMissedTicks(t.Context(), schedule, cronJob, nil, now.Add(time.Minute))
	if err != nil || moved != nil {
		t.Fatalf("watermark = %v, %v: want it unmoved", moved, err)
	}
	runs := &agentzv1alpha1.WorkflowRunList{}
	if err := r.List(t.Context(), runs, client.InNamespace("workspace")); err != nil {
		t.Fatal(err)
	}
	if len(runs.Items) != 1 {
		t.Fatalf("runs = %d, want one skipped run", len(runs.Items))
	}
	skipped := runs.Items[0]
	reason := skipped.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkipped]
	named := skipped.Name == workflow.TickRunName("daily", now.Add(-5*time.Minute).Truncate(time.Hour))
	if !named || !strings.HasPrefix(reason, "Skipped 4 runs due from Mon 21 Dec 09:00 UTC to Mon 21 Dec 12:00 UTC") {
		t.Fatalf("skipped run %s: %q", skipped.Name, reason)
	}

	// Later missed ticks in the same streak extend its record, with no second notice.
	for _, later := range []time.Duration{time.Hour, 2 * time.Hour} {
		schedule.Status.MissedThrough = watermark
		watermark, _, err = r.recordMissedTicks(t.Context(), schedule, cronJob, nil, now.Add(later))
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := r.List(t.Context(), runs, client.InNamespace("workspace")); err != nil {
		t.Fatal(err)
	}
	if len(runs.Items) != 1 {
		t.Fatalf("runs = %d, want the streak's one record", len(runs.Items))
	}
	later := runs.Items[0].Annotations[agentzv1alpha1.WorkflowRunAnnotationSkippedLater]
	if later != "Later runs due up to Mon 21 Dec 14:00 UTC were skipped too." {
		t.Fatalf("later = %q", later)
	}

	// A pause or an edit ends the streak, so the next missed tick notifies again.
	schedule.Generation, schedule.Status.ObservedGeneration = 3, 3
	schedule.Status.MissedThrough = watermark
	_, _, err = r.recordMissedTicks(t.Context(), schedule, cronJob, nil, now.Add(3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.List(t.Context(), runs, client.InNamespace("workspace")); err != nil {
		t.Fatal(err)
	}
	if len(runs.Items) != 2 {
		t.Fatalf("runs = %d, want a second record for the new streak", len(runs.Items))
	}
}

// TestOneOffScheduleRunsOnce starts a one-off schedule's run at its time, and
// never again, even after its run is pruned.
func TestOneOffScheduleRunsOnce(t *testing.T) {
	r, schedule := newSchedule("")
	schedule.Spec.RunAt = new(metav1.NewTime(time.Now().Add(time.Hour)))
	schedule.Status.Observation = "3 open issues"
	if err := r.Create(t.Context(), schedule); err != nil {
		t.Fatal(err)
	}
	result, err := r.reconcileOnce(t.Context(), schedule)
	if err != nil || result.RequeueAfter <= 59*time.Minute {
		t.Fatalf("result = %+v, %v: want a wait of about an hour", result, err)
	}

	schedule.Spec.RunAt = new(metav1.NewTime(time.Now().Add(-time.Second)))
	if _, err := r.reconcileOnce(t.Context(), schedule); err != nil {
		t.Fatal(err)
	}
	runs := &agentzv1alpha1.WorkflowRunList{}
	if err := r.List(t.Context(), runs, client.InNamespace("workspace")); err != nil {
		t.Fatal(err)
	}
	if len(runs.Items) != 1 || runs.Items[0].Spec.Baseline != "3 open issues" {
		t.Fatalf("runs = %+v, want one run with the schedule's baseline", runs.Items)
	}

	if err := r.Delete(t.Context(), &runs.Items[0]); err != nil {
		t.Fatal(err)
	}
	if err := r.Get(t.Context(), client.ObjectKeyFromObject(schedule), schedule); err != nil {
		t.Fatal(err)
	}
	schedule.Spec.RunAt = schedule.Status.LastScheduledAt
	if _, err := r.reconcileOnce(t.Context(), schedule); err != nil {
		t.Fatal(err)
	}
	if err := r.List(t.Context(), runs, client.InNamespace("workspace")); err != nil {
		t.Fatal(err)
	}
	if len(runs.Items) != 0 {
		t.Fatalf("runs = %d, want the pruned run to stay gone", len(runs.Items))
	}
}

func TestOneOffPastStartDeadline(t *testing.T) {
	r, schedule := newSchedule("")
	schedule.Spec.RunAt = new(metav1.NewTime(time.Now().Add(-61 * time.Second)))
	if err := r.Create(t.Context(), schedule); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reconcileOnce(t.Context(), schedule); err != nil {
		t.Fatal(err)
	}
	var runs agentzv1alpha1.WorkflowRunList
	if err := r.List(t.Context(), &runs, client.InNamespace(schedule.Namespace)); err != nil {
		t.Fatal(err)
	}
	recorded := len(runs.Items) == 1 && runs.Items[0].Annotations[agentzv1alpha1.WorkflowRunAnnotationSkipped] != ""
	if !recorded {
		t.Fatal("a one-off run missed its 60-second deadline without a skip record")
	}
}

type lateOneOffCase struct {
	name     string
	observed int64
	created  time.Duration
	want     string
}

// TestLateOneOffIsSkipped skips a one-off that came due long ago, as a missed
// cron tick is, and says whether an outage or an edit made it late.
func TestLateOneOffIsSkipped(t *testing.T) {
	tests := []lateOneOffCase{
		{
			name:     "outage",
			observed: 1,
			want:     "Skipped the run due Mon 22 Dec 09:00 UTC because it could not start within a minute of its time",
		},
		{
			name:    "outage before it was first seen",
			created: -time.Hour,
			want:    "Skipped the run due Mon 22 Dec 09:00 UTC because it could not start within a minute of its time",
		},
		{
			name:     "edit",
			observed: 0,
			created:  time.Hour,
			want:     "Skipped the run due Mon 22 Dec 09:00 UTC because that time had passed when the schedule was last changed.",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r, schedule := newSchedule("")
			schedule.Generation, schedule.Status.ObservedGeneration = 1, tc.observed
			at := time.Date(2025, 12, 22, 9, 0, 0, 0, time.UTC)
			schedule.Spec.RunAt = new(metav1.NewTime(at))
			schedule.CreationTimestamp = metav1.NewTime(at.Add(tc.created))
			if err := r.Create(t.Context(), schedule); err != nil {
				t.Fatal(err)
			}
			if _, err := r.reconcileOnce(t.Context(), schedule); err != nil {
				t.Fatal(err)
			}
			runs := &agentzv1alpha1.WorkflowRunList{}
			if err := r.List(t.Context(), runs, client.InNamespace("workspace")); err != nil {
				t.Fatal(err)
			}
			if len(runs.Items) != 1 || !strings.HasPrefix(runs.Items[0].Annotations[agentzv1alpha1.WorkflowRunAnnotationSkipped], tc.want) {
				t.Fatalf("runs = %+v", runs.Items)
			}
		})
	}
}

// TestNewestObservationBecomesBaseline copies the newest succeeded run's
// observation to its schedule.
func TestNewestObservationBecomesBaseline(t *testing.T) {
	r, schedule := newSchedule("0 * * * *")
	if err := r.Create(t.Context(), schedule); err != nil {
		t.Fatal(err)
	}
	if err := r.Get(t.Context(), client.ObjectKeyFromObject(schedule), schedule); err != nil {
		t.Fatal(err)
	}
	finished := time.Now().Truncate(time.Second)
	for i, observation := range []string{"newest #2", "oldest #1"} {
		run := workflow.ScheduledRun(schedule, workflow.TickRunName("daily", finished.Add(-time.Duration(i)*time.Hour)))
		if err := r.Create(t.Context(), run); err != nil {
			t.Fatal(err)
		}
		run.Status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
		run.Status.Observation = observation
		run.Status.CompletedAt = new(metav1.NewTime(finished.Add(-time.Duration(i) * time.Hour)))
		if err := r.Status().Update(t.Context(), run); err != nil {
			t.Fatal(err)
		}
	}
	err := r.refreshStatus(t.Context(), schedule, func(*agentzv1alpha1.WorkflowScheduleStatus) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Get(t.Context(), client.ObjectKeyFromObject(schedule), schedule); err != nil {
		t.Fatal(err)
	}
	if schedule.Status.Observation != "newest #2" {
		t.Fatalf("observation = %q, want the newest", schedule.Status.Observation)
	}
	if next := workflow.ScheduledRun(schedule, "next"); next.Spec.Baseline != "newest #2" {
		t.Fatalf("baseline = %q", next.Spec.Baseline)
	}
}

func TestPruningKeepsBoundedRetryHistory(t *testing.T) {
	r, schedule := newSchedule("0 0 * * *")
	schedule.Spec.SuccessfulRunsHistoryLimit = new(int32(1))
	ctx := t.Context()
	save := func(run *agentzv1alpha1.WorkflowRun, at int) {
		run.CreationTimestamp = metav1.NewTime(time.Unix(int64(at), 0))
		run.Status.Phase = agentzv1alpha1.WorkflowRunPhaseSucceeded
		if err := r.Create(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	for i := range keyedRunLimit + 1 {
		save(workflowstore.RequestedRun(schedule, fmt.Sprint(i)), i)
	}
	save(workflow.TickRun(schedule, "old", time.Now()), 100)
	save(workflow.TickRun(schedule, "new", time.Now()), 101)
	if err := r.pruneRuns(ctx, schedule, nil); err != nil {
		t.Fatal(err)
	}
	runs, err := r.listOwnedRuns(ctx, schedule)
	if err != nil || len(runs) != keyedRunLimit+1 {
		t.Fatalf("kept %d runs: %v", len(runs), err)
	}
	oldest := workflowstore.RequestedRun(schedule, "0").Name
	for _, run := range runs {
		if run.Name == oldest || run.Name == "old" {
			t.Errorf("kept expired run %s", run.Name)
		}
	}
}
