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

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/accuknox/agentz/internal/controller/ctrlutil"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gwreq"
	"github.com/accuknox/agentz/internal/mcp"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	"github.com/accuknox/agentz/internal/scope"
	"github.com/accuknox/agentz/internal/tool"
	"github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

//go:embed prompt.tmpl
var promptTemplateText string

var promptTemplate = template.Must(template.New("workflowrun-prompt").Parse(promptTemplateText))

const resumeText = "The workflow run has no final status yet, so your work may have been cut short, " +
	"for example by a restart. Continue where you left off without repeating completed work, " +
	"using get_steps to see the steps you already started. " +
	"Check whether an interrupted action took effect before doing it again. If you cannot tell, fail the run and say what to check. " +
	"End the run with set_workflowrun_status mode \"run\"."

type promptTemplateData struct {
	AgentName    string
	WorkflowName string
	RunName      string
	Directory    string
	InputsJSON   string
	Definition   string
	Scheduled    bool
	Baseline     string
	Continues    string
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
	seed := fmt.Sprintf("%s%d", strings.ReplaceAll(string(run.UID), "-", ""), resumed+1)
	id := workflow.MessageID(time.Now(), seed)
	err = r.patchStatus(ctx, run, func(status *agentzv1alpha1.WorkflowRunStatus) {
		running := status.Phase == agentzv1alpha1.WorkflowRunPhaseRunning
		if running && len(status.Resumes) == resumed {
			status.Resumes = append(status.Resumes, id)
		}
	})
	if err != nil {
		return fmt.Errorf("claim workflow session resume: %w", err)
	}
	claimed := run.Status.Phase == agentzv1alpha1.WorkflowRunPhaseRunning && len(run.Status.Resumes) == resumed+1
	if !claimed {
		return nil
	}
	return r.sendResume(ctx, run, run.Status.Resumes[resumed])
}

// admitted reports whether the run's session holds the message.
func (r *Reconciler) admitted(ctx context.Context, run *agentzv1alpha1.WorkflowRun, id string) (bool, error) {
	editor := gwreq.RequestEditor(r.TokenPath, run.Namespace)
	resp, err := r.GatewayClient.SessionMessageGetWithResponse(ctx, run.Spec.AgentName, run.Status.SessionID, id, editor)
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
	body := gatewayapi.SessionSyntheticJSONRequestBody{
		Id:          &id,
		Text:        resumeText,
		Description: new("Resuming the workflow run"),
		Delivery:    new(gatewayapi.OpencodeSessionInboxDeliveryQueue),
	}
	editor := gwreq.RequestEditor(r.TokenPath, run.Namespace)
	resp, err := r.GatewayClient.SessionSyntheticWithResponse(ctx, run.Spec.AgentName, run.Status.SessionID, body, editor)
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
	if configuration.Staged(sandbox) {
		return fmt.Errorf("sandbox %q is awaiting activation", ref.Name)
	}
	if run.Status.Environment.Image == "" {
		built, err := r.pinEnvironment(ctx, run, sandbox)
		if err != nil || !built {
			return err
		}
	}

	if err := r.createRunDirectory(ctx, run); err != nil {
		return err
	}
	editor := gwreq.RequestEditor(r.TokenPath, run.Namespace)
	createResp, err := r.GatewayClient.SessionCreateWithResponse(ctx, run.Spec.AgentName, sessionRequest(run, sandbox), editor)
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
		const reason = agentzv1alpha1.WorkflowRunReasonSessionRunning
		const message = "workflow run is executing"
		ready := ctrlutil.Condition(run.Generation, agentzv1alpha1.WorkflowRunConditionReady, metav1.ConditionFalse, reason, message)
		current.Status.SetCondition(ready)
		progressing := ctrlutil.Condition(run.Generation, agentzv1alpha1.WorkflowRunConditionProgressing, metav1.ConditionTrue, reason, message)
		current.Status.SetCondition(progressing)
		if err := r.Status().Patch(ctx, current, patch); err != nil {
			return err
		}
		run.Status = current.Status
		return nil
	})
	if err != nil {
		_, cleanupErr := r.GatewayClient.SessionRemoveWithResponse(ctx, run.Spec.AgentName, sessionID, editor)
		if cleanupErr != nil {
			slog.WarnContext(ctx, "delete unadmitted workflow session", "sessionID", sessionID, "error", cleanupErr)
		}
		return fmt.Errorf("persist workflow session admission: %w", err)
	}
	return r.promptRun(ctx, run)
}

