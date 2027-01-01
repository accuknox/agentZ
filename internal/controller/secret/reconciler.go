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

package secret

import (
	"context"
	"fmt"
	"slices"
	"strings"

	baoapi "github.com/openbao/openbao/api/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/custody"
	secretstore "github.com/accuknox/agentz/internal/secret"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// SecretReconciler reconciles Secret lifecycle and runtime status.
type SecretReconciler struct {
	client.Client
	Bao                    *baoapi.Client
	OpenBaoSecretMountPath string
	// CustomerCluster is set where credentials arrive encrypted.
	CustomerCluster bool
}

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=secrets,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=secrets/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=secrets/finalizers,verbs=update

// Reconcile moves Secret runtime state toward the declared spec.
func (r *SecretReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	secret := &agentzv1alpha1.Secret{}
	if err := r.Get(ctx, req.NamespacedName, secret); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if secret.DeletionTimestamp.IsZero() {
		// A secret reserved without a finalizer has nothing stored, and its name
		// must be free as soon as the reservation is deleted.
		if secret.Spec.Revision != "" {
			err := ctrlutil.AddFinalizer(ctx, r.Client, secret, agentzv1alpha1.SecretFinalizer)
			if err != nil {
				return ctrl.Result{}, err
			}
		}
		if err := r.reconcileActive(ctx, secret); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, r.retireSuperseded(ctx, secret)
	}

	if err := r.deleteRuntime(ctx, secret); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, ctrlutil.RemoveFinalizer(ctx, r.Client, secret, agentzv1alpha1.SecretFinalizer)
}

// SetupWithManager sets up the controller with the Manager.
func (r *SecretReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&agentzv1alpha1.Secret{}).
		Named("secret").
		Complete(r)
}

func (r *SecretReconciler) reconcileActive(ctx context.Context, secret *agentzv1alpha1.Secret) error {
	path := secretstore.SecretPath(secret, secret.Spec.Revision)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.Secret{}
		if err := r.Get(ctx, client.ObjectKeyFromObject(secret), current); err != nil {
			return err
		}
		observed := current.Status.ObservedGeneration == current.Generation
		hasRuntime := current.Status.State != "" && current.Status.RuntimeRef != nil
		if observed && hasRuntime && current.Status.RuntimeRef.Path == path {
			return nil
		}

		status := current.Status
		status.ObservedGeneration = current.Generation
		status.State = agentzv1alpha1.SecretStateAccepted
		status.RuntimeRef = &agentzv1alpha1.SecretRuntimeRef{Path: path}
		now := metav1.Now()
		status.LastRuntimeUpdateTime = &now
		status.TokenExpiryTime = nil
		status.LastRefreshFailureReason = ""
		status.LastRefreshFailureMessage = ""
		status.LastRefreshFailureTime = nil
		accepted := ctrlutil.Condition(
			current.Generation,
			agentzv1alpha1.SecretConditionAccepted,
			metav1.ConditionTrue,
			agentzv1alpha1.SecretReasonAccepted,
			"Secret runtime is pending",
		)
		secretstore.SetCondition(&status, accepted)
		current.Status = status
		return r.Status().Update(ctx, current)
	})
}

// retireSuperseded removes replaced credentials once the Agent's proxy reports
// using the current one. A sleeping Agent reports when it wakes.
func (r *SecretReconciler) retireSuperseded(ctx context.Context, secret *agentzv1alpha1.Secret) error {
	inUse := secret.Status.State == agentzv1alpha1.SecretStateReady &&
		secret.Status.ObservedGeneration == secret.Generation &&
		secret.Status.RuntimeRef != nil &&
		secret.Status.RuntimeRef.Path == secretstore.SecretPath(secret, secret.Spec.Revision)
	if !inUse || len(secret.Spec.SupersededRevisions) == 0 {
		return nil
	}
	if err := r.retire(ctx, secret, secret.Spec.SupersededRevisions...); err != nil {
		return err
	}
	retired := secret.DeepCopy()
	retired.Spec.SupersededRevisions = nil
	patch := client.MergeFromWithOptions(secret, client.MergeFromWithOptimisticLock{})
	if err := r.Patch(ctx, retired, patch); err != nil {
		return fmt.Errorf("record retired secret revisions: %w", err)
	}
	return nil
}

func (r *SecretReconciler) deleteRuntime(ctx context.Context, secret *agentzv1alpha1.Secret) error {
	staged := strings.TrimPrefix(secret.Annotations[agentzv1alpha1.SecretStagedRevisionAnnotation], "-")
	revisions := slices.Concat(secret.Spec.SupersededRevisions, []string{secret.Spec.Revision, staged})
	revisions = slices.DeleteFunc(revisions, func(revision string) bool { return revision == "" })
	return r.retire(ctx, secret, revisions...)
}

func (r *SecretReconciler) retire(ctx context.Context, secret *agentzv1alpha1.Secret, revisions ...string) error {
	remove := custody.Remover(r.Bao.KVv2(r.OpenBaoSecretMountPath), r.CustomerCluster)
	for _, revision := range revisions {
		if err := remove(ctx, secretstore.SecretPath(secret, revision)); err != nil {
			return fmt.Errorf("retire secret %s revision %s: %w", secret.Name, revision, err)
		}
	}
	return nil
}
