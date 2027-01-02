// Package installation gives a customer cluster its Tenant.
package installation

import (
	"context"
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// Reconciler applies the installation's tier and organization policy to its Tenant.
type Reconciler struct {
	client.Client
}

var errAgentLimitReduced = errors.New("agent limit reduced")

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=installations,verbs=get;list;watch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=installations/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=tenants,verbs=get;list;watch;create;patch

// Reconcile updates the Tenant and reports whether the tier was accepted.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var installation agentzv1alpha1.Installation
	if err := r.Get(ctx, req.NamespacedName, &installation); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if err := r.applySubscriptionPolicy(ctx, &installation); err != nil {
		return ctrl.Result{}, fmt.Errorf("apply subscription policy: %w", err)
	}
	status, reason, message, err := r.applyTier(ctx, installation.Spec)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("apply tier: %w", err)
	}
	before := installation.DeepCopy()
	installation.Status.SetCondition(ctrlutil.Condition(
		installation.Generation,
		agentzv1alpha1.InstallationConditionTierApplied,
		status,
		reason,
		message,
	))
	if equality.Semantic.DeepEqual(before.Status, installation.Status) {
		return ctrl.Result{}, nil
	}
	patch := client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{})
	if err := r.Status().Patch(ctx, &installation, patch); err != nil {
		return ctrl.Result{}, fmt.Errorf("update installation status: %w", err)
	}
	return ctrl.Result{}, nil
}

// A rejected tier must not keep a withdrawn permission in effect.
func (r *Reconciler) applySubscriptionPolicy(ctx context.Context, installation *agentzv1alpha1.Installation) error {
	id := installation.Spec.Identity
	if id == nil {
		return nil
	}
	key := client.ObjectKey{
		Name: agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, id.OrganizationID),
	}
	var tenant agentzv1alpha1.Tenant
	if err := r.Get(ctx, key, &tenant); err != nil {
		return client.IgnoreNotFound(err)
	}
	allowed := meta.IsStatusConditionTrue(installation.Status.Conditions, agentzv1alpha1.InstallationConditionClaudeSubscription)
	foreign := tenant.Spec.OrganizationID != id.OrganizationID
	if foreign || tenant.Spec.AllowClaudeSubscription == allowed {
		return nil
	}
	patch := client.MergeFromWithOptions(tenant.DeepCopy(), client.MergeFromWithOptimisticLock{})
	tenant.Spec.AllowClaudeSubscription = allowed
	return r.Patch(ctx, &tenant, patch)
}

func (r *Reconciler) applyTier(ctx context.Context, spec agentzv1alpha1.InstallationSpec) (metav1.ConditionStatus, string, string, error) {
	if spec.Identity == nil {
		return metav1.ConditionFalse, agentzv1alpha1.InstallationReasonNotJoined, "The cluster has not joined AgentZ yet", nil
	}
	organizationID := spec.Identity.OrganizationID
	// No owner reference: deleting the Installation must never delete Agents.
	tenant := &agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{
			Name: agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID),
		},
	}
	var current int32
	_, err := controllerutil.CreateOrPatch(ctx, r.Client, tenant, func() error {
		// The API server rejects a lower count on update. This covers an
		// Installation that was deleted and created again.
		if tenant.Spec.TierSpec != nil {
			current = tenant.Spec.TierSpec.Agents.Count
		}
		if current > spec.Tier.Agents.Count {
			return errAgentLimitReduced
		}
		tenant.Spec.OrganizationID = organizationID
		tenant.Spec.Tier = agentzv1alpha1.TierCustom
		tenant.Spec.TierSpec = spec.Tier.DeepCopy()
		return nil
	})
	switch {
	case errors.Is(err, errAgentLimitReduced):
		message := fmt.Sprintf(
			"The agent limit can only be increased. It is %d and the Installation asks for %d",
			current,
			spec.Tier.Agents.Count,
		)
		return metav1.ConditionFalse, agentzv1alpha1.InstallationReasonAgentLimitReduced, message, nil
	case apierrors.IsInvalid(err):
		return metav1.ConditionFalse, agentzv1alpha1.InstallationReasonRejected, err.Error(), nil
	case err != nil:
		return "", "", "", err
	}
	return metav1.ConditionTrue, agentzv1alpha1.InstallationReasonApplied, "The Tenant uses this tier", nil
}

// SetupWithManager sets up the controller with the Manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	generationChanged := builder.WithPredicates(predicate.GenerationChangedPredicate{})
	installation := handler.EnqueueRequestsFromMapFunc(func(context.Context, client.Object) []reconcile.Request {
		return []reconcile.Request{{NamespacedName: client.ObjectKey{Name: agentzv1alpha1.InstallationName}}}
	})
	return ctrl.NewControllerManagedBy(mgr).
		For(&agentzv1alpha1.Installation{}).
		Watches(&agentzv1alpha1.Tenant{}, installation, generationChanged).
		Named("installation").
		Complete(r)
}
