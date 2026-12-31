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

// Package workflowrun drives WorkflowRuns through their agent sessions and
// step batches.
package workflowrun

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/environment"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gwreq"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/steps"
	"github.com/accuknox/agentz/internal/workflow"
	"github.com/accuknox/agentz/internal/workflow/results"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	runRequeueInterval = 5 * time.Second
	// maxResumes bounds how often an agent that stopped without reporting the
	// run's outcome is asked to continue. It matches the Resumes list's limit.
	maxResumes = 3
	// DefaultOrphanRetention retains terminal webhook-triggered runs for seven
	// days before opportunistic pruning deletes them.
	DefaultOrphanRetention = 7 * 24 * time.Hour
)

var errAgentNotReady = errors.New("agent is not ready")

// Reconciler reconciles a WorkflowRun object.
type Reconciler struct {
	Results      *results.Store
	ReadRevision workflow.ReadRevision
	client.Client
	// APIReader reads step batches and pods past the cache.
	APIReader       client.Reader
	GatewayClient   gatewayapi.ClientWithResponsesInterface
	Agents          agentexec.Local
	Environments    *environment.Environments
	OrphanRetention time.Duration
	TokenPath       string
}

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflowruns,verbs=get;list;watch;update;patch;delete
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflowruns/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflowruns/finalizers,verbs=update

// Reconcile drives one WorkflowRun through session start, timeout, and completion.
func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	run := &agentzv1alpha1.WorkflowRun{}
	err := r.Get(ctx, req.NamespacedName, run)
	if err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !run.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, run)
	}
	message := run.Annotations[agentzv1alpha1.WorkflowRunAnnotationTriggerFailure]
	if message != "" && !run.Status.Phase.Terminal() {
		return ctrl.Result{}, r.failRun(ctx, run, agentzv1alpha1.WorkflowRunReasonGatewayError, message)
	}
	if skipped := skipMessage(run); skipped != "" {
		if !run.Status.Phase.Terminal() {
			return ctrl.Result{}, r.failRun(ctx, run, agentzv1alpha1.WorkflowRunReasonSkipped, skipped)
		}
		err := r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
			ready := apimeta.FindStatusCondition(status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
			if ready != nil && ready.Reason == agentzv1alpha1.WorkflowRunReasonSkipped {
				status.Message = skipped
			}
		})
		if err != nil {
			return ctrl.Result{}, err
		}
	}
	if run.Spec.Delivery != nil && r.Results == nil {
		return r.reconcileDelivery(ctx, run)
	}
	return r.reconcileSpec(ctx, run)
}

// skipMessage explains why a scheduled run never started, including the later
// ticks of its streak.
func skipMessage(run *agentzv1alpha1.WorkflowRun) string {
	skipped := run.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkipped]
	later := run.Annotations[agentzv1alpha1.WorkflowRunAnnotationSkippedLater]
	if skipped != "" && later != "" {
		return skipped + " " + later
	}
	return skipped
}

func (r *Reconciler) reconcileDelete(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (ctrl.Result, error) {
	// Schedule retention and cascading deletion can win the race with terminal reconciliation.
	if run.Status.Phase.Terminal() {
		if err := r.saveResult(ctx, run); err != nil {
			return ctrl.Result{}, err
		}
	}
	// The batch controller cancels every batch of a deleted run. Keep the
	// run until they are cleaned up.
	settled, err := r.batchesSettled(ctx, run)
	if err != nil || !settled {
		return ctrl.Result{RequeueAfter: cleanupPoll}, err
	}
	err = r.finalizeRun(ctx, run)
	if errors.Is(err, errAgentNotReady) {
		return ctrl.Result{RequeueAfter: runRequeueInterval}, nil
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("finalize workflow run: %w", err)
	}
	return ctrl.Result{}, nil
}

func (r *Reconciler) checkWorkerDestination(ctx context.Context, run *agentzv1alpha1.WorkflowRun, ws *agentzv1alpha1.Workspace) error {
	d := run.Spec.Delivery
	var agent agentzv1alpha1.Agent
	key := client.ObjectKey{Namespace: run.Namespace, Name: run.Spec.AgentName}
	if err := r.APIReader.Get(ctx, key, &agent); err != nil {
		if apierrors.IsNotFound(err) {
			return agentexec.ErrConflict
		}
		return err
	}
	stale := d.ActorID == "" || d.WorkspaceUID != string(ws.UID) || d.AgentUID != string(agent.UID) ||
		!agent.DeletionTimestamp.IsZero() || !ws.DeletionTimestamp.IsZero()
	if stale {
		return agentexec.ErrConflict
	}
	closed, _, err := r.Agents.Disposition(ctx, agentexec.Target{
		Namespace:   run.Namespace,
		WorkspaceID: ws.Spec.WorkspaceID,
		Agent:       run.Spec.AgentName,
		AgentUID:    d.AgentUID,
		Session:     d.SessionID,
		Generation:  d.Generation,
	})
	if closed == math.MaxInt64 {
		return agentexec.ErrConflict
	}
	return err
}

func (r *Reconciler) saveResult(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	saved := apimeta.IsStatusConditionTrue(run.Status.Conditions, results.Saved)
	if r.Results == nil || run.Spec.Delivery == nil || saved {
		return nil
	}
	if err := r.Results.Save(ctx, run); err != nil {
		return fmt.Errorf("persist workflow result: %w", err)
	}
	return r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.SetCondition(ctrlutil.Condition(
			run.Generation,
			results.Saved,
			metav1.ConditionTrue,
			results.Saved,
			"Workflow result saved for delivery",
		))
	})
}

