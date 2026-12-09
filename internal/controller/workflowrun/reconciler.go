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
	"path"
	"strings"
	"text/template"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/accuknox/agentz/internal/environment"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/steps"
	"github.com/accuknox/agentz/internal/gwreq"
	"github.com/accuknox/agentz/internal/scope"
	"github.com/accuknox/agentz/internal/workflow"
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

//go:embed prompt.tmpl
var promptTemplateText string

var promptTemplate = template.Must(template.New("workflowrun-prompt").Parse(promptTemplateText))

const resumeText = "The workflow run has not finished: no final status was reported. " +
	"Your work may have been cut short, for example by a restart. " +
	"Continue from where you left off without repeating completed work. " +
	"get_steps shows the steps you already started. " +
	"Then report the outcome with set_workflowrun_status mode \"run\"."

type promptTemplateData struct {
	AgentName    string
	WorkflowName string
	RunName      string
	Directory    string
	InputsJSON   string
	Definition   string
}

// Runs of one Agent share its home, so each run session works in its own
// directory there.
const (
	agentHome     = "/home/agentz"
	runsDirectory = "runs"
)

// runDirectory is the run's directory relative to the agent home.
func runDirectory(run *agentzv1alpha1.WorkflowRun) string {
	return path.Join(runsDirectory, run.Name)
}

// Reconciler reconciles a WorkflowRun object.
type Reconciler struct {
	client.Client
	// APIReader reads step batches and pods past the cache.
	APIReader       client.Reader
	GatewayClient   gatewayapi.ClientWithResponsesInterface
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
				settled, err := r.sessionSettled(ctx, run)
				if err != nil {
					return ctrl.Result{}, err
				}
				if !settled {
					return ctrl.Result{RequeueAfter: 2 * time.Second}, nil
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
		// Admission rejects these resources. Never execute them if admission was bypassed.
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
			return ctrl.Result{}, fmt.Errorf("prune orphan workflow runs: %w", err)
		}
		return r.recordTokens(ctx, run)
	}
	if run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseUnknown {
		err = r.markPending(ctx, run)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("initialize workflow run status: %w", err)
		}
		return ctrl.Result{RequeueAfter: time.Millisecond}, nil
	}

	if message := timedOut(run); message != "" {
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

		err = r.Delete(ctx, current)
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete workflow run %q: %w", current.Name, err)
		}
	}

	return nil
}

func (r *Reconciler) batchesSettled(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (bool, error) {
	batches := &wfv1.WorkflowList{}
	err := r.List(ctx, batches, steps.OfRun(run)...)
	if err != nil {
		return false, fmt.Errorf("list step batches: %w", err)
	}
	for i := range batches.Items {
		if !steps.Settled(&batches.Items[i]) {
			return false, nil
		}
	}
	return true, nil
}

func (r *Reconciler) addFinalizer(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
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
	})
}

func (r *Reconciler) finalizeRun(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	if !ctrlutil.ContainsFinalizer(run, agentzv1alpha1.WorkflowRunSessionFinalizer) {
		return nil
	}
	if run.Status.SessionID != "" {
		agt := &agentzv1alpha1.Agent{}
		err := r.Get(ctx, client.ObjectKey{Namespace: run.Namespace, Name: run.Spec.AgentName}, agt)
		// A deleted Agent took its sessions with it; a sleeping one is woken by
		// the abort below.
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
		// The conversation owns bound execution history. Deleting its root removes the descendants.
		if run.Spec.Delivery == nil {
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
		}
	}
	return r.removeFinalizer(ctx, run)
}

func (r *Reconciler) removeFinalizer(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.WorkflowRun{}
		err := r.Get(ctx, client.ObjectKeyFromObject(run), current)
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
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
	})
}

