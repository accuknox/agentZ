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
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
	resourcehelper "k8s.io/component-helpers/resource"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/accuknox/agentz/internal/gwreq"
	"github.com/accuknox/agentz/internal/resources"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// inFlightRecheck is how often an awake Agent is checked for work in flight,
// so its last renewal falls at most this long before the work ends. It is
// also how long an Agent stays up after the gateway could not confirm it is
// idle.
const inFlightRecheck = time.Minute

// wakePoll is how often an Agent is checked while it stops or wakes, for the
// time limits on a wake. Events on its pods and Deployment report the rest.
const wakePoll = 15 * time.Second

// PodLabels selects the pods of every Agent and sinjector, the only pods the
// Agent controller watches.
var PodLabels = func() labels.Selector {
	name, err := labels.NewRequirement("app.kubernetes.io/name", selection.In, []string{
		agentzv1alpha1.AgentAppName, agentzv1alpha1.SinjectorAppName,
	})
	if err != nil {
		panic(err)
	}
	return labels.SelectorFromSet(labels.Set{"agentz.accuknox.com/managed": "true"}).Add(*name)
}()

// reconcileActivity creates the Agent's activity Lease and decides how many
// replicas the Agent and its sinjector run: one while the Lease is within the
// tier's idle timeout, and zero once it has expired with nothing in flight.
// Once the Lease is a recheck old, work in flight renews it each recheck, so
// the Agent stays up a full idle timeout after the work ends. It returns when
// the decision must be made again. Everything derives from the Lease and
// cluster state, so a restart neither strands nor wrongly sleeps an Agent.
//
// On a customer cluster an Agent whose images are held sleeps as soon as
// nothing is in flight, and wakes on its new images.
func (r *Reconciler) reconcileActivity(ctx context.Context, agt *agentzv1alpha1.Agent, idle time.Duration) (int32, time.Duration, error) {
	lease := &coordinationv1.Lease{}
	key := activityLeaseKey(agt)
	err := r.Get(ctx, key, lease)
	if apierr.IsNotFound(err) {
		leaseLabels := resourceLabels(agt)
		leaseLabels[agentzv1alpha1.AgentActivityLeaseLabel] = agt.Name
		lease = &coordinationv1.Lease{
			ObjectMeta: metav1.ObjectMeta{
				Name:      key.Name,
				Namespace: key.Namespace,
				Labels:    leaseLabels,
			},
			Spec: coordinationv1.LeaseSpec{RenewTime: &metav1.MicroTime{Time: time.Now()}},
		}
		if err := ctrl.SetControllerReference(agt, lease, r.Scheme); err != nil {
			return 1, 0, fmt.Errorf("set controller reference: %w", err)
		}
		err = r.Create(ctx, lease)
	}
	if err != nil {
		return 1, 0, fmt.Errorf("ensure activity lease: %w", err)
	}
	held, err := r.imagesHeld(ctx, agt)
	if err != nil {
		return 1, 0, err
	}
	if idle == 0 && !held {
		return 1, 0, nil
	}
	var renewed time.Time
	if lease.Spec.RenewTime != nil {
		renewed = lease.Spec.RenewTime.Time
	}
	age := time.Since(renewed)
	recheck := inFlightRecheck
	if idle > 0 {
		recheck = min(idle, recheck)
	}
	if age < recheck {
		return 1, recheck - age, nil
	}

	expired := idle > 0 && age >= idle
	ask := true
	if expired || r.CustomerCluster {
		dep := &appsv1.Deployment{}
		err = r.Get(ctx, client.ObjectKeyFromObject(agt), dep)
		if client.IgnoreNotFound(err) != nil {
			return 1, 0, fmt.Errorf("get deployment: %w", err)
		}
		up := ptr.Deref(dep.Spec.Replicas, 0) > 0
		// Without pods only a queued prompt can be in flight, and the gateway's
		// queue worker wakes the Agent for that.
		if expired && !up {
			return 0, 0, nil
		}
		// A held Agent restarts before its idle timeout. While it stops or starts
		// it cannot report its turns, so it is only asked when the answer could
		// stop it.
		ready := up && apimeta.IsStatusConditionTrue(agt.Status.Conditions, agentzv1alpha1.ConditionTypeReady.String())
		ask = ready || expired || held
	}
	busy, err := r.stepsInFlight(ctx, agt)
	if err == nil && !busy && ask {
		busy, err = r.turnInFlight(ctx, agt)
	}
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
	case expired, held:
		// The gateway renews the Lease before it sends the Agent work, so
		// marking the Lease as read orders the sleep with that work: a renewal
		// since the read fails this write, and a later one finds the mark.
		metav1.SetMetaDataAnnotation(&lease.ObjectMeta, agentzv1alpha1.AgentAsleepAnnotation, "true")
		err = r.Update(ctx, lease)
		if apierr.IsConflict(err) {
			return 1, recheck, nil
		}
		if err != nil {
			return 1, 0, fmt.Errorf("mark activity lease asleep: %w", err)
		}
		return 0, 0, nil
	}
	return 1, min(recheck, idle-age), nil
}

