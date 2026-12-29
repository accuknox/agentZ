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

package workflowrun

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/resources"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// cleanupPoll paces a cancelled batch's cleanup, because pods leave without
	// events this controller watches.
	cleanupPoll = 2 * time.Second
	// admissionPoll paces the search for steps that can never start.
	admissionPoll = 15 * time.Second
	// registrationGrace is how long a held batch may wait for its submission
	// to register it. Submitting again creates no new batch after that.
	registrationGrace = 2 * time.Minute
)

// BatchReconciler finishes the release of registered step batches, cancels
// those of WorkflowRuns that ended, confirms each cancellation once nothing of
// the batch is left, and fails the steps that can never start.
type BatchReconciler struct {
	client.Client
	// APIReader lists step pods without caching every pod in the cluster, and
	// reads registrations past the cache.
	APIReader client.Reader
}

// +kubebuilder:rbac:groups=argoproj.io,resources=workflows,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;delete
// +kubebuilder:rbac:groups="",resources=pods/status,verbs=patch
// +kubebuilder:rbac:groups=kueue.x-k8s.io,resources=workloads,verbs=get;list;watch
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get

// Reconcile moves one batch toward its run's intent.
func (r *BatchReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	wf := &wfv1.Workflow{}
	if err := r.Get(ctx, req.NamespacedName, wf); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if steps.Settled(wf) {
		return ctrl.Result{}, nil
	}
	if !steps.Canceling(wf) {
		ended, err := r.runEnded(ctx, wf)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !ended && steps.Held(wf) {
			return r.release(ctx, wf)
		}
		if !ended {
			workloads, err := workloadsOf(ctx, r, wf)
			if err != nil {
				return ctrl.Result{}, err
			}
			// Anyone may delete a step's pod, and its times with it.
			if steps.TimesUnrecorded(wf, workloads) {
				if _, err := r.recordTimes(ctx, wf, workloads); err != nil {
					return ctrl.Result{}, err
				}
			}
			return ctrl.Result{RequeueAfter: admissionPoll}, r.failUnstartable(ctx, wf, workloads)
		}
		if err := steps.Cancel(ctx, r.Client, wf); err != nil {
			return ctrl.Result{}, fmt.Errorf("cancel batch %s: %w", wf.Name, err)
		}
		if steps.Settled(wf) {
			return ctrl.Result{}, nil
		}
	}

	workloads, err := workloadsOf(ctx, r, wf)
	if err != nil {
		return ctrl.Result{}, err
	}
	pods, err := r.recordTimes(ctx, wf, workloads)
	if err != nil {
		return ctrl.Result{}, err
	}
	for i := range pods.Items {
		if pods.Items[i].DeletionTimestamp != nil || steps.ResultPending(wf, &pods.Items[i]) {
			continue
		}
		if err := r.Delete(ctx, &pods.Items[i]); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, fmt.Errorf("delete pod %s: %w", pods.Items[i].Name, err)
		}
	}
	// A Workflow Argo has not finished yet may still create pods.
	if len(pods.Items) > 0 || len(workloads) > 0 || !wf.Status.Phase.Completed() {
		return ctrl.Result{RequeueAfter: cleanupPoll}, nil
	}
	return ctrl.Result{}, steps.ConfirmCanceled(ctx, r.Client, wf)
}

// release finishes a submission that registered its batch but was cut short
// before releasing it. It never registers a batch itself.
func (r *BatchReconciler) release(ctx context.Context, wf *wfv1.Workflow) (ctrl.Result, error) {
	registered, err := r.registered(ctx, wf)
	switch {
	case errors.Is(err, agentexec.ErrClosed):
	case err != nil:
		return ctrl.Result{}, fmt.Errorf("read registration of batch %s: %w", wf.Name, err)
	case registered:
		err := steps.Release(ctx, r.Client, wf)
		if err != nil && !errors.Is(err, steps.ErrCanceled) {
			return ctrl.Result{}, fmt.Errorf("release batch %s: %w", wf.Name, err)
		}
		return ctrl.Result{}, nil
	case time.Since(wf.CreationTimestamp.Time) < registrationGrace:
		return ctrl.Result{RequeueAfter: admissionPoll}, nil
	}
	if err := steps.Cancel(ctx, r.Client, wf); err != nil {
		return ctrl.Result{}, fmt.Errorf("cancel batch %s: %w", wf.Name, err)
	}
	return ctrl.Result{}, nil
}