func (r *Reconciler) reconcileDelivery(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (ctrl.Result, error) {
	if run.Status.Phase.Terminal() {
		if err := r.syncTerminalStatus(ctx, run); err != nil {
			return ctrl.Result{}, err
		}
		if run.Status.SessionID != "" {
			result, err := r.waitForSession(ctx, run)
			if err != nil || !result.IsZero() {
				return result, err
			}
		}
	}
	response, deliveryErr := r.GatewayClient.DeliverWorkflowSessionWithResponse(
		ctx,
		run.Spec.AgentName,
		run.Spec.WorkflowName,
		run.Name,
		gwreq.RequestEditor(r.TokenPath, run.Namespace),
	)
	if deliveryErr == nil {
		switch response.StatusCode() {
		case http.StatusNoContent:
		case http.StatusNotFound, http.StatusForbidden:
			if !run.Status.Phase.Terminal() {
				return ctrl.Result{}, r.failRun(
					ctx,
					run,
					agentzv1alpha1.WorkflowRunReasonGatewayError,
					"Conversation destination is no longer available",
				)
			}
		default:
			deliveryErr = fmt.Errorf("deliver workflow session: %s", response.Status())
		}
	}
	if deliveryErr != nil {
		message, err := r.timedOut(ctx, run)
		if message != "" {
			err = r.failRun(ctx, run, agentzv1alpha1.WorkflowRunReasonTimedOut, message)
		}
		return ctrl.Result{}, errors.Join(deliveryErr, err)
	}
	// Re-read status after delivery before deciding execution or cleanup.
	if err := r.Get(ctx, client.ObjectKeyFromObject(run), run); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	return r.reconcileSpec(ctx, run)
}

func (r *Reconciler) waitForSession(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (ctrl.Result, error) {
	agent := &agentzv1alpha1.Agent{}
	key := client.ObjectKey{Namespace: run.Namespace, Name: run.Spec.AgentName}
	if err := r.Get(ctx, key, agent); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	// The result goes to a conversation of the Agent, so wake it rather than
	// wait for someone else to.
	ready := apimeta.FindStatusCondition(agent.Status.Conditions, agentzv1alpha1.ConditionTypeReady.String())
	asleep := ready != nil && (ready.Reason == agentzv1alpha1.ReasonAsleep || ready.Reason == agentzv1alpha1.ReasonWaking)
	if asleep {
		err := r.Agents.Wake(ctx, run.Namespace, run.Spec.AgentName, true)
		if err != nil && !errors.Is(err, agentexec.ErrAsleep) {
			return ctrl.Result{}, fmt.Errorf("wake agent: %w", err)
		}
		return ctrl.Result{RequeueAfter: runRequeueInterval}, nil
	}
	settled, err := r.sessionSettled(ctx, run)
	if errors.Is(err, workflow.ErrSessionNotFound) {
		return ctrl.Result{}, nil
	}
	if err != nil {
		return ctrl.Result{}, err
	}
	if !settled {
		return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
	}
	return ctrl.Result{}, nil
}

func (r *Reconciler) reconcileSpec(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (ctrl.Result, error) {
	var workspace agentzv1alpha1.Workspace
	err := r.Get(ctx, client.ObjectKey{Name: run.Namespace}, &workspace)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get workflow Workspace: %w", err)
	}
	if r.Results != nil && run.Spec.Delivery != nil && !run.Status.Phase.Terminal() {
		if err := r.checkWorkerDestination(ctx, run, &workspace); err != nil {
			if errors.Is(err, agentexec.ErrConflict) {
				return ctrl.Result{}, r.failRun(
					ctx, run, agentzv1alpha1.WorkflowRunReasonGatewayError,
					"Conversation destination is no longer available",
				)
			}
			return ctrl.Result{}, err
		}
	}
	if workspace.Spec.Type == agentzv1alpha1.WorkspaceTypeCoding {
		// Admission rejects these resources. Never execute them if admission was bypassed.
		return ctrl.Result{}, nil
	}

	if !controllerutil.ContainsFinalizer(run, agentzv1alpha1.WorkflowRunSessionFinalizer) {
		err = r.updateFinalizer(ctx, run, true)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("add workflow run finalizer: %w", err)
		}
		return ctrl.Result{RequeueAfter: time.Millisecond}, nil
	}

	return r.reconcileStatus(ctx, run)
}

func (r *Reconciler) reconcileStatus(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (ctrl.Result, error) {
	if run.Status.Phase.Terminal() {
		err := r.syncTerminalStatus(ctx, run)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("sync terminal workflow run status: %w", err)
		}
		saved := apimeta.IsStatusConditionTrue(run.Status.Conditions, results.Saved)
		if r.Results != nil && run.Spec.Delivery != nil && !saved {
			if run.Status.SessionID != "" {
				result, err := r.waitForSession(ctx, run)
				if err != nil || !result.IsZero() {
					return result, err
				}
			}
			if err := r.saveResult(ctx, run); err != nil {
				return ctrl.Result{}, err
			}
		}
		err = r.pruneOrphanRuns(ctx, run)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("prune orphan workflow runs: %w", err)
		}
		return r.recordTokens(ctx, run)
	}
	if run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseUnknown {
		err := r.markPending(ctx, run)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("initialize workflow run status: %w", err)
		}
		return ctrl.Result{RequeueAfter: time.Millisecond}, nil
	}

	message, err := r.timedOut(ctx, run)
	if err != nil {
		return ctrl.Result{}, err
	}
	if message != "" {
		reason := agentzv1alpha1.WorkflowRunReasonTimedOut
		// A stalled controller can first see a failed session after the
		// deadline. The session's failure is the real cause.
		if failure := r.settledFailure(ctx, run); failure != "" {
			reason, message = agentzv1alpha1.WorkflowRunReasonFailed, failure
		}
		return ctrl.Result{}, r.failRun(ctx, run, reason, message)
	}

	var result ctrl.Result
	switch run.Status.Phase {
	case agentzv1alpha1.WorkflowRunPhasePending:
		// Session and prompt ids make it safe to retry a start that failed
		// transiently. The timeout bounds the retries.
		err = r.startRun(ctx, run)
		if err == nil || errors.Is(err, errAgentNotReady) {
			result.RequeueAfter, err = runRequeueInterval, nil
		}
	case agentzv1alpha1.WorkflowRunPhaseRunning:
		result, err = r.reconcileRunning(ctx, run)
	}
	if !errors.Is(err, reconcile.TerminalError(nil)) {
		return result, err
	}
	return ctrl.Result{}, r.failRun(ctx, run, agentzv1alpha1.WorkflowRunReasonGatewayError, errors.Unwrap(err).Error())
}