func sessionRequest(run *agentzv1alpha1.WorkflowRun, sandbox *agentzv1alpha1.Sandbox) gatewayapi.SessionCreateJSONRequestBody {
	permission := sessionPermissions(sandbox.Spec.MCPConnectionRefs)

	// OpenCode reports a child session's completion into its parent as a
	// subagent result unless the child is an automation run (ses_aut_ prefix).
	// A conversation receives its bound run's result through AgentZ instead.
	id := "ses_aut_" + strings.ReplaceAll(string(run.UID), "-", "")
	title := "Workflow run " + run.Name
	// The workflow and run names let the session link back to its run.
	metadata := map[string]any{
		"agentz.dev/workflow":   run.Spec.WorkflowName,
		workflow.RunMetadataKey: run.Name,
	}
	if evaluation := run.Labels[agentzv1alpha1.WorkflowRunLabelEvaluation]; evaluation != "" {
		metadata["agentz.evaluation_id"] = evaluation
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
	return gatewayapi.SessionCreateJSONRequestBody{
		Id:          &id,
		ParentID:    parentID,
		Location:    location,
		Title:       &title,
		Model:       model,
		Permissions: &permission,
		Metadata:    &metadata,
	}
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
	editor := gwreq.RequestEditor(r.TokenPath, run.Namespace)
	for _, name := range []string{runsDirectory, runDirectory(run)} {
		body := gatewayapi.CreateAgentDirectoryJSONRequestBody{Path: name}
		resp, err := r.GatewayClient.CreateAgentDirectoryWithResponse(ctx, run.Spec.AgentName, body, editor)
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
	definition, err := r.ReadRevision(ctx, workflow.RunRevision(run))
	if err != nil {
		return fmt.Errorf("load pinned workflow: %w", err)
	}
	prompt, err := buildPromptRequest(run, definition)
	if err != nil {
		return err
	}
	editor := gwreq.RequestEditor(r.TokenPath, run.Namespace)
	resp, err := r.GatewayClient.SessionPromptWithResponse(ctx, run.Spec.AgentName, run.Status.SessionID, prompt, editor)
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
	retryable := status/100 != 4 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests
	if !retryable {
		return reconcile.TerminalError(err)
	}
	return err
}

func buildPromptRequest(run *agentzv1alpha1.WorkflowRun, definition *gatewayapi.Workflow) (gatewayapi.SessionPromptJSONRequestBody, error) {
	raw, err := json.Marshal(definition)
	if err != nil {
		return gatewayapi.SessionPromptJSONRequestBody{}, err
	}
	inputs := "null"
	if len(run.Spec.Inputs.Raw) > 0 {
		inputs = string(run.Spec.Inputs.Raw)
	}

	var prompt strings.Builder
	err = promptTemplate.Execute(&prompt, promptTemplateData{
		AgentName:    run.Spec.AgentName,
		WorkflowName: run.Spec.WorkflowName,
		RunName:      run.Name,
		Directory:    path.Join(agentHome, runDirectory(run)),
		InputsJSON:   inputs,
		Definition:   string(raw),
		Scheduled:    run.Spec.ScheduleRef != nil,
		Baseline:     run.Spec.Baseline,
		Continues:    run.Annotations[agentzv1alpha1.WorkflowRunAnnotationContinues],
	})
	if err != nil {
		return gatewayapi.SessionPromptJSONRequestBody{}, fmt.Errorf("render session prompt: %w", err)
	}
	return gatewayapi.SessionPromptJSONRequestBody{
		Text:     prompt.String(),
		Id:       new(promptID(run)),
		Metadata: &map[string]any{workflow.RunMetadataKey: run.Name},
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
func sessionPermissions(refs []agentzv1alpha1.MCPConnectionRef) gatewayapi.OpencodePermissionRuleset {
	rule := func(action string, effect gatewayapi.OpencodePermissionEffect) gatewayapi.OpencodePermissionRule {
		return gatewayapi.OpencodePermissionRule{Action: action, Resource: "*", Effect: effect}
	}
	consent := append(mcp.ConsentActions(refs), tool.DestructiveActions()...)
	rules := make(gatewayapi.OpencodePermissionRuleset, 0, 5+len(consent))
	rules = append(rules,
		rule("question", gatewayapi.Deny),
		rule("set_workflowrun_status", gatewayapi.Allow),
		// A run ends itself with set_workflowrun_status and never starts runs.
		rule("start_workflow_run", gatewayapi.Deny),
		rule("cancel_workflow_run", gatewayapi.Deny),
		rule("get_workflow", gatewayapi.Deny),
	)
	// Nobody can answer consent prompts during an unattended run.
	for _, action := range consent {
		rules = append(rules, rule(action, gatewayapi.Allow))
	}
	return rules
}

// sessionDeleted explains a run whose session was deleted before it reported
// an outcome.
const sessionDeleted = "The workflow session was deleted before the run finished."

// sessionSettled reports whether the run's session and the background work
// it started have finished. A deleted session returns
// workflow.ErrSessionNotFound.
func (r *Reconciler) sessionSettled(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (bool, error) {
	if run.Status.SessionID == "" {
		return false, nil
	}
	editor := gwreq.RequestEditor(r.TokenPath, run.Namespace)
	return workflow.SessionSettled(ctx, r.GatewayClient, run.Spec.AgentName, run.Status.SessionID, editor)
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
	if outcome == nil || outcome.Outcome == gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded {
		return ""
	}
	failure := outcome.Error
	if failure == nil {
		return "workflow session was interrupted"
	}
	notFound := failure.Status != nil && *failure.Status == http.StatusNotFound
	if notFound && strings.HasPrefix(failure.Type, "provider.") {
		return providerNotFound
	}
	if reason, ok := providerFailures[failure.Type]; ok {
		return reason
	}
	return failure.Message
}

// settledFailure explains a running session that already failed, or returns
// "" when it has not, or cannot be read.
func (r *Reconciler) settledFailure(ctx context.Context, run *agentzv1alpha1.WorkflowRun) string {
	settled, err := r.sessionSettled(ctx, run)
	if errors.Is(err, workflow.ErrSessionNotFound) {
		return sessionDeleted
	}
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
