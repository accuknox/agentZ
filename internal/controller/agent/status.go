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

package agent

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierr "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// blocker is what keeps an Agent from running.
type blocker struct {
	reason  string
	message string
	failed  bool
	// hold leaves every pod in place, because the storage would not survive them.
	hold bool
}

// updateAgentStatus records the Agent's conditions and reports whether it is
// waking, which needs polling for the time limits on a wake.
func (r *Reconciler) updateAgentStatus(ctx context.Context, key types.NamespacedName, blocked *blocker, awake bool) (bool, error) {
	var waking bool
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		waking = false
		agt := &agentzv1alpha1.Agent{}
		err := r.Get(ctx, key, agt)
		if err != nil {
			return client.IgnoreNotFound(err)
		}

		svc := &corev1.Service{}
		svcErr := r.Get(ctx, key, svc)
		if svcErr != nil && !apierr.IsNotFound(svcErr) {
			return fmt.Errorf("get service: %w", svcErr)
		}

		dep := &appsv1.Deployment{}
		depErr := r.Get(ctx, key, dep)
		if depErr != nil && !apierr.IsNotFound(depErr) {
			return fmt.Errorf("get deployment: %w", depErr)
		}

		status := agt.Status.DeepCopy()
		status.ServiceName = ""
		status.URL = ""
		if svcErr == nil {
			status.ServiceName = svc.Name
			status.URL = fmt.Sprintf("http://%s.%s.svc.cluster.local:4096", svc.Name, svc.Namespace)
		}
		status.ObservedGeneration = agt.Generation
		set := func(t agentzv1alpha1.ConditionType, s metav1.ConditionStatus, reason, message string) {
			status.SetCondition(ctrlutil.Condition(agt.Generation, t.String(), s, reason, message))
		}
		ready, degraded := agentzv1alpha1.ConditionTypeReady, agentzv1alpha1.ConditionTypeDegraded
		progressing := agentzv1alpha1.ConditionTypeProgressing
		yes, no := metav1.ConditionTrue, metav1.ConditionFalse
		// Only a wake from sleep reads as Waking. Rollouts keep their own reasons
		// until no node takes their pods.
		lastReady := apimeta.FindStatusCondition(agt.Status.Conditions, ready.String())
		var lastReason string
		if lastReady != nil {
			lastReason = lastReady.Reason
		}
		wasAsleep := lastReason == agentzv1alpha1.ReasonAsleep || lastReason == agentzv1alpha1.ReasonWaking
		switch {
		case blocked != nil:
			moving, failing := yes, no
			if blocked.failed {
				moving, failing = no, yes
			}
			set(ready, no, blocked.reason, blocked.message)
			set(progressing, moving, blocked.reason, blocked.message)
			set(degraded, failing, blocked.reason, blocked.message)
		case !awake:
			const message = "Agent is asleep after its idle timeout"
			set(ready, no, agentzv1alpha1.ReasonAsleep, message)
			set(progressing, no, agentzv1alpha1.ReasonAsleep, message)
			set(degraded, no, agentzv1alpha1.ReasonAsleep, "Agent is asleep")
		case dep.Name == "":
			set(progressing, yes, agentzv1alpha1.ReasonDeploymentCreating, "Waiting for deployment to be created")
			set(ready, no, agentzv1alpha1.ReasonDeploymentNotReady, "Deployment has not been created yet")
			set(degraded, no, agentzv1alpha1.ReasonDeploymentCreating, "Agent is being created")
		case dep.Status.ReadyReplicas > 0 && (!r.CustomerCluster || rolledOut(dep)):
			set(ready, yes, agentzv1alpha1.ReasonDeploymentReady, "Agent deployment is ready")
			set(progressing, no, agentzv1alpha1.ReasonDeploymentReady, "Agent deployment is ready")
			set(degraded, no, agentzv1alpha1.ReasonDeploymentReady, "Agent deployment is healthy")
		default:
			pods := &corev1.PodList{}
			err := r.List(ctx, pods, client.InNamespace(agt.Namespace), client.MatchingLabels(selectorLabels(agt)))
			if err != nil {
				return fmt.Errorf("list agent pods: %w", err)
			}
			sinjectorPods := &corev1.PodList{}
			err = r.List(ctx, sinjectorPods, client.InNamespace(agt.Namespace), client.MatchingLabels(sinjectorSelectorLabels(agt)))
			if err != nil {
				return fmt.Errorf("list sinjector pods: %w", err)
			}
			failed := agt.Status.FailedWake() != ""
			progress, shortage, cause := wakeProgress(pods.Items, sinjectorPods.Items, failed, time.Now())
			waking = progress != agentzv1alpha1.ReasonWakeFailed
			if !wasAsleep && !failed && shortage == "" {
				waking = progress == agentzv1alpha1.ReasonScheduling
				set(ready, no, agentzv1alpha1.ReasonDeploymentNotReady, "Waiting for agent pods to become ready")
				set(progressing, yes, agentzv1alpha1.ReasonDeploymentUpdating, "Waiting for deployment rollout")
				set(degraded, no, agentzv1alpha1.ReasonDeploymentUpdating, "Agent deployment is progressing")
				break
			}
			message, progressState, degradedState := "Agent is waking up", yes, no
			switch {
			case waking:
			case failed:
				// The failure keeps the cause it was first reported with.
				message = apimeta.FindStatusCondition(agt.Status.Conditions, degraded.String()).Message
				progressState, degradedState = no, yes
			default:
				message, progressState, degradedState = cmp.Or(shortage, "Agent could not wake up"), no, yes
				slog.WarnContext(ctx, "Agent start failed",
					slog.String("namespace", agt.Namespace), slog.String("agent", agt.Name), slog.String("cause", cause))
			}
			set(ready, no, agentzv1alpha1.ReasonWaking, message)
			set(progressing, progressState, progress, message)
			set(degraded, degradedState, progress, message)
		}
		return ctrlutil.PatchStatus(ctx, r.Client, agt, &agt.Status, status)
	})
	return waking, err
}

// rolledOut reports whether dep's pod runs its current spec. Until then a ready
// replica is the outgoing pod, which Recreate stops first.
func rolledOut(dep *appsv1.Deployment) bool {
	return dep.Status.ObservedGeneration >= dep.Generation && dep.Status.UpdatedReplicas > 0
}

func (r *Reconciler) setDegradedStatus(ctx context.Context, key types.NamespacedName, gen int64, recErr error) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		agt := &agentzv1alpha1.Agent{}
		err := r.Get(ctx, key, agt)
		if err != nil {
			return client.IgnoreNotFound(err)
		}

		status := agt.Status.DeepCopy()
		status.ObservedGeneration = gen
		degradedReason := agentzv1alpha1.ReasonReconcileFailed
		if errors.Is(recErr, errPodCreateFailed) {
			degradedReason = agentzv1alpha1.ReasonPodCreateFailed
		}
		set := func(t agentzv1alpha1.ConditionType, s metav1.ConditionStatus, reason, message string) {
			status.SetCondition(ctrlutil.Condition(gen, t.String(), s, reason, message))
		}
		failed := agentzv1alpha1.ReasonReconcileFailed
		set(agentzv1alpha1.ConditionTypeReady, metav1.ConditionFalse, failed, "Agent reconcile failed")
		set(agentzv1alpha1.ConditionTypeProgressing, metav1.ConditionFalse, failed, "Agent reconcile failed")
		set(agentzv1alpha1.ConditionTypeDegraded, metav1.ConditionTrue, degradedReason, recErr.Error())
		return ctrlutil.PatchStatus(ctx, r.Client, agt, &agt.Status, status)
	})
}