// SetupWithManager sets up the controller with the Manager.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&agentzv1alpha1.WorkflowRun{}).
		Named("workflowrun").
		WithOptions(controller.Options{
			MaxConcurrentReconciles: 2,
			ReconciliationTimeout:   time.Minute,
		}).
		Complete(r)
}

func (r *Reconciler) pruneOrphanRuns(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	if r.OrphanRetention <= 0 || run.Spec.ScheduleRef != nil {
		return nil
	}

	cutoff := time.Now().Add(-r.OrphanRetention)
	runList := &agentzv1alpha1.WorkflowRunList{}
	err := r.List(ctx, runList, client.InNamespace(run.Namespace))
	if err != nil {
		return fmt.Errorf("list workflow runs: %w", err)
	}

	for i := range runList.Items {
		current := &runList.Items[i]
		if current.Spec.AgentName != run.Spec.AgentName {
			continue
		}
		if current.Spec.WorkflowName != run.Spec.WorkflowName {
			continue
		}
		if current.Spec.ScheduleRef != nil {
			continue
		}
		if !current.Status.Phase.Terminal() || current.Status.CompletedAt == nil {
			continue
		}
		if !current.Status.CompletedAt.Time.Before(cutoff) {
			continue
		}

		if err := configuration.Delete(ctx, r.Client, current); err != nil {
			return fmt.Errorf("delete workflow run %q: %w", current.Name, err)
		}
	}

	return nil
}

