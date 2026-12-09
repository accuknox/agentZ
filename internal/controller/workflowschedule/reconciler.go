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

package workflowschedule

import (
	"context"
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

	"github.com/accuknox/agentz/internal/resources"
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

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflowschedules,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflowschedules/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflowruns,verbs=get;list;watch;create;delete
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
		return ctrl.Result{}, r.failSchedule(ctx, schedule, fmt.Errorf("controller image is not configured"))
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
	tier, err := r.Tiers.ForNamespace(ctx, r.Client, schedule.Namespace)
	if err != nil {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
	}
	cronJob, err := r.reconcileCronJob(ctx, schedule, tier.Placement)
	if err != nil {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
	}
	activeJobs, err := r.reconcileTriggers(ctx, schedule, cronJob)
	if err != nil {
		return ctrl.Result{}, err
	}
	err = r.pruneRuns(ctx, schedule, activeJobs)
	if err != nil {
		return ctrl.Result{}, r.failSchedule(ctx, schedule, err)
	}
	err = r.refreshStatus(ctx, schedule, cronJob)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		return ctrl.Result{}, fmt.Errorf("refresh schedule status: %w", err)
	}

	return ctrl.Result{}, nil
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
	return []reconcile.Request{{NamespacedName: client.ObjectKey{Namespace: object.GetNamespace(), Name: name}}}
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
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&schedules.Items[i])})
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
		status.ObservedGeneration = schedule.Generation
		status.SetCondition(metav1.Condition{
			Type:               agentzv1alpha1.WorkflowScheduleConditionReady,
			Status:             metav1.ConditionFalse,
			Reason:             agentzv1alpha1.WorkflowScheduleReasonReconcileFailed,
			Message:            err.Error(),
			ObservedGeneration: schedule.Generation,
		})
		status.SetCondition(metav1.Condition{
			Type:               agentzv1alpha1.WorkflowScheduleConditionProgressing,
			Status:             metav1.ConditionFalse,
			Reason:             agentzv1alpha1.WorkflowScheduleReasonReconcileFailed,
			Message:            err.Error(),
			ObservedGeneration: schedule.Generation,
		})
	})
	if updateErr != nil {
		return fmt.Errorf("update schedule status: %w", updateErr)
	}
	return err
}

func (r *Reconciler) refreshStatus(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule, cronJob *batchv1.CronJob) error {
	runs, err := r.listOwnedRuns(ctx, schedule)
	if err != nil {
		return err
	}

	var lastRun *agentzv1alpha1.WorkflowRun
	for i := range runs {
		run := &runs[i]
		if lastRun == nil || run.CreationTimestamp.After(lastRun.CreationTimestamp.Time) {
			lastRun = run
		}
	}

	return r.updateStatus(ctx, schedule, func(status *agentzv1alpha1.WorkflowScheduleStatus) {
		status.ObservedGeneration = schedule.Generation
		status.CronJobName = cronJob.Name
		status.LastScheduledAt = cronJob.Status.LastScheduleTime
		status.LastRunName = ""
		if lastRun != nil {
			status.LastRunName = lastRun.Name
		}
		status.SetCondition(metav1.Condition{
			Type:               agentzv1alpha1.WorkflowScheduleConditionReady,
			Status:             metav1.ConditionTrue,
			Reason:             agentzv1alpha1.WorkflowScheduleReasonCronJobReady,
			Message:            "cronjob is ready",
			ObservedGeneration: schedule.Generation,
		})
		progressing := metav1.ConditionTrue
		if schedule.Spec.Suspend {
			progressing = metav1.ConditionFalse
		}
		status.SetCondition(metav1.Condition{
			Type:               agentzv1alpha1.WorkflowScheduleConditionProgressing,
			Status:             progressing,
			Reason:             agentzv1alpha1.WorkflowScheduleReasonCronJobReady,
			Message:            "cronjob is reconciled",
			ObservedGeneration: schedule.Generation,
		})
	})
}

func (r *Reconciler) pruneRuns(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule, activeJobs map[string]struct{}) error {
	runs, err := r.listOwnedRuns(ctx, schedule)
	if err != nil {
		return err
	}

	successful := []agentzv1alpha1.WorkflowRun{}
	failed := []agentzv1alpha1.WorkflowRun{}
	for _, run := range runs {
		if _, active := activeJobs[run.Name]; active {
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
		return right.CreationTimestamp.Compare(left.CreationTimestamp.Time)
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

func (r *Reconciler) deleteRunsAfterLimit(ctx context.Context, runs []agentzv1alpha1.WorkflowRun, limit int32) error {
	for i := int(limit); i < len(runs); i++ {
		err := r.Delete(ctx, &runs[i])
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete workflow run %s: %w", runs[i].Name, err)
		}
	}
	return nil
}

func (r *Reconciler) updateStatus(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule, mutate func(*agentzv1alpha1.WorkflowScheduleStatus)) error {
	current := &agentzv1alpha1.WorkflowSchedule{}
	err := r.Get(ctx, client.ObjectKeyFromObject(schedule), current)
	if err != nil {
		return err
	}
	status := current.Status.DeepCopy()
	mutate(status)
	if reflect.DeepEqual(current.Status, *status) {
		return nil
	}
	patch := client.MergeFrom(current.DeepCopy())
	current.Status = *status
	return r.Status().Patch(ctx, current, patch)
}

// reconcileTriggers records admission before pruning runs, recovering ticks that failed to admit one.
func (r *Reconciler) reconcileTriggers(ctx context.Context, schedule *agentzv1alpha1.WorkflowSchedule, cronJob *batchv1.CronJob) (map[string]struct{}, error) {
	jobs := &batchv1.JobList{}
	selector := client.MatchingLabels{workflowScheduleLabel: schedule.Name}
	err := r.List(ctx, jobs, client.InNamespace(schedule.Namespace), selector)
	if err != nil {
		return nil, err
	}
	activeJobs := make(map[string]struct{})
	for _, job := range jobs.Items {
		owner := metav1.GetControllerOf(&job)
		if owner == nil || owner.UID != cronJob.UID {
			continue
		}
		finished := slices.ContainsFunc(job.Status.Conditions, func(condition batchv1.JobCondition) bool {
			ended := condition.Type == batchv1.JobComplete || condition.Type == batchv1.JobFailed
			return ended && condition.Status == corev1.ConditionTrue
		})
		if !finished {
			activeJobs[job.Name] = struct{}{}
		}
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
			run = workflow.ScheduledRun(schedule, job.Name)
			run.Annotations = map[string]string{
				agentzv1alpha1.WorkflowRunAnnotationTriggerFailure: "The schedule's trigger failed before it could start this run",
			}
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
	return activeJobs, nil
}
