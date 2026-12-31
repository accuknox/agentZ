package workflowrun

import (
	"context"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/runtime/configuration"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// StepRunReconciler prunes a conversation's StepRun once it has been idle for
// Retention. StepRuns of WorkflowRuns go with their run.
type StepRunReconciler struct {
	client.Client
	Retention time.Duration
}

// SetupWithManager reconciles StepRuns as they change.
func (r *StepRunReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&agentzv1alpha1.StepRun{}).Complete(r)
}

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=stepruns,verbs=get;list;watch;delete

// Reconcile deletes an idle conversation StepRun past its retention, or
// requeues until it is due.
func (r *StepRunReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var run agentzv1alpha1.StepRun
	if err := r.Get(ctx, req.NamespacedName, &run); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	owner := metav1.GetControllerOf(&run)
	conversation := owner != nil && owner.Kind == "Agent"
	if !conversation || run.Status.Active || r.Retention <= 0 || !run.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	// A disconnected worker can finish all attempts before the control
	// plane durably accepts their results.
	for _, receipt := range run.Status.Receipts {
		if receipt.State == agentzv1alpha1.ChatStepSending || receipt.State == agentzv1alpha1.ChatStepPending {
			return ctrl.Result{}, nil
		}
	}
	idle := run.CreationTimestamp
	if run.Status.IdleSince != nil {
		idle = *run.Status.IdleSince
	}
	if left := time.Until(idle.Add(r.Retention)); left > 0 {
		return ctrl.Result{RequeueAfter: left}, nil
	}
	// The gateway marks the run active before admitting work. Never prune a
	// run that changed between the cache read and this delete.
	return ctrl.Result{}, configuration.Delete(ctx, r.Client, &run)
}