func (r *Reconciler) reconcileRunning(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (ctrl.Result, error) {
	// Read the session before the steps, and the steps past the cache, so a
	// batch submitted just before the session settled keeps the run open.
	done, err := r.sessionSettled(ctx, run)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("inspect workflow session status: %w", err)
	}
	batches, pods, err := steps.List(ctx, r.APIReader, run)
	if err != nil {
		return ctrl.Result{}, err
	}
	status, err := steps.Status(batches, pods, nil)
	if err != nil {
		return ctrl.Result{}, err
	}
	if err := r.trackQueue(ctx, run, status.Steps); err != nil {
		return ctrl.Result{}, fmt.Errorf("track queued steps: %w", err)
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

// resume restarts a settled session whose agent stopped without reporting
// the run's outcome. OpenCode resumes a turn a restart cut short itself, but
// not a session that was waiting for background work the restart stopped.
// A message OpenCode has not admitted is resent under its id: the prompt that
// starts the run, or the latest continuation.
func (r *Reconciler) resume(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	resumed := len(run.Status.Resumes)
	last := promptID(run)
	if resumed > 0 {
		last = run.Status.Resumes[resumed-1]
	}
	admitted, err := r.admitted(ctx, run, last)
	switch {
	case err != nil:
		return err
	case !admitted && resumed == 0:
		return r.promptRun(ctx, run)
	case !admitted:
		return r.sendResume(ctx, run, last)
	case resumed >= maxResumes:
		return r.failRun(ctx, run, agentzv1alpha1.WorkflowRunReasonUnacked, "The agent stopped without reporting a result.")
	}
	// The claim only extends what was read, on a run still running, so a
	// stale reconcile or a status reported meanwhile cannot add another.
	id := workflow.MessageID(time.Now(), fmt.Sprintf("%s%d", strings.ReplaceAll(string(run.UID), "-", ""), resumed+1))
	err = r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		if status.Phase == agentzv1alpha1.WorkflowRunPhaseRunning && len(status.Resumes) == resumed {
			status.Resumes = append(status.Resumes, id)
		}
	})
	if err != nil {
		return fmt.Errorf("claim workflow session resume: %w", err)
	}
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning || len(run.Status.Resumes) != resumed+1 {
		return nil
	}
	return r.sendResume(ctx, run, run.Status.Resumes[resumed])
}

// admitted reports whether the run's session holds the message.
func (r *Reconciler) admitted(ctx context.Context, run *agentzv1alpha1.WorkflowRun, id string) (bool, error) {
	resp, err := r.GatewayClient.SessionMessageGetWithResponse(
		ctx, run.Spec.AgentName, run.Status.SessionID, id,
		gwreq.RequestEditor(r.TokenPath, run.Namespace),
	)
	if err != nil {
		return false, fmt.Errorf("get session message: %w", err)
	}
	switch resp.StatusCode() {
	case http.StatusOK:
		return true, nil
	case http.StatusNotFound:
		return false, nil
	}
	return false, fmt.Errorf("get session message returned status %d", resp.StatusCode())
}

// sendResume asks the agent to continue the run. OpenCode keeps the first
// admission of a message id, so a lost response is resent safely.
func (r *Reconciler) sendResume(ctx context.Context, run *agentzv1alpha1.WorkflowRun, id string) error {
	resp, err := r.GatewayClient.SessionSyntheticWithResponse(
		ctx, run.Spec.AgentName, run.Status.SessionID,
		gatewayapi.SessionSyntheticJSONRequestBody{
			Id:          &id,
			Text:        resumeText,
			Description: new("Resuming the workflow run"),
			Delivery:    new(gatewayapi.OpencodeSessionInboxDeliveryQueue),
		},
		gwreq.RequestEditor(r.TokenPath, run.Namespace),
	)
	if err != nil {
		return fmt.Errorf("resume workflow session: %w", err)
	}
	if resp.StatusCode() < 200 || resp.StatusCode() >= 300 {
		return fmt.Errorf("resume workflow session returned status %d", resp.StatusCode())
	}
	return nil
}