func (r *Reconciler) batchesSettled(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (bool, error) {
	child, err := steps.ForWorkflow(ctx, r.APIReader, run)
	if err != nil {
		return false, err
	}
	batches, err := steps.Batches(ctx, r.APIReader, child)
	if err != nil {
		return false, err
	}
	for i := range batches {
		if !steps.Settled(&batches[i]) {
			return false, nil
		}
	}
	return true, nil
}

func (r *Reconciler) updateFinalizer(ctx context.Context, run *agentzv1alpha1.WorkflowRun, add bool) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.WorkflowRun{}
		if err := r.Get(ctx, client.ObjectKeyFromObject(run), current); err != nil {
			if !add {
				return client.IgnoreNotFound(err)
			}
			return err
		}
		if current.UID != run.UID {
			return errors.New("workflow run was replaced")
		}
		const finalizer = agentzv1alpha1.WorkflowRunSessionFinalizer
		if add {
			if !controllerutil.AddFinalizer(current, finalizer) {
				return nil
			}
			return r.Update(ctx, current)
		}
		unsaved := r.Results != nil && current.Spec.Delivery != nil && current.Status.Phase.Terminal() &&
			!apimeta.IsStatusConditionTrue(current.Status.Conditions, results.Saved)
		if unsaved {
			return errors.New("terminal workflow result has not been persisted")
		}
		if !controllerutil.RemoveFinalizer(current, finalizer) {
			return nil
		}
		return client.IgnoreNotFound(r.Update(ctx, current))
	})
}

func (r *Reconciler) finalizeRun(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	if !controllerutil.ContainsFinalizer(run, agentzv1alpha1.WorkflowRunSessionFinalizer) {
		return nil
	}
	if run.Status.SessionID != "" {
		if err := r.cleanupSession(ctx, run); err != nil {
			return err
		}
	}
	return r.updateFinalizer(ctx, run, false)
}

func (r *Reconciler) cleanupSession(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	agt := &agentzv1alpha1.Agent{}
	err := r.Get(ctx, client.ObjectKey{Namespace: run.Namespace, Name: run.Spec.AgentName}, agt)
	if err != nil {
		return client.IgnoreNotFound(err)
	}
	// Foreground Agent deletion waits for this run. Its session goes away with the Agent.
	if !agt.DeletionTimestamp.IsZero() {
		return nil
	}
	err = r.abortRun(ctx, run)
	if err != nil {
		return err
	}
	// The conversation owns bound execution history. Deleting its root removes the descendants.
	if run.Spec.Delivery != nil {
		return nil
	}
	editor := gwreq.RequestEditor(r.TokenPath, run.Namespace)
	resp, err := r.GatewayClient.SessionRemoveWithResponse(ctx, run.Spec.AgentName, run.Status.SessionID, editor)
	if err != nil {
		return fmt.Errorf("delete workflow session: %w", err)
	}
	if resp.StatusCode() != http.StatusNoContent && resp.StatusCode() != http.StatusNotFound {
		return fmt.Errorf("delete workflow session returned status %d", resp.StatusCode())
	}
	params := &gatewayapi.DeleteAgentEntryParams{Path: runDirectory(run)}
	files, err := r.GatewayClient.DeleteAgentEntryWithResponse(ctx, run.Spec.AgentName, params, editor)
	if err != nil {
		return fmt.Errorf("delete run directory: %w", err)
	}
	if files.StatusCode() != http.StatusNoContent && files.StatusCode() != http.StatusNotFound {
		return fmt.Errorf("delete run directory returned status %d", files.StatusCode())
	}
	return nil
}

