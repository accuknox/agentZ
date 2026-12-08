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
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"text/template"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gwreq"
	"github.com/accuknox/agentz/internal/scope"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	runRequeueInterval = 5 * time.Second
	// openCode can report a brand-new session as effectively idle until the
	// async prompt loop registers itself as busy. Give cold starts time to
	// transition before treating an idle session as a failed run.
	sessionStartupGrace = 30 * time.Second
	// DefaultOrphanRetention retains terminal webhook-triggered runs for seven
	// days before opportunistic pruning deletes them.
	DefaultOrphanRetention = 7 * 24 * time.Hour
)

var errAgentNotReady = errors.New("agent is not ready")

//go:embed prompt.tmpl
var promptTemplateText string

var promptTemplate = template.Must(template.New("workflowrun-prompt").Parse(promptTemplateText))

type promptTemplateData struct {
	AgentName    string
	WorkflowName string
	RunName      string
	InputsJSON   string
	Definition   string
}

// Reconciler reconciles a WorkflowRun object.
type Reconciler struct {
	client.Client
	GatewayClient   *gatewayapi.ClientWithResponses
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
		err = r.finalizeRun(ctx, run)
		if errors.Is(err, errAgentNotReady) {
			return ctrl.Result{RequeueAfter: runRequeueInterval}, nil
		}
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("finalize workflow run: %w", err)
		}
		return ctrl.Result{}, nil
	}

	message := run.Annotations[agentzv1alpha1.WorkflowRunAnnotationTriggerFailure]
	if message != "" && !run.Status.Phase.Terminal() {
		return ctrl.Result{}, r.failRun(ctx, run, agentzv1alpha1.WorkflowRunReasonGatewayError, message)
	}
	if run.Spec.Delivery != nil {
		if run.Status.Phase.Terminal() {
			if err := r.syncTerminalStatus(ctx, run); err != nil {
				return ctrl.Result{}, err
			}
			if run.Status.SessionID != "" {
				idle, err := r.sessionIdle(ctx, run)
				if err != nil {
					return ctrl.Result{}, err
				}
				if !idle {
					return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
				}
			}
		}
		response, deliveryErr := r.GatewayClient.DeliverWorkflowSessionWithResponse(
			ctx, run.Spec.AgentName, run.Spec.WorkflowName, run.Name, gwreq.RequestEditor(r.TokenPath, run.Namespace),
		)
		if deliveryErr == nil {
			switch response.StatusCode() {
			case http.StatusNoContent:
			case http.StatusNotFound, http.StatusForbidden:
				if !run.Status.Phase.Terminal() {
					return ctrl.Result{}, r.failRun(
						ctx, run, agentzv1alpha1.WorkflowRunReasonGatewayError, "Conversation destination is no longer available",
					)
				}
			default:
				deliveryErr = fmt.Errorf("deliver workflow session: %s", response.Status())
			}
		}
		if deliveryErr != nil {
			if message := timedOut(run); message != "" {
				failErr := r.failRun(ctx, run, agentzv1alpha1.WorkflowRunReasonTimedOut, message)
				return ctrl.Result{}, errors.Join(deliveryErr, failErr)
			}
			return ctrl.Result{}, deliveryErr
		}
		// Re-read status after delivery before deciding execution or cleanup.
		if err := r.Get(ctx, req.NamespacedName, run); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
	}

	var workspace agentzv1alpha1.Workspace
	err = r.Get(ctx, client.ObjectKey{Name: run.Namespace}, &workspace)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get workflow Workspace: %w", err)
	}
	if workspace.Spec.Type == agentzv1alpha1.WorkspaceTypeCoding {
		// Admission rejects these resources; never execute them if it was bypassed.
		return ctrl.Result{}, nil
	}

	if !ctrlutil.ContainsFinalizer(run, agentzv1alpha1.WorkflowRunSessionFinalizer) {
		err = r.addFinalizer(ctx, run)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("add workflow run finalizer: %w", err)
		}
		return ctrl.Result{RequeueAfter: time.Millisecond}, nil
	}

	terminal := run.Status.Phase.Terminal()
	if run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseUnknown {
		terminal = run.Status.CompletedAt != nil
	}
	if terminal {
		err = r.syncTerminalStatus(ctx, run)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("sync terminal workflow run status: %w", err)
		}
		err = r.pruneOrphanRuns(ctx, run)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf(
				"prune orphan workflow runs: %w",
				err,
			)
		}
		return ctrl.Result{}, nil
	}
	if run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseUnknown {
		err = r.markPending(ctx, run)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("initialize workflow run status: %w", err)
		}
		return ctrl.Result{RequeueAfter: time.Millisecond}, nil
	}

	if message := timedOut(run); message != "" {
		return ctrl.Result{}, r.failRun(ctx, run, agentzv1alpha1.WorkflowRunReasonTimedOut, message)
	}

	switch run.Status.Phase {
	case agentzv1alpha1.WorkflowRunPhasePending:
		return r.reconcilePending(ctx, run)
	case agentzv1alpha1.WorkflowRunPhaseRunning:
		return r.reconcileRunning(ctx, run)
	default:
		return ctrl.Result{}, nil
	}
}

