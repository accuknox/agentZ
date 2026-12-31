/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package workflowschedule runs WorkflowSchedules as CronJobs that start
// WorkflowRuns.
package workflowschedule

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"time"

	ciliumv2 "github.com/cilium/cilium/pkg/k8s/apis/cilium.io/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/resources"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/scope"
	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// WorkflowRunByScheduleIndex finds runs owned by a schedule without listing
// every run in the namespace.
const WorkflowRunByScheduleIndex = "spec.scheduleRef.name"

// Reconciler reconciles a WorkflowSchedule object.
type Reconciler struct {
	client.Client
	Scheme           *runtime.Scheme
	ControllerImage  string
	TriggerResources corev1.ResourceRequirements
	Tiers            resources.Tiers
}

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflowschedules,verbs=get;list;watch;delete
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflowschedules/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflowruns,verbs=get;list;watch;create;patch;delete
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=tenants,verbs=get;list;watch
// +kubebuilder:rbac:groups=batch,resources=cronjobs;jobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=serviceaccounts,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=cilium.io,resources=ciliumnetworkpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=rbac.authorization.k8s.io,resources=roles;rolebindings,verbs=get;list;watch;create;update;patch;delete

// Reconcile keeps one CronJob and its access resources aligned with the schedule.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	schedule := &agentzv1alpha1.WorkflowSchedule{}
	err := r.Get(ctx, req.NamespacedName, schedule)
	if err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !schedule.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	if configuration.Staged(schedule) {
		return ctrlutil.CollectStage(ctx, r.Client, schedule)
	}

	var workspace agentzv1alpha1.Workspace
	err = r.Get(ctx, client.ObjectKey{Name: schedule.Namespace}, &workspace)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get workflow Workspace: %w", err)
	}
	if workspace.Spec.Type == agentzv1alpha1.WorkspaceTypeCoding {
		// Admission rejects these resources. Never execute them if admission was bypassed.
		return ctrl.Result{}, nil
	}

	if r.ControllerImage == "" {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, errors.New("controller image is not configured"))
	}

	err = r.reconcileServiceAccount(ctx, schedule)
	if err != nil {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
	}
	err = r.reconcileRole(ctx, schedule)
	if err != nil {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
	}
	err = r.reconcileRoleBinding(ctx, schedule)
	if err != nil {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
	}
	err = r.reconcileRunnerPolicy(ctx, schedule)
	if err != nil {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
	}
	if schedule.Spec.RunAt != nil {
		return r.reconcileOnce(ctx, schedule)
	}
	tier, err := r.Tiers.ForNamespace(ctx, r.Client, schedule.Namespace)
	if err != nil {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
	}
	cronJob, err := r.reconcileCronJob(ctx, schedule, tier.Placement)
	if err != nil {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
	}
	jobs, err := r.reconcileTriggers(ctx, schedule, cronJob)
	if err != nil {
		return ctrl.Result{}, err
	}
	err = r.pruneRuns(ctx, schedule, jobs)
	if err != nil {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
	}
	missedThrough, recheck, err := r.recordMissedTicks(ctx, schedule, cronJob, jobs, time.Now())
	if err != nil {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
	}
	err = r.refreshStatus(ctx, schedule, func(status *agentzv1alpha1.WorkflowScheduleStatus) {
		status.CronJobName = cronJob.Name
		status.LastScheduledAt = cronJob.Status.LastScheduleTime
		if missedThrough != nil {
			status.MissedThrough = missedThrough
		}
	})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, fmt.Errorf("refresh schedule status: %w", err)
	}

	return ctrl.Result{RequeueAfter: recheck}, nil
}

// reconcileOnce starts a one-off schedule's run when its time comes. The run
// is named after that time, and LastScheduledAt records it, so the run starts
// once even after history pruning deletes it. A new RunAt runs it again.
func (r *Reconciler) reconcileOnce(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule) (ctrl.Result, error) {
	cronJob := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name:      schedule.Name,
			Namespace: schedule.Namespace,
		},
	}
	err := r.Get(ctx, client.ObjectKeyFromObject(cronJob), cronJob)
	if err == nil && metav1.IsControlledBy(cronJob, schedule) {
		err = r.Delete(ctx, cronJob, client.PropagationPolicy(metav1.DeletePropagationBackground))
	}
	if client.IgnoreNotFound(err) != nil {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
	}

	runAt := schedule.Spec.RunAt
	last := schedule.Status.LastScheduledAt
	due := !schedule.Spec.Suspend && (last == nil || last.Before(runAt))
	wait := time.Until(runAt.Time)
	if due && wait <= 0 {
		run := workflow.TickRun(schedule, fmt.Sprintf("%s-%d", schedule.Name, runAt.Unix()), runAt.Time)
		if -wait > startingDeadlineSeconds*time.Second {
			run.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkipped] = lateOneOffReason(schedule)
		}
		err := client.IgnoreAlreadyExists(r.Create(ctx, run))
		if err != nil {
			return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
		}
		last, due = runAt, false
	}
	err = r.pruneRuns(ctx, schedule, nil)
	if err != nil {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
	}
	err = r.refreshStatus(ctx, schedule, func(status *agentzv1alpha1.WorkflowScheduleStatus) {
		status.CronJobName = ""
		status.LastScheduledAt = last
		status.MissedThrough = nil
	})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, fmt.Errorf("refresh schedule status: %w", err)
	}
	if due {
		return ctrl.Result{RequeueAfter: wait}, nil
	}
	return ctrl.Result{}, nil
}