func (r *Reconciler) reconcileRunning(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (ctrl.Result, error) {
	// Read the session before the steps, and the steps past the cache, so a
	// batch submitted just before the session settled keeps the run open.
	done, err := r.sessionSettled(ctx, run)
	if errors.Is(err, workflow.ErrSessionNotFound) {
		return ctrl.Result{}, r.failRun(ctx, run, agentzv1alpha1.WorkflowRunReasonFailed, sessionDeleted)
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("inspect workflow session status: %w", err)
	}
	child, err := steps.ForWorkflow(ctx, r.APIReader, run)
	if err != nil {
		return ctrl.Result{}, err
	}
	batches, pods, err := steps.List(ctx, r.APIReader, child)
	if err != nil {
		return ctrl.Result{}, err
	}
	status, err := steps.Status(batches, pods, nil)
	if err != nil {
		return ctrl.Result{}, err
	}
	outstanding, err := r.notify(ctx, run, status.Steps, done)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !done || outstanding {
		return ctrl.Result{RequeueAfter: runRequeueInterval}, nil
	}

	outcome, err := r.sessionOutcome(ctx, run)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("inspect workflow session outcome: %w", err)
	}
	if message := failureMessage(outcome); message != "" {
		return ctrl.Result{}, r.failRun(ctx, run, agentzv1alpha1.WorkflowRunReasonFailed, message)
	}
	return ctrl.Result{RequeueAfter: runRequeueInterval}, r.resume(ctx, run)
}

func (r *Reconciler) failRun(ctx context.Context, run *agentzv1alpha1.WorkflowRun, reason, message string) error {
	// Record the failure and cancellation intent together before contacting the
	// agent. An unavailable agent must not hide an expired execution deadline.
	now := metav1.Now()
	err := r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.Fail(run.Generation, reason, message, now)
	})
	if err != nil {
		return err
	}
	return r.syncTerminalStatus(ctx, run)
}

func (r *Reconciler) patchStatus(ctx context.Context, run *agentzv1alpha1.WorkflowRun, mutate func(*agentzv1alpha1.WorkflowRunStatus)) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.WorkflowRun{}
		err := r.Get(ctx, client.ObjectKeyFromObject(run), current)
		if err != nil {
			return err
		}
		if current.UID != run.UID {
			return errors.New("workflow run was replaced")
		}
		previous := current.DeepCopy()
		mutate(&current.Status)
		if equality.Semantic.DeepEqual(previous.Status, current.Status) {
			run.Status = current.Status
			return nil
		}
		patch := client.MergeFromWithOptions(previous, client.MergeFromWithOptimisticLock{})
		if err := r.Status().Patch(ctx, current, patch); err != nil {
			return err
		}
		run.Status = current.Status
		return nil
	})
}

func (r *Reconciler) syncTerminalStatus(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	err := r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		reason := agentzv1alpha1.WorkflowRunReasonSucceeded
		switch status.Phase {
		case agentzv1alpha1.WorkflowRunPhaseFailed:
			reason = agentzv1alpha1.WorkflowRunReasonFailed
			ready := apimeta.FindStatusCondition(status.Conditions, agentzv1alpha1.WorkflowRunConditionReady)
			if ready != nil && ready.Status == metav1.ConditionTrue {
				reason = ready.Reason
			}
		case agentzv1alpha1.WorkflowRunPhaseCanceled:
			reason = agentzv1alpha1.WorkflowRunReasonCanceled
		case agentzv1alpha1.WorkflowRunPhaseUnacked:
			reason = agentzv1alpha1.WorkflowRunReasonUnacked
		}
		if status.Message == "" {
			status.Message = "workflow run completed"
		}
		completedAt := status.CompletedAt
		if completedAt == nil {
			now := metav1.Now()
			completedAt = &now
		}
		status.Finish(run.Generation, reason, status.Message, completedAt)
	})
	if err != nil {
		return err
	}
	abortPending := apimeta.IsStatusConditionFalse(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionSessionAborted)
	if !abortPending {
		return nil
	}

	err = r.abortRun(ctx, run)
	const aborted = agentzv1alpha1.WorkflowRunConditionSessionAborted
	cond := ctrlutil.Condition(run.Generation, aborted, metav1.ConditionTrue, aborted, "workflow session cancellation is confirmed")
	if err != nil {
		cond.Status = metav1.ConditionFalse
		cond.Reason = agentzv1alpha1.WorkflowRunReasonGatewayError
		cond.Message = err.Error()
	}
	patchErr := r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.SetCondition(cond)
	})
	return errors.Join(err, patchErr)
}