// timedOut reports why a live run is out of time, or "" while it has time
// left. Execution is timed from the start, so waking the Agent doesn't eat
// into it; until then the run gets the same budget, from creation, to find
// its Agent ready.
func timedOut(run *agentzv1alpha1.WorkflowRun) string {
	if run.Spec.TimeoutSeconds <= 0 || run.Status.Phase.Terminal() {
		return ""
	}
	timeout := time.Duration(run.Spec.TimeoutSeconds) * time.Second
	switch {
	case run.Status.StartedAt != nil && time.Since(run.Status.StartedAt.Time) > timeout:
		return "workflow run timed out"
	case run.Status.StartedAt == nil && time.Since(run.CreationTimestamp.Time) > timeout:
		return "workflow run timed out waiting for its Agent to become ready"
	}
	return ""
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

		err = r.Delete(ctx, current)
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete workflow run %q: %w", current.Name, err)
		}
	}

	return nil
}

func (r *Reconciler) addFinalizer(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	return retry.RetryOnConflict(
		retry.DefaultRetry,
		func() error {
			current := &agentzv1alpha1.WorkflowRun{}
			err := r.Get(ctx, client.ObjectKeyFromObject(run), current)
			if err != nil {
				return err
			}
			if ctrlutil.ContainsFinalizer(current, agentzv1alpha1.WorkflowRunSessionFinalizer) {
				return nil
			}
			ctrlutil.AddFinalizer(current, agentzv1alpha1.WorkflowRunSessionFinalizer)
			return r.Update(ctx, current)
		},
	)
}

func (r *Reconciler) finalizeRun(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	if !ctrlutil.ContainsFinalizer(run, agentzv1alpha1.WorkflowRunSessionFinalizer) {
		return nil
	}
	if run.Status.SessionID != "" {
		agt := &agentzv1alpha1.Agent{}
		err := r.Get(ctx, client.ObjectKey{Namespace: run.Namespace, Name: run.Spec.AgentName}, agt)
		// A deleted Agent took its sessions with it. A sleeping one is woken by
		// the abort below, so its session is still cleaned up.
		if apierrors.IsNotFound(err) {
			return r.removeFinalizer(ctx, run)
		}
		if err != nil {
			return fmt.Errorf("get agent %q: %w", run.Spec.AgentName, err)
		}
		err = r.abortRun(ctx, run)
		if err != nil {
			return err
		}
		// The conversation owns bound execution history; deleting its root removes descendants.
		if run.Spec.Delivery == nil {
			resp, err := r.GatewayClient.SessionDeleteWithResponse(
				ctx,
				run.Spec.AgentName,
				run.Status.SessionID,
				nil,
				gwreq.RequestEditor(r.TokenPath, run.Namespace),
			)
			if err != nil {
				return fmt.Errorf("delete workflow session: %w", err)
			}
			if resp.StatusCode() != http.StatusOK && resp.StatusCode() != http.StatusNotFound {
				return fmt.Errorf(
					"delete workflow session returned status %d",
					resp.StatusCode(),
				)
			}
		}
	}
	return r.removeFinalizer(ctx, run)
}