func (r *Reconciler) startRun(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	agt := &agentzv1alpha1.Agent{}
	err := r.Get(ctx, client.ObjectKey{Name: run.Spec.AgentName, Namespace: run.Namespace}, agt)
	if err != nil {
		return reconcile.TerminalError(fmt.Errorf("get agent %q: %w", run.Spec.AgentName, err))
	}
	ref := agt.Spec.SandboxRef
	sandboxNamespace, err := scope.SelectedNamespace(ctx, r.Client, run.Namespace, scope.Selection{
		Scope: ref.Scope,
		Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
		Name:  ref.Name,
	})
	if err != nil {
		return reconcile.TerminalError(fmt.Errorf("resolve workflow sandbox: %w", err))
	}
	sandbox := &agentzv1alpha1.Sandbox{}
	err = r.Get(ctx, client.ObjectKey{Name: ref.Name, Namespace: sandboxNamespace}, sandbox)
	if err != nil {
		return reconcile.TerminalError(fmt.Errorf("get sandbox %q for agent %q: %w", ref.Name, run.Spec.AgentName, err))
	}
	if run.Status.Environment.Image == "" {
		built, err := r.pinEnvironment(ctx, run, sandbox)
		if err != nil || !built {
			return err
		}
	}

	permission := sessionPermissions(run, sandbox.Spec.MCPConnectionRefs)

	// OpenCode reports a child session's completion into its parent as a
	// subagent result unless the child is an automation run (ses_aut_ prefix).
	// A conversation receives its bound run's result through AgentZ instead.
	id := "ses_aut_" + strings.ReplaceAll(string(run.UID), "-", "")
	title := "workflowrun/" + run.Namespace + "/" + run.Name
	// The workflow and run names let the session link back to its run.
	metadata := map[string]any{
		"agentz.dev/workflow":     run.Spec.WorkflowName,
		"agentz.dev/workflow-run": run.Name,
	}
	if evaluation := run.Labels[agentzv1alpha1.WorkflowRunLabelEvaluation]; evaluation != "" {
		metadata["agentz.evaluation_id"] = evaluation
	}
	if err := r.createRunDirectory(ctx, run); err != nil {
		return err
	}
	var parentID *string
	location := &gatewayapi.OpencodeLocationPublicRef{
		Directory: path.Join(agentHome, runDirectory(run)),
	}
	if run.Spec.Delivery != nil {
		parentID = &run.Spec.Delivery.SessionID
		// OpenCode places a child session at its parent's location.
		location = nil
		metadata["agentz.dev/workflow-uid"] = string(run.UID)
	}
	var model *gatewayapi.OpencodeModelRef
	if run.Spec.Model != nil {
		model = &gatewayapi.OpencodeModelRef{
			Id:         run.Spec.Model.ModelID,
			ProviderID: run.Spec.Model.ProviderID,
		}
		if run.Spec.Model.Variant != "" {
			model.Variant = &run.Spec.Model.Variant
		}
	}
	createResp, err := r.GatewayClient.SessionCreateWithResponse(
		ctx,
		run.Spec.AgentName,
		gatewayapi.SessionCreateJSONRequestBody{
			Id:          &id,
			ParentID:    parentID,
			Location:    location,
			Title:       &title,
			Model:       model,
			Permissions: &permission,
			Metadata:    &metadata,
		},
		gwreq.RequestEditor(r.TokenPath, run.Namespace),
	)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	if createResp.JSON200 == nil {
		return rejection("create session", createResp.StatusCode(), createResp.Body)
	}

	sessionID := createResp.JSON200.Data.Id

	// Persist admission before submitting work. Retrying an ambiguous prompt
	// response can repeat live tool effects. Recovery inspects this same session.
	now := metav1.Now()
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.WorkflowRun{}
		if err := r.Get(ctx, client.ObjectKeyFromObject(run), current); err != nil {
			return err
		}
		pending := current.DeletionTimestamp.IsZero() && current.Status.Phase == agentzv1alpha1.WorkflowRunPhasePending
		if !pending {
			return errors.New("workflow run is no longer pending")
		}
		patch := client.MergeFromWithOptions(current.DeepCopy(), client.MergeFromWithOptimisticLock{})
		current.Status.Phase = agentzv1alpha1.WorkflowRunPhaseRunning
		current.Status.ObservedGeneration = run.Generation
		current.Status.SessionID = sessionID
		current.Status.StartedAt = &now
		current.Status.Message = ""
		setActiveConditions(&current.Status, run.Generation, agentzv1alpha1.WorkflowRunReasonSessionRunning, "workflow run is executing")
		if err := r.Status().Patch(ctx, current, patch); err != nil {
			return err
		}
		run.Status = current.Status
		return nil
	})
	if err != nil {
		_, cleanupErr := r.GatewayClient.SessionRemoveWithResponse(
			ctx, run.Spec.AgentName, sessionID,
			gwreq.RequestEditor(r.TokenPath, run.Namespace),
		)
		if cleanupErr != nil {
			slog.WarnContext(ctx, "delete unadmitted workflow session", "sessionID", sessionID, "error", cleanupErr)
		}
		return fmt.Errorf("persist workflow session admission: %w", err)
	}
	return r.promptRun(ctx, run)
}