// lateOneOffReason explains why a one-off that came due long ago does not run
// now, as a missed cron tick would not.
func lateOneOffReason(schedule *agentzv1alpha1.WorkflowSchedule) string {
	location, err := time.LoadLocation(schedule.Spec.TimeZone)
	if err != nil {
		location = time.UTC
	}
	at := schedule.Spec.RunAt.Time
	// A schedule created in time but first seen late was missed, not changed late.
	createdInTime := schedule.Generation == 1 && schedule.CreationTimestamp.Time.Before(at)
	if schedule.Status.ObservedGeneration != schedule.Generation && !createdInTime {
		return fmt.Sprintf(
			"Skipped the run due %s because that time had passed when the schedule was last changed. Give it a new time to run it.",
			formatTick(at, location),
		)
	}
	return ticks{first: at, last: at, count: 1}.reason("", location)
}

// SetupWithManager sets up the controller with the Manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&agentzv1alpha1.WorkflowSchedule{}).
		Owns(&batchv1.CronJob{}).
		Watches(&batchv1.Job{}, handler.EnqueueRequestsFromMapFunc(scheduleForJob)).
		Owns(&corev1.ServiceAccount{}).
		Owns(&ciliumv2.CiliumNetworkPolicy{}).
		Owns(&rbacv1.Role{}).
		Owns(&rbacv1.RoleBinding{}).
		Owns(&agentzv1alpha1.WorkflowRun{}).
		Watches(
			&agentzv1alpha1.Tenant{},
			handler.EnqueueRequestsFromMapFunc(r.schedulesForTenant),
			builder.WithPredicates(resources.TierChanged),
		).
		Named("workflowschedule").
		Complete(r)
}

func scheduleForJob(_ context.Context, object client.Object) []reconcile.Request {
	name := object.GetLabels()[workflowScheduleLabel]
	if name == "" {
		return nil
	}
	key := client.ObjectKey{Namespace: object.GetNamespace(), Name: name}
	return []reconcile.Request{{NamespacedName: key}}
}

func (r *Reconciler) schedulesForTenant(ctx context.Context, obj client.Object) []reconcile.Request {
	namespaces, err := scope.TenantNamespaces(ctx, r.Client, obj.GetName())
	if err != nil {
		slog.ErrorContext(ctx, "list namespaces for Tenant", slog.String("tenant", obj.GetName()), slog.Any("err", err))
		return nil
	}
	var requests []reconcile.Request
	for _, namespace := range namespaces {
		var schedules agentzv1alpha1.WorkflowScheduleList
		if err := r.List(ctx, &schedules, client.InNamespace(namespace)); err != nil {
			slog.ErrorContext(ctx, "list WorkflowSchedules for Tenant", slog.String("tenant", obj.GetName()), slog.Any("err", err))
			return nil
		}
		for i := range schedules.Items {
			key := client.ObjectKeyFromObject(&schedules.Items[i])
			requests = append(requests, reconcile.Request{NamespacedName: key})
		}
	}
	return requests
}

// IndexWorkflowRunsBySchedule registers the WorkflowRun schedule reference index.
func IndexWorkflowRunsBySchedule(ctx context.Context, idx client.FieldIndexer) error {
	return idx.IndexField(ctx, &agentzv1alpha1.WorkflowRun{}, WorkflowRunByScheduleIndex, func(obj client.Object) []string {
		run := obj.(*agentzv1alpha1.WorkflowRun)
		if run.Spec.ScheduleRef == nil || run.Spec.ScheduleRef.Name == "" {
			return nil
		}
		return []string{run.Spec.ScheduleRef.Name}
	})
}