func (r *Reconciler) removeFinalizer(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	return retry.RetryOnConflict(
		retry.DefaultRetry,
		func() error {
			current := &agentzv1alpha1.WorkflowRun{}
			err := r.Get(ctx, client.ObjectKeyFromObject(run), current)
			if err != nil {
				if apierrors.IsNotFound(err) {
					return nil
				}
				return err
			}
			if !ctrlutil.ContainsFinalizer(current, agentzv1alpha1.WorkflowRunSessionFinalizer) {
				return nil
			}
			ctrlutil.RemoveFinalizer(current, agentzv1alpha1.WorkflowRunSessionFinalizer)
			err = r.Update(ctx, current)
			if apierrors.IsNotFound(err) || errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		},
	)
}

func (r *Reconciler) reconcilePending(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (ctrl.Result, error) {
	err := r.startRun(ctx, run)
	if err == nil || errors.Is(err, errAgentNotReady) {
		return ctrl.Result{RequeueAfter: runRequeueInterval}, nil
	}

	failErr := r.failRun(
		ctx,
		run,
		agentzv1alpha1.WorkflowRunReasonGatewayError,
		err.Error(),
	)
	if failErr != nil {
		return ctrl.Result{}, fmt.Errorf("mark workflow run failed: %w", failErr)
	}
	return ctrl.Result{}, nil
}

func (r *Reconciler) reconcileRunning(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (ctrl.Result, error) {
	done, err := r.sessionIdle(ctx, run)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("inspect workflow session status: %w", err)
	}
	if !done {
		return ctrl.Result{RequeueAfter: runRequeueInterval}, nil
	}

	message, err := r.sessionTerminalMessage(ctx, run)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("inspect workflow session messages: %w", err)
	}
	failed := message != ""
	if message == "" {
		// on a fresh agent pod, OpenCode may briefly show no terminal message
		// while the first async prompt is still starting up.
		starting := run.Status.StartedAt != nil &&
			time.Since(run.Status.StartedAt.Time) < sessionStartupGrace
		if starting {
			return ctrl.Result{RequeueAfter: runRequeueInterval}, nil
		}
		message = "workflow session completed without terminal status update"
	}

	now := metav1.Now()
	err = r.patchStatus(
		ctx,
		run,
		func(status *agentzv1alpha1.WorkflowRunStatus) {
			if status.Phase.Terminal() || status.CompletedAt != nil {
				return
			}
			status.Phase = agentzv1alpha1.WorkflowRunPhaseUnacked
			reason := agentzv1alpha1.WorkflowRunReasonUnacked
			if failed {
				status.Phase = agentzv1alpha1.WorkflowRunPhaseFailed
				reason = agentzv1alpha1.WorkflowRunReasonFailed
			}
			status.Message = message
			r.setTerminalStatus(
				status,
				run.Generation,
				reason,
				message,
				&now,
			)
		},
	)
	if err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *Reconciler) startRun(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	if r.GatewayClient == nil {
		return fmt.Errorf("gateway client is not configured")
	}

	permission := gatewayapi.OpencodePermissionRuleset{
		{
			Action:     gatewayapi.OpencodePermissionActionDeny,
			Permission: "question",
			Pattern:    "*",
		},
		{
			Action:     gatewayapi.OpencodePermissionActionDeny,
			Permission: "plan_enter",
			Pattern:    "*",
		},
		{
			Action:     gatewayapi.OpencodePermissionActionDeny,
			Permission: "plan_exit",
			Pattern:    "*",
		},
	}

	agt := &agentzv1alpha1.Agent{}
	agtKey := client.ObjectKey{Name: run.Spec.AgentName, Namespace: run.Namespace}
	err := r.Get(ctx, agtKey, agt)
	if err != nil {
		return fmt.Errorf("get agent %q: %w", run.Spec.AgentName, err)
	}
	sandbox := &agentzv1alpha1.Sandbox{}
	ref := agt.Spec.SandboxRef
	sandboxNamespace, err := scope.SelectedNamespace(ctx, r.Client, run.Namespace, scope.Selection{
		Scope: ref.Scope,
		Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
		Name:  ref.Name,
	})
	if err != nil {
		return fmt.Errorf("resolve workflow sandbox: %w", err)
	}
	sandboxKey := client.ObjectKey{
		Name:      ref.Name,
		Namespace: sandboxNamespace,
	}
	err = r.Get(ctx, sandboxKey, sandbox)
	if err != nil {
		return fmt.Errorf(
			"get sandbox %q for agent %q: %w",
			agt.Spec.SandboxRef.Name,
			run.Spec.AgentName,
			err,
		)
	}

	for _, ref := range sandbox.Spec.MCPConnectionRefs {
		for _, tool := range ref.Tools {
			if !tool.RequireConsent {
				continue
			}
			permission = append(
				permission,
				gatewayapi.OpencodePermissionRule{
					Action:     gatewayapi.OpencodePermissionActionAllow,
					Permission: ref.Name + "_" + tool.Name,
					Pattern:    "*",
				},
			)
		}
	}

	prompt, err := buildPromptRequest(run)
	if err != nil {
		return err
	}
	title := "workflowrun/" + run.Namespace + "/" + run.Name
	var metadata *map[string]any
	if evaluation := run.Labels["agentz.accuknox.com/evaluation"]; evaluation != "" {
		metadata = &map[string]any{"agentz.evaluation_id": evaluation}
	}
	var parentID *string
	if run.Spec.Delivery != nil {
		parentID = &run.Spec.Delivery.SessionID
		if metadata == nil {
			metadata = &map[string]any{}
		}
		(*metadata)["agentz.dev/workflow-run"] = run.Name
		(*metadata)["agentz.dev/workflow-uid"] = string(run.UID)
	}
	createResp, err := r.GatewayClient.SessionCreateWithResponse(
		ctx,
		run.Spec.AgentName,
		nil,
		gatewayapi.SessionCreateJSONRequestBody{
			ParentID:   parentID,
			Title:      &title,
			Permission: &permission,
			Metadata:   metadata,
		},
		gwreq.RequestEditor(r.TokenPath, run.Namespace),
	)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	if createResp.JSON200 == nil {
		// Service routing briefly lags a just-woken Agent turning Ready. Only a
		// call that never reached the Agent is retried: once OpenCode has made
		// the session, as before a failure to record it, a retry makes another.
		var failure gatewayapi.Error
		_ = json.Unmarshal(createResp.Body, &failure)
		status := createResp.StatusCode()
		notReady := status == http.StatusConflict && failure.Code == apiutil.AgentNotReadyCode
		unreachable := status == http.StatusBadGateway && failure.Code == apiutil.AgentUnreachableCode
		if notReady || unreachable {
			return errAgentNotReady
		}
		if failure.Message == "" {
			return fmt.Errorf("create session returned status %d", status)
		}
		return fmt.Errorf("create session returned status %d: %s", status, failure.Message)
	}

	sessionID := createResp.JSON200.Id

	// Persist admission before submitting work. Retrying an ambiguous prompt
	// response can repeat live tool effects; recovery inspects this same session.
	now := metav1.Now()
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.WorkflowRun{}
		if err := r.Get(ctx, client.ObjectKeyFromObject(run), current); err != nil {
			return err
		}
		pending := current.DeletionTimestamp.IsZero() &&
			current.Status.Phase == agentzv1alpha1.WorkflowRunPhasePending
		if !pending {
			return errors.New("workflow run is no longer pending")
		}
		patch := client.MergeFromWithOptions(current.DeepCopy(), client.MergeFromWithOptimisticLock{})
		current.Status.Phase = agentzv1alpha1.WorkflowRunPhaseRunning
		current.Status.ObservedGeneration = run.Generation
		current.Status.SessionID = sessionID
		current.Status.StartedAt = &now
		current.Status.Message = ""
		r.setActiveConditions(
			&current.Status,
			run.Generation,
			agentzv1alpha1.WorkflowRunReasonSessionRunning,
			"workflow run is executing",
		)
		if err := r.Status().Patch(ctx, current, patch); err != nil {
			return err
		}
		run.Status = current.Status
		return nil
	})
	if err != nil {
		_, cleanupErr := r.GatewayClient.SessionDeleteWithResponse(
			ctx, run.Spec.AgentName, sessionID, nil,
			gwreq.RequestEditor(r.TokenPath, run.Namespace),
		)
		if cleanupErr != nil {
			slog.WarnContext(ctx, "delete unadmitted workflow session", "sessionID", sessionID, "error", cleanupErr)
		}
		return fmt.Errorf("persist workflow session admission: %w", err)
	}
	promptResp, err := r.GatewayClient.SessionPromptAsyncWithResponse(
		ctx, run.Spec.AgentName, sessionID, nil, prompt,
		gwreq.RequestEditor(r.TokenPath, run.Namespace),
	)
	if err != nil {
		// The request may have reached OpenCode. The running reconciler observes
		// its evidence and timeout; it must not submit a replacement prompt.
		slog.WarnContext(ctx, "workflow prompt admission uncertain", "run", run.Name, "error", err)
		return nil
	}
	if promptResp.StatusCode() != http.StatusNoContent {
		return fmt.Errorf("send workflow prompt returned status %d", promptResp.StatusCode())
	}
	return nil
}