// pinEnvironment records the environment that every step of the run uses. It
// is the one its Sandbox wants when the run is first seen. pinEnvironment
// reports whether that environment is built. A failed build fails the run.
func (r *Reconciler) pinEnvironment(ctx context.Context, run *agentzv1alpha1.WorkflowRun, sandbox *agentzv1alpha1.Sandbox) (bool, error) {
	pin := run.Status.Environment
	ready := apimeta.FindStatusCondition(sandbox.Status.Conditions, agentzv1alpha1.SandboxConditionEnvironmentReady)
	if pin.Hash == "" {
		// Until the Sandbox reports on its current spec, its environment may
		// be the one from before a package edit.
		if ready == nil || ready.ObservedGeneration != sandbox.Generation {
			return false, nil
		}
		pin.Hash = sandbox.Status.Environment.Hash
	}
	var failure string
	switch {
	case pin.Hash != sandbox.Status.Environment.Hash:
		// The Sandbox moved on to other packages, so it no longer follows
		// this environment's build.
		env, err := r.Environments.Resolve(ctx, pin.Hash)
		if err != nil {
			return false, fmt.Errorf("resolve environment %s: %w", pin.Hash, err)
		}
		pin.Image, failure = env.Image, env.Failure
	case ready.Reason == agentzv1alpha1.SandboxReasonEnvironmentBuildFailed:
		failure = ready.Message
	default:
		pin.Image = sandbox.Status.Environment.Image
	}
	if pin != run.Status.Environment {
		err := r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
			if status.Environment.Hash == "" || status.Environment.Hash == pin.Hash {
				status.Environment = pin
			}
		})
		if err != nil || run.Status.Environment != pin {
			return false, err
		}
	}
	if failure != "" {
		return false, r.failRun(ctx, run, agentzv1alpha1.WorkflowRunReasonFailed, "The environment failed to build: "+failure)
	}
	return pin.Image != "", nil
}

// createRunDirectory makes the run's directory, keeping one an earlier
// attempt made.
func (r *Reconciler) createRunDirectory(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	for _, name := range []string{runsDirectory, runDirectory(run)} {
		resp, err := r.GatewayClient.CreateAgentDirectoryWithResponse(
			ctx, run.Spec.AgentName, gatewayapi.CreateAgentDirectoryJSONRequestBody{Path: name},
			gwreq.RequestEditor(r.TokenPath, run.Namespace),
		)
		if err != nil {
			return fmt.Errorf("create run directory: %w", err)
		}
		if resp.StatusCode() != http.StatusCreated && resp.StatusCode() != http.StatusConflict {
			return rejection("create run directory", resp.StatusCode(), resp.Body)
		}
	}
	return nil
}

// promptRun sends the run instructions. OpenCode keeps the first admission of
// a message id, so a prompt whose response was lost can be sent again.
func (r *Reconciler) promptRun(ctx context.Context, run *agentzv1alpha1.WorkflowRun) error {
	prompt, err := buildPromptRequest(run)
	if err != nil {
		return err
	}
	resp, err := r.GatewayClient.SessionPromptWithResponse(
		ctx, run.Spec.AgentName, run.Status.SessionID, prompt,
		gwreq.RequestEditor(r.TokenPath, run.Namespace),
	)
	if err != nil {
		// The running reconciler sends it again while the session has not run.
		slog.WarnContext(ctx, "workflow prompt admission uncertain", "run", run.Name, "error", err)
		return nil
	}
	if resp.JSON200 == nil {
		return rejection("send workflow prompt", resp.StatusCode(), resp.Body)
	}
	return nil
}

