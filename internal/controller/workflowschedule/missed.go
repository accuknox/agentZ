package workflowschedule

import (
	"context"
	"fmt"
	"time"

	"github.com/robfig/cron/v3"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// missedTickSlack covers the CronJob controller starting a tick late within
// its deadline, and the cache catching up with the Job it started.
const missedTickSlack = 30 * time.Second

// missedTickHorizon bounds how far back one reconcile looks for missed ticks.
const missedTickHorizon = 7 * 24 * time.Hour

// recordMissedTicks finds the ticks the CronJob never started, because the
// previous run was still going or the tick missed its starting deadline, and
// records them as a skipped run so the schedule's subscribers hear of it. A
// streak of missed ticks extends one record rather than notifying again.
// jobs names the schedule's trigger Jobs. It returns the new missed-tick
// watermark, if it moved, and when the next tick could be missed.
func (r *Reconciler) recordMissedTicks(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule, cronJob *batchv1.CronJob, jobs map[string]bool, now time.Time) (*metav1.Time, time.Duration, error) {
	cronSchedule, location, err := workflow.ParseSchedule(schedule)
	if err != nil {
		return nil, 0, err
	}
	deadline := startingDeadlineSeconds*time.Second + missedTickSlack
	to := now.Add(-deadline)
	var recheck time.Duration
	if next := cronSchedule.Next(to.In(location)); !next.IsZero() {
		recheck = next.Add(deadline).Sub(now)
	}

	watermark := schedule.Status.MissedThrough
	current := schedule.Status.ObservedGeneration == schedule.Generation
	if schedule.Spec.Suspend || !current {
		return nil, recheck, nil
	}
	// Schedules from before missed ticks were recorded start from now.
	if watermark == nil {
		return new(metav1.NewTime(now)), recheck, nil
	}
	// Ticks before the last one this controller saw start were settled then.
	from := watermark.Time
	if seen := schedule.Status.LastScheduledAt; seen != nil && seen.After(from) {
		from = seen.Time
	}
	if horizon := to.Add(-missedTickHorizon); horizon.After(from) {
		from = horizon
	}
	// The CronJob starts only the newest tick it is due, so it has passed
	// over every earlier one it did not start.
	last := cronJob.Status.LastScheduleTime
	if last != nil && last.After(to) {
		to = last.Time
	}
	runs, err := r.listOwnedRuns(ctx, schedule)
	if err != nil {
		return nil, 0, err
	}
	// The CronJob's status names the ticks it started before their Jobs reach
	// the cache.
	recorded := map[string]bool{}
	if last != nil {
		recorded[workflow.TickRunName(cronJob.Name, last.Time)] = true
	}
	for _, job := range cronJob.Status.Active {
		recorded[job.Name] = true
	}
	for name := range jobs {
		recorded[name] = true
	}
	for _, run := range runs {
		recorded[run.Name] = true
	}
	// A streak's record covers its ticks even when a stale cache still holds
	// the watermark from before it.
	skip := workflow.LatestSkip(schedule, runs)
	if skip != nil {
		through, err := time.Parse(time.RFC3339, skip.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkippedThrough])
		if err == nil && through.After(from) {
			from = through
		}
	}
	missed := missedTicks(cronSchedule, from.In(location), to, func(tick time.Time) bool {
		return !recorded[workflow.TickRunName(cronJob.Name, tick)]
	})
	if missed.count == 0 {
		return nil, recheck, nil
	}
	switch {
	case skip != nil:
		err = r.extendSkip(ctx, skip, missed.last, location)
	default:
		run := workflow.TickRun(schedule, workflow.TickRunName(cronJob.Name, missed.last), missed.last)
		run.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkipped] = missed.reason(blockingRun(runs, missed.first), location)
		run.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkippedThrough] = missed.last.UTC().Format(time.RFC3339)
		err = client.IgnoreAlreadyExists(r.Create(ctx, run))
	}
	if err != nil {
		return nil, 0, fmt.Errorf("record skipped workflow run: %w", err)
	}
	return new(metav1.NewTime(missed.last)), recheck, nil
}

// extendSkip adds the ticks up to through to skip's record, without a second
// notice.
func (r *Reconciler) extendSkip(ctx context.Context, skip *agentzv1alpha1.WorkflowRun, through time.Time, location *time.Location) error {
	later := fmt.Sprintf("Later runs due up to %s were skipped too.", formatTick(through, location))
	if skip.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkippedLater] == later {
		return nil
	}
	patch := client.MergeFrom(skip.DeepCopy())
	skip.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkippedLater] = later
	skip.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkippedThrough] = through.UTC().Format(time.RFC3339)
	return client.IgnoreNotFound(r.Patch(ctx, skip, patch))
}

func formatTick(t time.Time, location *time.Location) string {
	return t.In(location).Format("Mon 2 Jan 15:04 MST")
}

// ticks summarizes the ticks of a schedule in a time range.
type ticks struct {
	first, last time.Time
	count       int
}

// missedTicks summarizes the ticks of schedule in (from, to] that missed.
func missedTicks(schedule cron.Schedule, from, to time.Time, missed func(time.Time) bool) ticks {
	var found ticks
	for tick := schedule.Next(from); !tick.IsZero() && !tick.After(to); tick = schedule.Next(tick) {
		if !missed(tick) {
			continue
		}
		if found.count == 0 {
			found.first = tick
		}
		found.last = tick
		found.count++
	}
	return found
}

// reason explains the missed ticks in the schedule's time zone. blocking names
// the run that was still going when they were due, if any.
func (t ticks) reason(blocking string, location *time.Location) string {
	what := fmt.Sprintf("Skipped the run due %s", formatTick(t.first, location))
	if t.count > 1 {
		what = fmt.Sprintf("Skipped %d runs due from %s to %s", t.count, formatTick(t.first, location), formatTick(t.last, location))
	}
	if blocking != "" {
		return fmt.Sprintf(
			"%s because the previous run, %s, was still going. Space the schedule out so each run can finish before the next is due.",
			what,
			blocking,
		)
	}
	return what + " because it could not start within a minute of its time, usually because the cluster was busy or restarting. Run it now if its result is still needed."
}

// blockingRun names a run that started before at and was still going then.
func blockingRun(runs []agentzv1alpha1.WorkflowRun, at time.Time) string {
	for _, run := range runs {
		if !run.CreationTimestamp.Time.Before(at) {
			continue
		}
		ended := run.Status.Phase.Terminal() && run.Status.CompletedAt != nil
		if !ended || run.Status.CompletedAt.After(at) {
			return run.Name
		}
	}
	return ""
}