func (r *Reconciler) failRun(ctx context.Context, run *agentzv1alpha1.WorkflowRun, reason, message string) error {
	// Record the failure and cancellation intent together before contacting the
	// agent. An unavailable agent must not hide an expired execution deadline.
	now := metav1.Now()
	err := r.patchStatus(
		ctx,
		run,
		func(status *agentzv1alpha1.WorkflowRunStatus) {
			if status.Phase.Terminal() || status.CompletedAt != nil {
				return
			}
			status.Phase = agentzv1alpha1.WorkflowRunPhaseFailed
			status.Message = message
			r.setTerminalStatus(status, run.Generation, reason, message, &now)
			if status.SessionID != "" {
				status.SetCondition(metav1.Condition{
					Type:               agentzv1alpha1.WorkflowRunConditionSessionAborted,
					Status:             metav1.ConditionFalse,
					ObservedGeneration: run.Generation,
					Reason:             reason,
					Message:            "workflow session cancellation is pending",
				})
			}
		},
	)
	if err != nil {
		return err
	}
	return r.syncTerminalStatus(ctx, run)
}

func (r *Reconciler) patchStatus(ctx context.Context, run *agentzv1alpha1.WorkflowRun, mutate func(*agentzv1alpha1.WorkflowRunStatus)) error {
	return retry.RetryOnConflict(
		retry.DefaultRetry,
		func() error {
			current := &agentzv1alpha1.WorkflowRun{}
			err := r.Get(ctx, client.ObjectKeyFromObject(run), current)
			if err != nil {
				return err
			}
			patch := client.MergeFromWithOptions(current.DeepCopy(), client.MergeFromWithOptimisticLock{})
			mutate(&current.Status)
			if err := r.Status().Patch(ctx, current, patch); err != nil {
				return err
			}
			run.Status = current.Status
			return nil
		},
	)
}