func (r *Reconciler) abortRun(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	editor := gwreq.RequestEditor(r.TokenPath, run.Namespace)
	resp, err := r.GatewayClient.SessionInterruptWithResponse(ctx, run.Spec.AgentName, run.Status.SessionID, nil, editor)
	if err != nil {
		return fmt.Errorf("abort workflow session: %w", err)
	}
	if resp.JSON409 != nil && resp.JSON409.Code == apiutil.AgentNotReadyCode {
		return errAgentNotReady
	}
	switch resp.StatusCode() {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil
	default:
		return fmt.Errorf("abort workflow session returned status %d", resp.StatusCode())
	}
	// Interrupting an idle session leaves the background work it started
	// running. A cancelled job can wake the session again, so retries
	// interrupt until the session settles.
	running := gatewayapi.OpencodeJobStatusRunning
	jobs, err := workflow.SessionJobs(ctx, r.GatewayClient, run.Spec.AgentName, run.Status.SessionID, &running, editor)
	if errors.Is(err, workflow.ErrSessionNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, job := range jobs {
		cancelled, err := r.GatewayClient.ExperimentalJobCancelWithResponse(ctx, run.Spec.AgentName, job.Id, editor)
		if err != nil {
			return fmt.Errorf("cancel background job %s: %w", job.Id, err)
		}
		if cancelled.StatusCode() >= http.StatusBadRequest && cancelled.StatusCode() != http.StatusNotFound {
			return fmt.Errorf("cancel background job %s returned status %d", job.Id, cancelled.StatusCode())
		}
	}
	settled, err := r.sessionSettled(ctx, run)
	if errors.Is(err, workflow.ErrSessionNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !settled {
		return errors.New("workflow session cancellation is still pending")
	}
	return nil
}

// recordTokens records what the run's sessions used once. The agent's final
// turn can end after the run does.
func (r *Reconciler) recordTokens(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (ctrl.Result, error) {
	if !run.Status.OrchestratorTokensPending(time.Now()) {
		return ctrl.Result{}, nil
	}
	settled, err := r.sessionSettled(ctx, run)
	if errors.Is(err, workflow.ErrSessionNotFound) {
		settled, err = true, nil
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("inspect workflow session status: %w", err)
	}
	if !settled {
		return ctrl.Result{RequeueAfter: runRequeueInterval}, nil
	}
	editor := gwreq.RequestEditor(r.TokenPath, run.Namespace)
	execution, err := workflow.ReadExecution(ctx, r.GatewayClient, run.Spec.AgentName, run.Status.SessionID, editor)
	if err != nil && !errors.Is(err, workflow.ErrSessionNotFound) {
		return ctrl.Result{}, fmt.Errorf("read workflow session usage: %w", err)
	}
	tokens := int64(execution.Tokens)
	return ctrl.Result{}, r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		if status.OrchestratorTokens == nil {
			status.OrchestratorTokens = &tokens
		}
	})
}

func (r *Reconciler) markPending(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	return r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		status.Phase = agentzv1alpha1.WorkflowRunPhasePending
		status.ObservedGeneration = run.Generation
		const reason = agentzv1alpha1.WorkflowRunReasonPending
		ready := ctrlutil.Condition(
			run.Generation,
			agentzv1alpha1.WorkflowRunConditionReady,
			metav1.ConditionFalse,
			reason,
			"workflow run is pending",
		)
		progressing := ctrlutil.Condition(
			run.Generation,
			agentzv1alpha1.WorkflowRunConditionProgressing,
			metav1.ConditionTrue,
			reason,
			"workflow run is waiting to start",
		)
		status.SetCondition(ready)
		status.SetCondition(progressing)
	})
}

// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflows,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=agentz.accuknox.com,resources=workflows/finalizers,verbs=update

// WatchRevisions reclaims the worker's immutable history when a workflow is deleted.
func WatchRevisions(mgr ctrl.Manager, objects workflow.Objects) error {
	c := mgr.GetClient()
	controller := ctrl.NewControllerManagedBy(mgr).For(&agentzv1alpha1.Workflow{}).Named("workflow-revisions")
	return controller.Complete(reconcile.Func(func(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
		w := &agentzv1alpha1.Workflow{}
		if err := c.Get(ctx, req.NamespacedName, w); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		if w.DeletionTimestamp.IsZero() || !controllerutil.ContainsFinalizer(w, workflow.RevisionFinalizer) {
			return ctrl.Result{}, nil
		}
		done, err := objects.Delete(ctx, w)
		if err != nil {
			return ctrl.Result{}, err
		}
		if !done {
			return ctrl.Result{RequeueAfter: time.Second}, nil
		}
		patch := client.MergeFromWithOptions(w.DeepCopy(), client.MergeFromWithOptimisticLock{})
		controllerutil.RemoveFinalizer(w, workflow.RevisionFinalizer)
		return ctrl.Result{}, client.IgnoreNotFound(c.Patch(ctx, w, patch))
	}))
}
