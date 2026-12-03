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
	"context"
	"fmt"
	"log/slog"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/accuknox/agentz/internal/gwreq"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// inFlightRecheck is how often an awake Agent is checked for work in flight,
// so its last renewal falls at most this long before the work ends. It is
// also how long an Agent stays up after the gateway could not confirm it is
// idle.
const inFlightRecheck = time.Minute

// reconcileActivity creates the Agent's activity Lease and decides how many
// replicas the Agent and its sinjector run: one while the Lease is within the
// tier's idle timeout, and zero once it has expired with nothing in flight.
// Once the Lease is a recheck old, work in flight renews it each recheck, so
// the Agent stays up a full idle timeout after the work ends. It returns when
// the decision must be made again. Everything derives from the Lease and
// cluster state, so a restart neither strands nor wrongly sleeps an Agent.
func (r *Reconciler) reconcileActivity(ctx context.Context, agt *agentzv1alpha1.Agent, idle time.Duration) (int32, time.Duration, error) {
	lease := &coordinationv1.Lease{}
	key := client.ObjectKey{Namespace: agt.Namespace, Name: agt.Name + agentzv1alpha1.AgentActivityLeaseSuffix}
	err := r.Get(ctx, key, lease)
	if apierr.IsNotFound(err) {
		labels := resourceLabels(agt)
		labels[agentzv1alpha1.AgentActivityLeaseLabel] = agt.Name
		lease = &coordinationv1.Lease{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace, Labels: labels},
			Spec:       coordinationv1.LeaseSpec{RenewTime: &metav1.MicroTime{Time: time.Now()}},
		}
		if err := ctrl.SetControllerReference(agt, lease, r.Scheme); err != nil {
			return 1, 0, fmt.Errorf("set controller reference: %w", err)
		}
		err = r.Create(ctx, lease)
	}
	if err != nil {
		return 1, 0, fmt.Errorf("ensure activity lease: %w", err)
	}
	if idle == 0 {
		return 1, 0, nil
	}
	var renewed time.Time
	if lease.Spec.RenewTime != nil {
		renewed = lease.Spec.RenewTime.Time
	}
	age := time.Since(renewed)
	recheck := min(idle, inFlightRecheck)
	if age < recheck {
		return 1, recheck - age, nil
	}

	expired := age >= idle
	if expired {
		dep := &appsv1.Deployment{}
		err = r.Get(ctx, client.ObjectKeyFromObject(agt), dep)
		// Without pods only a queued prompt can be in flight, and the
		// gateway's queue worker wakes the Agent for that.
		switch {
		case apierr.IsNotFound(err):
			return 0, 0, nil
		case err != nil:
			return 1, 0, fmt.Errorf("get deployment: %w", err)
		case *dep.Spec.Replicas == 0:
			return 0, 0, nil
		}
	}
	busy, err := r.inFlight(ctx, agt)
	if err != nil {
		slog.WarnContext(ctx, "keep Agent awake: cannot confirm it is idle",
			slog.String("namespace", agt.Namespace), slog.String("agent", agt.Name), slog.Any("err", err))
		return 1, inFlightRecheck, nil
	}
	switch {
	case busy:
		// Work in flight is activity: the idle timeout restarts from now.
		lease.Spec.RenewTime = &metav1.MicroTime{Time: time.Now()}
		if err := r.Update(ctx, lease); err != nil {
			return 1, 0, fmt.Errorf("renew activity lease: %w", err)
		}
		return 1, recheck, nil
	case expired:
		return 0, 0, nil
	}
	return 1, min(recheck, idle-age), nil
}

// inFlight reports a Running WorkflowRun for the Agent, or a turn or prompt
// the gateway reports in flight.
func (r *Reconciler) inFlight(ctx context.Context, agt *agentzv1alpha1.Agent) (bool, error) {
	runs := &agentzv1alpha1.WorkflowRunList{}
	if err := r.List(ctx, runs, client.InNamespace(agt.Namespace)); err != nil {
		return false, fmt.Errorf("list workflow runs: %w", err)
	}
	running := slices.ContainsFunc(runs.Items, func(run agentzv1alpha1.WorkflowRun) bool {
		return run.Spec.AgentName == agt.Name && run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseRunning
	})
	if running {
		return true, nil
	}
	resp, err := r.GatewayClient.GetAgentActivityWithResponse(ctx, agt.Name, gwreq.RequestEditor(r.TokenPath, agt.Namespace))
	if err != nil {
		return false, err
	}
	if resp.JSON200 == nil {
		return false, fmt.Errorf("check agent activity: %s", resp.Status())
	}
	return resp.JSON200.InFlight, nil
}

// agentForWake enqueues an Agent whose activity Lease moved while it sleeps.
// An awake Agent rechecks its Lease every inFlightRecheck anyway, so the
// renewals of a busy user cost no reconcile.
func (r *Reconciler) agentForWake(ctx context.Context, lease client.Object) []reconcile.Request {
	owner := metav1.GetControllerOf(lease)
	if owner == nil {
		return nil
	}
	key := client.ObjectKey{Namespace: lease.GetNamespace(), Name: owner.Name}
	dep := &appsv1.Deployment{}
	if err := r.Get(ctx, key, dep); err == nil && *dep.Spec.Replicas != 0 {
		return nil
	}
	return []reconcile.Request{{NamespacedName: key}}
}

// agentStopping reports whether the Agent's last sleep is still under way.
// A ReplicaSet ignores terminating pods, and one that has not yet acted on
// the scale-down deletes the old pod while creating the new one, so waking
// before the Deployment has reached zero and every old pod has finished would
// start a second writer on the Agent's ReadWriteOnce volume. The pods are read
// from the API server because ReplicaSet status can trail a pod it has just
// created.
func (r *Reconciler) agentStopping(ctx context.Context, agt *agentzv1alpha1.Agent) (bool, error) {
	dep := &appsv1.Deployment{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(agt), dep); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	if *dep.Spec.Replicas != 0 {
		return false, nil
	}
	if dep.Status.ObservedGeneration < dep.Generation || dep.Status.Replicas != 0 {
		return true, nil
	}
	pods := &corev1.PodList{}
	err := r.APIReader.List(ctx, pods, client.InNamespace(agt.Namespace), client.MatchingLabels(selectorLabels(agt)))
	if err != nil {
		return false, fmt.Errorf("list agent pods: %w", err)
	}
	return slices.ContainsFunc(pods.Items, func(pod corev1.Pod) bool {
		return pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed
	}), nil
}