// rejection is terminal unless the gateway or agent may accept a retry. A
// sleeping Agent, or one whose routing lags its wake, never received the call,
// so it is retried until the run's timeout.
func rejection(request string, status int, body []byte) error {
	var failure gatewayapi.Error
	_ = json.Unmarshal(body, &failure)
	notReady := status == http.StatusConflict && failure.Code == apiutil.AgentNotReadyCode
	unreachable := status == http.StatusBadGateway && failure.Code == apiutil.AgentUnreachableCode
	if notReady || unreachable {
		return errAgentNotReady
	}
	err := fmt.Errorf("%s returned status %d", request, status)
	if failure.Message != "" {
		err = fmt.Errorf("%s returned status %d: %s", request, status, failure.Message)
	}
	if status/100 == 4 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests {
		return reconcile.TerminalError(err)
	}
	return err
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
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("inspect workflow session status: %w", err)
	}
	if !settled {
		return ctrl.Result{RequeueAfter: runRequeueInterval}, nil
	}
	execution, err := workflow.ReadExecution(
		ctx, r.GatewayClient, run.Spec.AgentName, run.Status.SessionID,
		gwreq.RequestEditor(r.TokenPath, run.Namespace),
	)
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
		setActiveConditions(status, run.Generation, agentzv1alpha1.WorkflowRunReasonPending, "workflow run is pending")
		status.SetCondition(metav1.Condition{
			Type:               agentzv1alpha1.WorkflowRunConditionProgressing,
			Status:             metav1.ConditionTrue,
			Reason:             agentzv1alpha1.WorkflowRunReasonPending,
			Message:            "workflow run is waiting to start",
			ObservedGeneration: run.Generation,
		})
	})
}