func (r *BatchReconciler) registered(ctx context.Context, wf *wfv1.Workflow) (bool, error) {
	var stepRun agentzv1alpha1.StepRun
	key := client.ObjectKey{Namespace: wf.Namespace, Name: metav1.GetControllerOf(wf).Name}
	if err := r.APIReader.Get(ctx, key, &stepRun); err != nil {
		return false, err
	}
	parent := metav1.GetControllerOf(&stepRun)
	if parent.Kind == "Agent" {
		return agentexec.Registered(ctx, r.APIReader, &stepRun, wf)
	}
	var run agentzv1alpha1.WorkflowRun
	key.Name = parent.Name
	if err := r.APIReader.Get(ctx, key, &run); err != nil {
		return false, err
	}
	return run.UID == parent.UID && slices.Contains(run.Status.Batches, wf.UID), nil
}

// recordTimes keeps on the batch when its pods got capacity and when their
// commands started and finished, and returns those pods.
func (r *BatchReconciler) recordTimes(ctx context.Context, wf *wfv1.Workflow, workloads []kueue.Workload) (*corev1.PodList, error) {
	pods := &corev1.PodList{}
	selector := client.MatchingLabels{agentzv1alpha1.ArgoWorkflowLabel: wf.Name}
	err := r.APIReader.List(ctx, pods, client.InNamespace(wf.Namespace), selector)
	if err != nil {
		return nil, fmt.Errorf("list pods of batch %s: %w", wf.Name, err)
	}
	if err := steps.RecordTimes(ctx, r.Client, wf, pods.Items, workloads); err != nil {
		return nil, fmt.Errorf("record step times of batch %s: %w", wf.Name, err)
	}
	return pods, nil
}

func (r *BatchReconciler) runEnded(ctx context.Context, wf *wfv1.Workflow) (bool, error) {
	owner := metav1.GetControllerOf(wf)
	if owner == nil || owner.Kind != "StepRun" {
		return true, nil
	}
	var stepRun agentzv1alpha1.StepRun
	key := client.ObjectKey{Namespace: wf.Namespace, Name: owner.Name}
	err := r.Get(ctx, key, &stepRun)
	if apierrors.IsNotFound(err) {
		// The Workflow informer may beat the StepRun informer.
		err = r.APIReader.Get(ctx, key, &stepRun)
	}
	if err != nil {
		return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
	}
	parent := metav1.GetControllerOf(&stepRun)
	if stepRun.UID != owner.UID || !stepRun.DeletionTimestamp.IsZero() || parent == nil {
		return true, nil
	}
	if parent.Kind == "Agent" {
		return false, nil
	}
	if parent.Kind != "WorkflowRun" {
		return true, nil
	}
	var run agentzv1alpha1.WorkflowRun
	key.Name = parent.Name
	if err := r.Get(ctx, key, &run); err != nil {
		return apierrors.IsNotFound(err), client.IgnoreNotFound(err)
	}
	replaced := run.UID != parent.UID || !run.DeletionTimestamp.IsZero()
	return replaced || run.Status.Phase.Terminal(), nil
}

// WorkloadByBatchIndex indexes Kueue workloads by the batch of the pod that
// controls them.
const WorkloadByBatchIndex = "workloadByBatch"

// WorkloadBatch is the WorkloadByBatchIndex key of a workload. A workload
// outlives its pod briefly, so the key comes from the owner reference alone.
func WorkloadBatch(obj client.Object) []string {
	owner := metav1.GetControllerOf(obj)
	if owner == nil || owner.APIVersion != "v1" || owner.Kind != "Pod" {
		return nil
	}
	if batch := steps.PodBatch(owner.Name); batch != "" {
		return []string{batch}
	}
	return nil
}

// workloadsOf lists the Kueue workloads that a pod of the batch controls.
func workloadsOf(ctx context.Context, c client.Reader, wf *wfv1.Workflow) ([]kueue.Workload, error) {
	list := &kueue.WorkloadList{}
	err := c.List(ctx, list, client.InNamespace(wf.Namespace), client.MatchingFields{WorkloadByBatchIndex: wf.Name})
	if err != nil {
		return nil, fmt.Errorf("list workloads of batch %s: %w", wf.Name, err)
	}
	return list.Items, nil
}