// runningRunAgentIndex indexes Running WorkflowRuns by their Agent, so an
// idle check never reads the runs a namespace retains.
const runningRunAgentIndex = "agentz.runningWorkflowRun.agentName"

func runningRunAgent(obj client.Object) []string {
	run := obj.(*agentzv1alpha1.WorkflowRun)
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
		return nil
	}
	return []string{run.Spec.AgentName}
}

const activeStepsAgentIndex = "agentz.activeStepRun.agentName"

func activeStepsAgent(obj client.Object) []string {
	run := obj.(*agentzv1alpha1.StepRun)
	if !run.Status.Active {
		return nil
	}
	return []string{run.Spec.AgentName}
}

// A chat can end its turn while its steps still need the Agent's proxy.
func (r *Reconciler) stepsInFlight(ctx context.Context, agt *agentzv1alpha1.Agent) (bool, error) {
	runs := &agentzv1alpha1.WorkflowRunList{}
	err := r.List(ctx, runs, client.InNamespace(agt.Namespace), client.MatchingFields{runningRunAgentIndex: agt.Name})
	if err != nil {
		return false, fmt.Errorf("list workflow runs: %w", err)
	}
	if len(runs.Items) > 0 {
		return true, nil
	}
	steps := &agentzv1alpha1.StepRunList{}
	err = r.List(ctx, steps, client.InNamespace(agt.Namespace), client.MatchingFields{activeStepsAgentIndex: agt.Name})
	if err != nil {
		return false, fmt.Errorf("list active step runs: %w", err)
	}
	return len(steps.Items) > 0, nil
}

// turnInFlight asks the gateway for a queued prompt or a running turn.
func (r *Reconciler) turnInFlight(ctx context.Context, agt *agentzv1alpha1.Agent) (bool, error) {
	resp, err := r.GatewayClient.GetAgentActivityWithResponse(ctx, agt.Name, gwreq.RequestEditor(r.TokenPath, agt.Namespace))
	if err != nil {
		return false, err
	}
	if resp.JSON200 == nil {
		return false, fmt.Errorf("check agent activity: %s", resp.Status())
	}
	return resp.JSON200.InFlight, nil
}

// agentForWake enqueues an Agent whose activity Lease moved while it sleeps
// or after its wake failed. An awake Agent rechecks its Lease every
// inFlightRecheck anyway, so the renewals of a busy user cost no reconcile.
func (r *Reconciler) agentForWake(ctx context.Context, lease client.Object) []reconcile.Request {
	owner := metav1.GetControllerOf(lease)
	if owner == nil {
		return nil
	}
	key := client.ObjectKey{Namespace: lease.GetNamespace(), Name: owner.Name}
	dep := &appsv1.Deployment{}
	if err := r.Get(ctx, key, dep); err == nil && *dep.Spec.Replicas != 0 {
		agt := &agentzv1alpha1.Agent{}
		if err := r.Get(ctx, key, agt); err == nil && agt.Status.FailedWake() == "" {
			return nil
		}
	}
	return []reconcile.Request{{NamespacedName: key}}
}

// agentForPod enqueues the Agent a pod or its sinjector's pod belongs to,
// whose wake it may advance.
func agentForPod(_ context.Context, pod client.Object) []reconcile.Request {
	name := pod.GetLabels()[agentzv1alpha1.AgentLabel]
	if name == "" {
		name = pod.GetLabels()[sinjectorLabel]
	}
	return []reconcile.Request{{NamespacedName: client.ObjectKey{Namespace: pod.GetNamespace(), Name: name}}}
}

// wakeRetried reports a request to retry the Agent's failed wake. The Agent
// and its sinjector then stop like a sleep, so their next pods start with
// fresh backoff and the Agent's never beside the failed one on the same
// volume.
func (r *Reconciler) wakeRetried(ctx context.Context, agt *agentzv1alpha1.Agent) (bool, error) {
	failed := agt.Status.FailedWake()
	if failed == "" {
		return false, nil
	}
	lease := &coordinationv1.Lease{}
	if err := r.Get(ctx, activityLeaseKey(agt), lease); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	// No wake fails within stuckLimit of creating its pod, so a retried failure
	// and the next one never share a time.
	return lease.Annotations[agentzv1alpha1.AgentWakeRetryAnnotation] == failed, nil
}