func setActiveConditions(status *agentzv1alpha1.WorkflowRunStatus, generation int64, reason, message string) {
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

func buildPromptRequest(run *agentzv1alpha1.WorkflowRun) (gatewayapi.SessionPromptJSONRequestBody, error) {
	inputs := "null"
	if len(run.Spec.Inputs.Raw) > 0 {
		inputs = string(run.Spec.Inputs.Raw)
	}

	var definition string
	if run.Spec.Definition != nil {
		definition = string(run.Spec.Definition.Raw)
	}
	var prompt strings.Builder
	err := promptTemplate.Execute(&prompt, promptTemplateData{
		AgentName:    run.Spec.AgentName,
		WorkflowName: run.Spec.WorkflowName,
		RunName:      run.Name,
		Directory:    path.Join(agentHome, runDirectory(run)),
		InputsJSON:   inputs,
		Definition:   definition,
	})
	if err != nil {
		return gatewayapi.SessionPromptJSONRequestBody{}, fmt.Errorf("render session prompt: %w", err)
	}
	return gatewayapi.SessionPromptJSONRequestBody{
		Text: prompt.String(),
		Id:   new(promptID(run)),
	}, nil
}

// promptID names the run's prompt. OpenCode orders messages by id, and the
// run's creation precedes its execution.
func promptID(run *agentzv1alpha1.WorkflowRun) string {
	return workflow.MessageID(run.CreationTimestamp.Time, strings.ReplaceAll(string(run.UID), "-", ""))
}

// sessionPermissions is the OpenCode v2 ruleset a workflow run session applies
// on top of its Agent's rules. Each rule names a v2 tool (the rule's
// Permission), a resource pattern and an effect. The last matching rule wins.
func sessionPermissions(run *agentzv1alpha1.WorkflowRun, refs []agentzv1alpha1.MCPConnectionRef) gatewayapi.OpencodePermissionRuleset {
	rule := func(tool string, effect gatewayapi.OpencodePermissionEffect) gatewayapi.OpencodePermissionRule {
		return gatewayapi.OpencodePermissionRule{Action: tool, Resource: "*", Effect: effect}
	}
	rules := gatewayapi.OpencodePermissionRuleset{
		rule("question", gatewayapi.Deny),
		rule("set_workflowrun_status", gatewayapi.Allow),
		rule("run_steps", gatewayapi.Allow),
		rule("get_steps", gatewayapi.Allow),
		rule("wait_steps", gatewayapi.Allow),
		rule("artifact_get", gatewayapi.Allow),
		rule("artifact_put", gatewayapi.Allow),
		rule("cancel_steps", gatewayapi.Allow),
	}
	if run.Spec.Definition != nil {
		rules = append(rules, rule("get_workflow", gatewayapi.Deny))
	}
	// Nobody can answer consent prompts during an unattended run.
	for _, ref := range refs {
		for _, tool := range ref.Tools {
			if tool.RequireConsent {
				rules = append(rules, rule(ref.Name+"_"+tool.Name, gatewayapi.Allow))
			}
		}
	}
	return rules
}

// sessionSettled reports whether the run's session and the background work
// it started have finished.
func (r *Reconciler) sessionSettled(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (bool, error) {
	if run.Status.SessionID == "" {
		return false, nil
	}
	return workflow.SessionSettled(
		ctx, r.GatewayClient, run.Spec.AgentName, run.Status.SessionID,
		gwreq.RequestEditor(r.TokenPath, run.Namespace),
	)
}

// providerFailures say what a person can do about a provider error. The
// provider's own message addresses whoever wrote the request. The run's
// session keeps it. Keep in sync with web/lib/opencode/errors.ts.
var providerFailures = map[string]string{
	"provider.auth":            "The model provider refused access. Check the provider's credentials in Inference providers and that the Agent's sandbox allows this model.",
	"provider.invalid-request": "The model provider rejected the request. The model may not support it, or the provider's settings in Inference providers may be wrong.",
	"provider.rate-limit":      "The model provider is limiting requests. Wait a moment, then try again.",
	"provider.quota":           "The model provider account is out of quota or credit. Check its plan or billing with the provider.",
	"provider.transport":       "Couldn't reach the model provider. Check its base URL in Inference providers and that the endpoint is up.",
	"provider.timeout":         "The model provider took too long to respond. Try again.",
	"provider.internal":        "The model provider failed while handling the request. Try again shortly.",
	"provider.invalid-output":  "The model provider sent a response that couldn't be read. Try again or choose another model.",
	"provider.unknown":         "The model provider failed unexpectedly. Try again, or check the provider in Inference providers.",
}

const providerNotFound = "The model provider has no endpoint or model at its configured address. Check the provider's base URL and model ID in Inference providers."

// failureMessage explains why a session execution did not succeed, or
// returns "" when it succeeded or has not run.
func failureMessage(outcome *gatewayapi.OpencodeSessionMessageIdle) string {
	switch {
	case outcome == nil || outcome.Outcome == gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded:
		return ""
	case outcome.Error == nil:
		return "workflow session was interrupted"
	case strings.HasPrefix(outcome.Error.Type, "provider.") &&
		outcome.Error.Status != nil &&
		*outcome.Error.Status == http.StatusNotFound:
		return providerNotFound
	}
	if reason, ok := providerFailures[outcome.Error.Type]; ok {
		return reason
	}
	return outcome.Error.Message
}

// settledFailure explains a running session that already failed, or returns
// "" when it has not, or cannot be read.
func (r *Reconciler) settledFailure(ctx context.Context, run *agentzv1alpha1.WorkflowRun) string {
	settled, err := r.sessionSettled(ctx, run)
	if err != nil || !settled {
		return ""
	}
	outcome, err := r.sessionOutcome(ctx, run)
	if err != nil {
		return ""
	}
	return failureMessage(outcome)
}

// sessionOutcome returns how the session's latest execution ended, or nil
// before it has run.
func (r *Reconciler) sessionOutcome(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (*gatewayapi.OpencodeSessionMessageIdle, error) {
	params := &gatewayapi.SessionMessageListParams{
		Limit: new("1"),
		Order: new("desc"),
		Type:  new("idle"),
	}
	editor := gwreq.RequestEditor(r.TokenPath, run.Namespace)
	resp, err := r.GatewayClient.SessionMessageListWithResponse(ctx, run.Spec.AgentName, run.Status.SessionID, params, editor)
	if err != nil {
		return nil, fmt.Errorf("list session messages: %w", err)
	}
	if resp.JSON200 == nil {
		return nil, fmt.Errorf("list session messages returned status %d", resp.StatusCode())
	}
	if len(resp.JSON200.Data) == 0 {
		return nil, nil
	}
	idle, err := resp.JSON200.Data[0].AsOpencodeSessionMessageIdle()
	if err != nil {
		return nil, fmt.Errorf("decode idle message: %w", err)
	}
	return &idle, nil
}