func (r *Reconciler) failSchedule(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule, err error) error {
	updateErr := r.updateStatus(ctx, schedule, func(status *agentzv1alpha1.WorkflowScheduleStatus) {
		ready := ctrlutil.Condition(
			schedule.Generation,
			agentzv1alpha1.WorkflowScheduleConditionReady,
			metav1.ConditionFalse,
			agentzv1alpha1.WorkflowScheduleReasonReconcileFailed,
			err.Error(),
		)
		status.SetCondition(ready)
		progressing := ready
		progressing.Type = agentzv1alpha1.WorkflowScheduleConditionProgressing
		status.SetCondition(progressing)
	})
	if updateErr != nil {
		return fmt.Errorf("update schedule status: %w", updateErr)
	}
	return err
}

// refreshStatus records the schedule's newest run and observation, and
// whatever else mutate sets, as reconciled.
func (r *Reconciler) refreshStatus(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule, mutate func(*agentzv1alpha1.WorkflowScheduleStatus)) error {
	runs, err := r.listOwnedRuns(ctx, schedule)
	if err != nil {
		return err
	}

	var lastRun, observed *agentzv1alpha1.WorkflowRun
	for i := range runs {
		run := &runs[i]
		if lastRun == nil || run.CreationTimestamp.After(lastRun.CreationTimestamp.Time) {
			lastRun = run
		}
		recorded := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseSucceeded &&
			run.Status.Observation != "" && run.Status.CompletedAt != nil
		if recorded && (observed == nil || run.Status.CompletedAt.After(observed.Status.CompletedAt.Time)) {
			observed = run
		}
	}

	return r.updateStatus(ctx, schedule, func(status *agentzv1alpha1.WorkflowScheduleStatus) {
		mutate(status)
		status.LastRunName = ""
		if lastRun != nil {
			status.LastRunName = lastRun.Name
		}
		if observed != nil && (status.ObservedAt == nil || status.ObservedAt.Before(observed.Status.CompletedAt)) {
			status.Observation = observed.Status.Observation
			status.ObservedAt = observed.Status.CompletedAt
			status.ObservationKey = observed.Spec.WorkKey
		}
		ready := ctrlutil.Condition(
			schedule.Generation,
			agentzv1alpha1.WorkflowScheduleConditionReady,
			metav1.ConditionTrue,
			agentzv1alpha1.WorkflowScheduleReasonCronJobReady,
			"schedule is ready",
		)
		progressing := ctrlutil.Condition(
			schedule.Generation,
			agentzv1alpha1.WorkflowScheduleConditionProgressing,
			metav1.ConditionTrue,
			agentzv1alpha1.WorkflowScheduleReasonCronJobReady,
			"schedule is reconciled",
		)
		if schedule.Spec.Suspend {
			progressing.Status = metav1.ConditionFalse
		}
		status.SetCondition(ready)
		status.SetCondition(progressing)
	})
}

// pruneRuns keeps each schedule's newest runs. jobs names its trigger Jobs,
// true while one is still going.
func (r *Reconciler) pruneRuns(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule, jobs map[string]bool) error {
	runs, err := r.listOwnedRuns(ctx, schedule)
	if err != nil {
		return err
	}

	successful := []agentzv1alpha1.WorkflowRun{}
	failed := []agentzv1alpha1.WorkflowRun{}
	for _, run := range runs {
		if jobs[run.Name] {
			continue
		}
		switch run.Status.Phase {
		case agentzv1alpha1.WorkflowRunPhaseSucceeded:
			successful = append(successful, run)
		case agentzv1alpha1.WorkflowRunPhaseFailed, agentzv1alpha1.WorkflowRunPhaseCanceled:
			failed = append(failed, run)
		}
	}

	newerFirst := func(left, right agentzv1alpha1.WorkflowRun) int {
		return cmp.Or(right.CreationTimestamp.Compare(left.CreationTimestamp.Time), cmp.Compare(right.Name, left.Name))
	}
	slices.SortFunc(successful, newerFirst)
	slices.SortFunc(failed, newerFirst)

	err = r.deleteRunsAfterLimit(ctx, successful, ptr.Deref(schedule.Spec.SuccessfulRunsHistoryLimit, int32(0)))
	if err != nil {
		return err
	}
	return r.deleteRunsAfterLimit(ctx, failed, ptr.Deref(schedule.Spec.FailedRunsHistoryLimit, int32(0)))
}

func (r *Reconciler) listOwnedRuns(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule) ([]agentzv1alpha1.WorkflowRun, error) {
	runList := &agentzv1alpha1.WorkflowRunList{}
	selector := client.MatchingFields{WorkflowRunByScheduleIndex: schedule.Name}
	err := r.List(ctx, runList, client.InNamespace(schedule.Namespace), selector)
	if err != nil {
		return nil, fmt.Errorf("list workflow runs: %w", err)
	}

	runs := make([]agentzv1alpha1.WorkflowRun, 0, len(runList.Items))
	for _, run := range runList.Items {
		if !metav1.IsControlledBy(&run, schedule) {
			continue
		}
		runs = append(runs, run)
	}
	return runs, nil
}