func (r *Reconciler) syncTerminalStatus(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	err := r.patchStatus(
		ctx,
		run,
		func(status *agentzv1alpha1.WorkflowRunStatus) {
			reason := agentzv1alpha1.WorkflowRunReasonSucceeded
			switch status.Phase {
			case agentzv1alpha1.WorkflowRunPhaseFailed:
				reason = agentzv1alpha1.WorkflowRunReasonFailed
				ready := apimeta.FindStatusCondition(
					status.Conditions,
					agentzv1alpha1.WorkflowRunConditionReady,
				)
				if ready != nil && ready.Status == metav1.ConditionTrue {
					reason = ready.Reason
				}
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
			r.setTerminalStatus(status, run.Generation, reason, status.Message, completedAt)
		},
	)
	if err != nil {
		return err
	}
	abortPending := apimeta.IsStatusConditionFalse(
		run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionSessionAborted,
	)
	if !abortPending {
		return nil
	}

	err = r.abortRun(ctx, run)
	cond := metav1.Condition{
		Type:               agentzv1alpha1.WorkflowRunConditionSessionAborted,
		Status:             metav1.ConditionTrue,
		ObservedGeneration: run.Generation,
		Reason:             agentzv1alpha1.WorkflowRunConditionSessionAborted,
		Message:            "workflow session cancellation is confirmed",
	}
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
	if run.Status.SessionID == "" {
		return nil
	}
	if r.GatewayClient == nil {
		return errors.New("gateway client is not configured")
	}
	resp, err := r.GatewayClient.SessionAbortWithResponse(
		ctx, run.Spec.AgentName, run.Status.SessionID, nil,
		gwreq.RequestEditor(r.TokenPath, run.Namespace),
	)
	if err != nil {
		return fmt.Errorf("abort workflow session: %w", err)
	}
	if resp.JSON409 != nil && resp.JSON409.Code == apiutil.AgentNotReadyCode {
		return errAgentNotReady
	}
	if resp.StatusCode() != http.StatusOK && resp.StatusCode() != http.StatusNotFound {
		return fmt.Errorf("abort workflow session returned status %d", resp.StatusCode())
	}
	if resp.StatusCode() == http.StatusNotFound {
		return nil
	}
	idle, err := r.sessionIdle(ctx, run)
	if err != nil {
		return err
	}
	if !idle {
		return errors.New("workflow session cancellation is still pending")
	}
	return nil
}

func (r *Reconciler) markPending(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	return r.patchStatus(
		ctx,
		run,
		func(status *agentzv1alpha1.WorkflowRunStatus) {
			status.Phase = agentzv1alpha1.WorkflowRunPhasePending
			status.ObservedGeneration = run.Generation
			r.setActiveConditions(
				status,
				run.Generation,
				agentzv1alpha1.WorkflowRunReasonPending,
				"workflow run is pending",
			)
			status.SetCondition(metav1.Condition{
				Type:               agentzv1alpha1.WorkflowRunConditionProgressing,
				Status:             metav1.ConditionTrue,
				Reason:             agentzv1alpha1.WorkflowRunReasonPending,
				Message:            "workflow run is waiting to start",
				ObservedGeneration: run.Generation,
			})
		},
	)
}

func (r *Reconciler) setActiveConditions(status *agentzv1alpha1.WorkflowRunStatus, generation int64, reason string, message string) {
	status.SetCondition(metav1.Condition{
		Type:               agentzv1alpha1.WorkflowRunConditionReady,
		Status:             metav1.ConditionFalse,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: generation,
	})
	status.SetCondition(metav1.Condition{
		Type:               agentzv1alpha1.WorkflowRunConditionProgressing,
		Status:             metav1.ConditionTrue,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: generation,
	})
}

func (r *Reconciler) setTerminalStatus(status *agentzv1alpha1.WorkflowRunStatus, generation int64, reason string, message string, completedAt *metav1.Time) {
	status.ObservedGeneration = generation
	if status.CompletedAt == nil {
		status.CompletedAt = completedAt
	}
	for i := range status.Nodes {
		if status.Nodes[i].Phase != agentzv1alpha1.WorkflowRunNodePhaseRunning {
			continue
		}
		status.Nodes[i].Phase = agentzv1alpha1.WorkflowRunNodePhaseUnacked
		status.Nodes[i].CompletedAt = completedAt
	}
	status.SetCondition(metav1.Condition{
		Type:               agentzv1alpha1.WorkflowRunConditionReady,
		Status:             metav1.ConditionTrue,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: generation,
	})
	status.SetCondition(metav1.Condition{
		Type:               agentzv1alpha1.WorkflowRunConditionProgressing,
		Status:             metav1.ConditionFalse,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: generation,
	})
}

func buildPromptRequest(run *agentzv1alpha1.WorkflowRun) (gatewayapi.SessionPromptAsyncJSONRequestBody, error) {
	var body gatewayapi.SessionPromptAsyncJSONRequestBody
	inputs := "null"
	if len(run.Spec.Inputs.Raw) > 0 {
		inputs = string(run.Spec.Inputs.Raw)
	}

	var definition string
	if run.Spec.Definition != nil {
		definition = string(run.Spec.Definition.Raw)
	}
	if run.Spec.Model != nil {
		body.Model = &gatewayapi.OpencodePromptModel{
			ProviderID: run.Spec.Model.ProviderID,
			ModelID:    run.Spec.Model.ModelID,
		}
		if run.Spec.Model.Variant != "" {
			body.Variant = &run.Spec.Model.Variant
		}
	}
	var prompt strings.Builder
	err := promptTemplate.Execute(
		&prompt,
		promptTemplateData{
			AgentName:    run.Spec.AgentName,
			WorkflowName: run.Spec.WorkflowName,
			RunName:      run.Name,
			InputsJSON:   inputs,
			Definition:   definition,
		},
	)
	if err != nil {
		return body, fmt.Errorf("render session prompt: %w", err)
	}

	var part gatewayapi.OpencodePromptPartInput
	err = part.FromOpencodeTextPartInput(gatewayapi.OpencodeTextPartInput{
		Type: gatewayapi.OpencodeTextPartInputTypeText,
		Text: prompt.String(),
	})
	if err != nil {
		return body, fmt.Errorf("encode workflow prompt part: %w", err)
	}
	body.Parts = []gatewayapi.OpencodePromptPartInput{part}
	body.Tools = &map[string]bool{
		"get_workflow":           run.Spec.Definition == nil,
		"question":               false,
		"set_workflowrun_status": true,
	}
	return body, nil
}

func (r *Reconciler) sessionIdle(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (bool, error) {
	if run.Status.SessionID == "" {
		return false, nil
	}
	if r.GatewayClient == nil {
		return false, fmt.Errorf("gateway client is not configured")
	}

	resp, err := r.GatewayClient.SessionStatusWithResponse(
		ctx,
		run.Spec.AgentName,
		nil,
		gwreq.RequestEditor(r.TokenPath, run.Namespace),
	)
	if err != nil {
		return false, fmt.Errorf("get session status: %w", err)
	}
	if resp.JSON200 == nil {
		return false, nil
	}

	status, ok := (*resp.JSON200)[run.Status.SessionID]
	if !ok {
		// openCode omits idle sessions from the status map, so a missing entry
		// means "not busy anymore" rather than "unknown session".
		return true, nil
	}
	kind, err := status.Discriminator()
	return err == nil && kind == "idle", nil
}

func (r *Reconciler) sessionTerminalMessage(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (string, error) {
	if run.Status.SessionID == "" {
		return "", nil
	}
	if r.GatewayClient == nil {
		return "", fmt.Errorf("gateway client is not configured")
	}

	limit := 20
	resp, err := r.GatewayClient.SessionMessagesWithResponse(
		ctx,
		run.Spec.AgentName,
		run.Status.SessionID,
		&gatewayapi.SessionMessagesParams{
			Limit: &limit,
		},
		gwreq.RequestEditor(r.TokenPath, run.Namespace),
	)
	if err != nil {
		return "", fmt.Errorf("list session messages: %w", err)
	}
	if resp.JSON200 == nil {
		return "", nil
	}

	for _, msg := range slices.Backward(*resp.JSON200) {
		role, err := msg.Info.Discriminator()
		if err != nil || role != "assistant" {
			continue
		}
		assistant, err := msg.Info.AsOpencodeAssistantMessage()
		if err != nil {
			continue
		}
		if assistant.Error == nil {
			if assistant.Finish == nil {
				continue
			}
			if *assistant.Finish == "tool-calls" || *assistant.Finish == "stop" {
				return "", nil
			}
		}
		return assistantFailure(assistant), nil
	}
	return "", nil
}

func assistantFailure(assistant gatewayapi.OpencodeAssistantMessage) string {
	if assistant.Error == nil {
		return ""
	}
	value, err := assistant.Error.ValueByDiscriminator()
	if err != nil {
		return "workflow session failed"
	}
	switch failure := value.(type) {
	case gatewayapi.OpencodeProviderAuthError:
		if failure.Data.ProviderID != "" {
			return failure.Data.ProviderID + ": " + failure.Data.Message
		}
		return failure.Data.Message
	case gatewayapi.OpencodeAPIError:
		if failure.Data.StatusCode == nil {
			return failure.Data.Message
		}
		return fmt.Sprintf("%s (status %d)", failure.Data.Message, *failure.Data.StatusCode)
	case gatewayapi.OpencodeUnknownError:
		return failure.Data.Message
	case gatewayapi.OpencodeMessageAbortedError:
		return failure.Data.Message
	case gatewayapi.OpencodeContextOverflowError:
		return failure.Data.Message
	case gatewayapi.OpencodeStructuredOutputError:
		return failure.Data.Message
	case gatewayapi.OpencodeMessageOutputLengthError:
		return "workflow response exceeded the output limit"
	}
	return "workflow session failed"
}