// markAwake lets the gateway send the Agent work again. It runs only once the
// Agent's last sleep has finished, so no work can reach a stopping pod.
func (r *Reconciler) markAwake(ctx context.Context, agt *agentzv1alpha1.Agent) error {
	lease := &coordinationv1.Lease{}
	if err := r.Get(ctx, activityLeaseKey(agt), lease); err != nil {
		return client.IgnoreNotFound(err)
	}
	if _, asleep := lease.Annotations[agentzv1alpha1.AgentAsleepAnnotation]; !asleep {
		return nil
	}
	delete(lease.Annotations, agentzv1alpha1.AgentAsleepAnnotation)
	if err := r.Update(ctx, lease); err != nil {
		return fmt.Errorf("mark activity lease awake: %w", err)
	}
	return nil
}

func activityLeaseKey(agt *agentzv1alpha1.Agent) client.ObjectKey {
	return client.ObjectKey{
		Namespace: agt.Namespace,
		Name:      agt.Name + agentzv1alpha1.AgentActivityLeaseSuffix,
	}
}

const (
	// stuckLimit is how long after its pod starts a container may wait for one
	// of stuckReasons before the wake fails, so a failure the kubelet's next
	// attempt clears is not reported.
	stuckLimit = time.Minute
	// wakeLimit is how long a waking Agent's pod may take to become ready,
	// such as when a volume never mounts.
	wakeLimit = 10 * time.Minute
)

// stuckReasons are container waiting reasons that only end with a change to
// the cluster or the Agent, while the kubelet retries with growing backoff.
var stuckReasons = []string{
	"CrashLoopBackOff",
	"CreateContainerConfigError",
	"ErrImagePull",
	"ImagePullBackOff",
	"InvalidImageName",
}

// wakeProgress reports how far a waking Agent's pods have come as its
// Progressing reason, or ReasonWakeFailed and the cause once a pod cannot
// become ready without help. A cause no node can take the pod for also comes as
// a shortage in the user's terms. A failed wake stays failed while a pod remains,
// because a crash loop keeps leaving its failing state for a moment. Pods on
// their way out are ignored. The Agent's pods start only once its sinjector is
// ready, so a sinjector pod that cannot become ready fails the wake too.
func wakeProgress(pods, sinjectorPods []corev1.Pod, failed bool, now time.Time) (reason, shortage, cause string) {
	for _, pod := range sinjectorPods {
		ready := slices.ContainsFunc(pod.Status.Conditions, func(c corev1.PodCondition) bool {
			return c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue
		})
		if ready || podLeaving(&pod) {
			continue
		}
		if shortage, cause := podFailure(&pod, now); cause != "" {
			return agentzv1alpha1.ReasonWakeFailed, shortage, pod.Name + ": " + cause
		}
	}
	stages := []string{agentzv1alpha1.ReasonScheduling, agentzv1alpha1.ReasonLoading, agentzv1alpha1.ReasonStarting}
	stage := 0
	for _, pod := range pods {
		if podLeaving(&pod) {
			continue
		}
		if failed {
			return agentzv1alpha1.ReasonWakeFailed, "", ""
		}
		if shortage, cause := podFailure(&pod, now); cause != "" {
			return agentzv1alpha1.ReasonWakeFailed, shortage, pod.Name + ": " + cause
		}
		if pod.Spec.NodeName == "" {
			continue
		}
		statuses := pod.Status.ContainerStatuses
		stage = max(stage, 1)
		if len(statuses) == 0 {
			continue
		}
		waiting := slices.ContainsFunc(statuses, func(c corev1.ContainerStatus) bool {
			return c.State.Running == nil
		})
		if !waiting {
			stage = 2
		}
	}
	return stages[stage], "", ""
}

func podLeaving(pod *corev1.Pod) bool {
	return pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed
}

// podFailure is why a pod cannot become ready without help, and for a pod no
// node takes also the shortage in the user's terms.
func podFailure(pod *corev1.Pod, now time.Time) (shortage, cause string) {
	for _, c := range pod.Status.Conditions {
		unschedulable := c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable
		if unschedulable && now.Sub(c.LastTransitionTime.Time) >= resources.UnschedulableLimit {
			requests := resourcehelper.PodRequests(pod, resourcehelper.PodResourcesOptions{})
			return resources.Unschedulable("this agent", pod, requests), "unschedulable: " + c.Message
		}
	}
	if pod.Status.StartTime != nil && now.Sub(pod.Status.StartTime.Time) >= stuckLimit {
		for _, c := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses) {
			waiting := c.State.Waiting
			if waiting != nil && slices.Contains(stuckReasons, waiting.Reason) {
				return "", c.Name + ": " + waiting.Reason + ": " + waiting.Message
			}
		}
	}
	if now.Sub(pod.CreationTimestamp.Time) >= wakeLimit {
		return "", "not ready after " + wakeLimit.String()
	}
	return "", ""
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