// The run itself is the retry receipt. Keep a bounded set per outcome even
// when automatic ticks have displaced every manual run from history.
const keyedRunLimit = 10

func (r *Reconciler) deleteRunsAfterLimit(ctx context.Context, runs []agentzv1alpha1.WorkflowRun, limit int32) error {
	keyed := 0
	for i := range runs {
		if runs[i].Annotations[agentzv1alpha1.WorkflowRunAnnotationKeyed] == "true" {
			keyed++
			if keyed <= keyedRunLimit {
				continue
			}
		}
		if i < int(limit) {
			continue
		}
		if err := configuration.Delete(ctx, r.Client, &runs[i]); err != nil {
			return fmt.Errorf("delete workflow run %s: %w", runs[i].Name, err)
		}
	}
	return nil
}

// updateStatus applies mutate to the schedule's status and marks its
// generation observed. Ticks before a spec change took effect were skipped on
// purpose, so the change restarts the missed-tick watermark.
func (r *Reconciler) updateStatus(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule, mutate func(*agentzv1alpha1.WorkflowScheduleStatus)) error {
	current := &agentzv1alpha1.WorkflowSchedule{}
	err := r.Get(ctx, client.ObjectKeyFromObject(schedule), current)
	if err != nil {
		return err
	}
	status := current.Status.DeepCopy()
	mutate(status)
	if status.ObservedGeneration != schedule.Generation {
		status.ObservedGeneration = schedule.Generation
		if schedule.Spec.RunAt == nil {
			status.MissedThrough = new(metav1.Now())
		}
	}
	if reflect.DeepEqual(current.Status, *status) {
		return nil
	}
	patch := client.MergeFrom(current.DeepCopy())
	current.Status = *status
	return r.Status().Patch(ctx, current, patch)
}

// reconcileTriggers records admission before pruning runs, recovering ticks that failed to admit one.
func (r *Reconciler) reconcileTriggers(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule, cronJob *batchv1.CronJob) (map[string]bool, error) {
	jobs := &batchv1.JobList{}
	selector := client.MatchingLabels{workflowScheduleLabel: schedule.Name}
	err := r.List(ctx, jobs, client.InNamespace(schedule.Namespace), selector)
	if err != nil {
		return nil, err
	}
	triggers := make(map[string]bool)
	for _, job := range jobs.Items {
		owner := metav1.GetControllerOf(&job)
		if owner == nil || owner.UID != cronJob.UID {
			continue
		}
		finished := slices.ContainsFunc(job.Status.Conditions, func(condition batchv1.JobCondition) bool {
			ended := condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed
			return ended && condition.Status == corev1.ConditionTrue
		})
		triggers[job.Name] = !finished
		if job.Annotations[triggerRunAnnotation] != "" {
			continue
		}
		run := &agentzv1alpha1.WorkflowRun{}
		err := r.Get(ctx, client.ObjectKey{Namespace: job.Namespace, Name: job.Name}, run)
		if err != nil && !apierrors.IsNotFound(err) {
			return nil, err
		}
		if apierrors.IsNotFound(err) {
			failed := slices.IndexFunc(job.Status.Conditions, func(condition batchv1.JobCondition) bool {
				return condition.Type == batchv1.JobFailed && condition.Status == corev1.ConditionTrue
			})
			if failed < 0 {
				continue
			}
			condition := job.Status.Conditions[failed]
			slog.InfoContext(ctx, "schedule trigger failed before admitting a workflow run",
				"job", job.Name, "reason", condition.Reason, "message", condition.Message)
			// A stale cached Job must not recover a run already admitted and pruned.
			patch := client.MergeFromWithOptions(job.DeepCopy(), client.MergeFromWithOptimisticLock{})
			if err := r.Patch(ctx, &job, patch); err != nil {
				return nil, err
			}
			run = workflow.TickRun(schedule, job.Name, workflow.TickTime(schedule.Name, job.Name))
			run.Annotations[agentzv1alpha1.WorkflowRunAnnotationTriggerFailure] = "The schedule's trigger failed before it could start this run"
			if err := r.Create(ctx, run); err != nil {
				return nil, err
			}
		}
		if !metav1.IsControlledBy(run, schedule) {
			continue
		}
		before := job.DeepCopy()
		if job.Annotations == nil {
			job.Annotations = make(map[string]string)
		}
		job.Annotations[triggerRunAnnotation] = string(run.UID)
		patch := client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})
		if err := r.Patch(ctx, &job, patch); err != nil {
			return nil, err
		}
	}
	return triggers, nil
}
