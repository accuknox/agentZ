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
	"context"
	"fmt"
	"log/slog"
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

	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	// cleanupPoll paces a cancelled batch's cleanup, because pods leave without
	// events this controller watches.
	cleanupPoll = 2 * time.Second
	// admissionPoll paces the search for steps Kueue can never admit.
	admissionPoll = 15 * time.Second
)

// BatchReconciler cancels the step batches of WorkflowRuns that ended,
// confirms each cancellation once nothing of the batch is left, and fails the
// steps Kueue can never admit.
type BatchReconciler struct {
	client.Client
	// APIReader lists step pods without caching every pod in the cluster.
	APIReader client.Reader
}

// +kubebuilder:rbac:groups=argoproj.io,resources=workflows,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;delete
// +kubebuilder:rbac:groups="",resources=pods/status,verbs=patch
// +kubebuilder:rbac:groups=kueue.x-k8s.io,resources=workloads,verbs=get;list;watch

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
		if !ended {
			// Anyone may delete a running step's pod, and its start with it.
			if steps.StartsUnrecorded(wf) {
				if _, err := r.recordTimes(ctx, wf); err != nil {
					return ctrl.Result{}, err
				}
			}
			return ctrl.Result{RequeueAfter: admissionPoll}, r.failInadmissible(ctx, wf)
		}
		if err := steps.Cancel(ctx, r.Client, wf); err != nil {
			return ctrl.Result{}, fmt.Errorf("cancel batch %s: %w", wf.Name, err)
		}
	}

	pods, err := r.recordTimes(ctx, wf)
	if err != nil {
		return ctrl.Result{}, err
	}
	for i := range pods.Items {
		if pods.Items[i].DeletionTimestamp != nil {
			continue
		}
		if err := r.Delete(ctx, &pods.Items[i]); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, fmt.Errorf("delete pod %s: %w", pods.Items[i].Name, err)
		}
	}
	workloads, err := r.workloads(ctx, wf)
	if err != nil {
		return ctrl.Result{}, err
	}
	// A Workflow Argo has not finished yet may still create pods.
	if len(pods.Items) > 0 || len(workloads) > 0 || !wf.Status.Phase.Completed() {
		return ctrl.Result{RequeueAfter: cleanupPoll}, nil
	}
	return ctrl.Result{}, steps.ConfirmCanceled(ctx, r.Client, wf)
}

// recordTimes keeps on the batch when the commands of its pods started and
// finished, and returns those pods.
func (r *BatchReconciler) recordTimes(ctx context.Context, wf *wfv1.Workflow) (*corev1.PodList, error) {
	pods := &corev1.PodList{}
	selector := client.MatchingLabels{agentzv1alpha1.ArgoWorkflowLabel: wf.Name}
	err := r.APIReader.List(ctx, pods, client.InNamespace(wf.Namespace), selector)
	if err != nil {
		return nil, fmt.Errorf("list pods of batch %s: %w", wf.Name, err)
	}
	if err := steps.RecordTimes(ctx, r.Client, wf, pods.Items); err != nil {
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

// workloads lists the Kueue workloads that a pod of the batch controls.
func (r *BatchReconciler) workloads(ctx context.Context, wf *wfv1.Workflow) ([]kueue.Workload, error) {
	list := &kueue.WorkloadList{}
	err := r.List(ctx, list, client.InNamespace(wf.Namespace), client.MatchingFields{WorkloadByBatchIndex: wf.Name})
	if err != nil {
		return nil, fmt.Errorf("list workloads of batch %s: %w", wf.Name, err)
	}
	return list.Items, nil
}

// failInadmissible fails each gated step whose workload Kueue can never
// admit. Failing the pod records the reason on the Argo node. Deleting a pod
// that is still pending would only make Argo create it again.
func (r *BatchReconciler) failInadmissible(ctx context.Context, wf *wfv1.Workflow) error {
	workloads, err := r.workloads(ctx, wf)
	if err != nil {
		return err
	}
	for i := range workloads {
		reason, never := inadmissible(&workloads[i])
		if !never {
			continue
		}
		owner := metav1.GetControllerOf(&workloads[i])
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
		patch := client.MergeFrom(pod.DeepCopy())
		pod.Status.Phase = corev1.PodFailed
		pod.Status.Reason = steps.InadmissibleReason
		pod.Status.Message = "this step can never be admitted: " + reason
		if err := r.Status().Patch(ctx, pod, patch); client.IgnoreNotFound(err) != nil {
			return fmt.Errorf("fail inadmissible pod %s: %w", pod.Name, err)
		}
	}
	return nil
}

// inadmissible explains why Kueue will never admit a workload: it was
// deactivated, or it needs more than the whole quota or a flavor it lacks.
func inadmissible(workload *kueue.Workload) (string, bool) {
	if workload.Spec.Active != nil && !*workload.Spec.Active {
		return "Kueue deactivated it", true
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