// failUnstartable fails each step that Kueue can never admit or that no node
// took in time, which returns its capacity. Failing the pod records the cause on
// the Argo node. Deleting a pod that is still pending would only make Argo create
// it again.
func (r *BatchReconciler) failUnstartable(ctx context.Context, wf *wfv1.Workflow, workloads []kueue.Workload) error {
	for i := range workloads {
		owner := metav1.GetControllerOf(&workloads[i])
		cause, never := inadmissible(&workloads[i])
		admitted, ok := steps.AdmittedAt(&workloads[i])
		late := ok && time.Since(admitted) >= resources.UnschedulableLimit && steps.Unstarted(wf, owner.UID)
		if !never && !late {
			continue
		}
		pod := &corev1.Pod{}
		err := r.APIReader.Get(ctx, client.ObjectKey{Namespace: wf.Namespace, Name: owner.Name}, pod)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("get pod %s: %w", owner.Name, err)
		}
		if pod.UID != owner.UID || pod.Status.Phase != corev1.PodPending {
			continue
		}
		failed := pod.DeepCopy()
		failed.Status.Phase = corev1.PodFailed
		failed.Status.Reason, failed.Status.Message = steps.UnschedulableReason, steps.Unschedulable(pod)
		if never {
			queue := &kueue.ClusterQueue{}
			err := r.Get(ctx, client.ObjectKey{Name: pod.Labels[agentzv1alpha1.TenantNameLabel]}, queue)
			if client.IgnoreNotFound(err) != nil {
				return fmt.Errorf("get step quota: %w", err)
			}
			failed.Status.Reason, failed.Status.Message = steps.InadmissibleReason, steps.Inadmissible(pod, queue)
		}
		if failed.Status.Message == "" {
			continue
		}
		// The scheduler may bind the pod meanwhile.
		patch := client.MergeFromWithOptions(pod, client.MergeFromWithOptimisticLock{})
		if err := r.Status().Patch(ctx, failed, patch); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("fail pod %s: %w", pod.Name, err)
		}
		slog.WarnContext(ctx, "step cannot start",
			"namespace", pod.Namespace, "pod", pod.Name, "cause", cmp.Or(cause, failed.Status.Message))
	}
	return nil
}

// inadmissible explains to operators why Kueue will never admit a workload: it
// was deactivated, or it needs more than the whole quota or a flavor it lacks.
func inadmissible(workload *kueue.Workload) (string, bool) {
	if workload.Spec.Active != nil && !*workload.Spec.Active {
		return "Kueue deactivated its workload", true
	}
	reserved := apimeta.FindStatusCondition(workload.Status.Conditions, kueue.WorkloadQuotaReserved)
	if reserved == nil || reserved.Status != metav1.ConditionFalse {
		return "", false
	}
	switch reserved.Reason {
	case kueue.WorkloadQuotaReservedReasonExceedsMaxQuota, kueue.WorkloadQuotaReservedReasonNoMatchingFlavor:
		return reserved.Message, true
	}
	return "", false
}

// SetupWithManager reconciles step batches as they change and when their
// WorkflowRun does.
func (r *BatchReconciler) SetupWithManager(mgr ctrl.Manager) error {
	err := mgr.GetFieldIndexer().IndexField(context.Background(), &kueue.Workload{}, WorkloadByBatchIndex, WorkloadBatch)
	if err != nil {
		return err
	}
	isBatch := predicate.NewPredicateFuncs(func(obj client.Object) bool {
		_, ok := obj.GetLabels()[agentzv1alpha1.StepRunUIDLabel]
		return ok
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&wfv1.Workflow{}, builder.WithPredicates(isBatch)).
		Watches(&agentzv1alpha1.WorkflowRun{}, handler.EnqueueRequestsFromMapFunc(r.batchesOf)).
		Named("stepbatch").
		Complete(r)
}

func (r *BatchReconciler) batchesOf(ctx context.Context, run client.Object) []reconcile.Request {
	child := &agentzv1alpha1.StepRun{}
	if err := r.Get(ctx, steps.WorkflowKey(run), child); err != nil {
		if !apierrors.IsNotFound(err) {
			slog.ErrorContext(ctx, "find batches of WorkflowRun", "run", run.GetName(), "error", err)
		}
		return nil
	}
	list, err := steps.Batches(ctx, r, child)
	if err != nil {
		slog.ErrorContext(ctx, "list batches of WorkflowRun", "run", run.GetName(), "error", err)
		return nil
	}
	requests := make([]reconcile.Request, len(list))
	for i := range list {
		requests[i] = reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list[i])}
	}
	return requests
}
