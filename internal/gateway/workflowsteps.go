package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"
	kueue "sigs.k8s.io/kueue/apis/kueue/v1beta2"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// SubmitSteps handles POST /api/workflow/{agentName}/{workflowName}/run/{runName}/batches.
func (s *Service) SubmitSteps(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName, params gatewayapi.SubmitStepsParams) {
	ctx := r.Context()
	run, apiErr := s.orchestratorRun(ctx, agentName, workflowName, runName, params.XAgentZSessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.SubmitStepsRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	submitted, err := s.resubmitted(ctx, run, req)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("submit steps", err))
		return
	}
	if submitted != nil {
		apiutil.WriteJSON(w, http.StatusOK, steps.Submitted(submitted))
		return
	}
	if run.Status.Phase != agentzv1alpha1.WorkflowRunPhaseRunning {
		reason := fmt.Sprintf("workflow run is %s. Steps can only be submitted while it is Running", run.Status.Phase)
		apiutil.WriteError(w, r, apiutil.Conflict(reason, nil))
		return
	}
	definition, err := workflow.RunDefinition(ctx, s.db.pool, run)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow definition", err))
		return
	}
	nodes := make([]string, len(definition.Nodes))
	for i, node := range definition.Nodes {
		nodes[i] = node.Name
	}
	var earlier wfv1.WorkflowList
	if err := s.kube.cache.List(ctx, &earlier, steps.OfRun(run)...); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	stepTemplates := &wfv1.WorkflowTemplate{}
	templatesKey := ctrlclient.ObjectKey{
		Namespace: run.Namespace,
		Name:      agentName + agentzv1alpha1.StepTemplateSuffix,
	}
	err = s.kube.client.Get(ctx, templatesKey, stepTemplates)
	if apierrors.IsNotFound(err) {
		apiutil.WriteError(w, r, apiutil.Conflict("the Agent is not ready to run steps yet. Retry shortly", err))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	batch, fields, err := steps.Resolve(run, req, nodes, earlier.Items, stepTemplates)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.BadRequest("steps are invalid. Correct the listed fields and retry", errBadRequest, fields...))
		return
	}
	// Without the Agent's LocalQueue and the Organisation's ClusterQueue no
	// step pod could ever be admitted.
	local := &kueue.LocalQueue{}
	err = s.kube.client.Get(ctx, ctrlclient.ObjectKey{Namespace: run.Namespace, Name: agentName}, local)
	queue := &kueue.ClusterQueue{}
	if err == nil {
		err = s.kube.client.Get(ctx, ctrlclient.ObjectKey{Name: string(local.Spec.ClusterQueue)}, queue)
	}
	if apierrors.IsNotFound(err) {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "no_quota", "no quota configured for this Organisation", err))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if reason := steps.OverQuota(batch, stepTemplates, queue); reason != "" {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "exceeds_quota", reason, nil))
		return
	}

	tenant, err := s.runTenant(ctx, run)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("workflow run", err))
		return
	}
	wf := steps.Compile(run, tenant, batch, stepTemplates, s.cfg.InternalK8sTokenAudience)
	if err := s.stageSkills(ctx, steps.RunPrefix(tenant, run.Namespace, run.UID), wf); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	err = s.kube.client.Create(ctx, wf)
	if apierrors.IsAlreadyExists(err) {
		wf, err = s.resubmitted(ctx, run, req)
		if err == nil && wf == nil {
			reason := fmt.Sprintf("batch_key %q was already submitted with different steps. Choose a new batch_key", req.BatchKey)
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "batch_key_conflict", reason, nil))
			return
		}
	}
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("submit steps", err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, steps.Submitted(wf))
}

// resubmitted returns the batch of run that req already submitted, if any.
// A retry whose response was lost gets that batch back even after the run,
// its Agent or its quota changed.
func (s *Service) resubmitted(ctx context.Context, run *agentzv1alpha1.WorkflowRun, req gatewayapi.SubmitStepsRequest) (*wfv1.Workflow, error) {
	wf := &wfv1.Workflow{}
	key := ctrlclient.ObjectKey{
		Namespace: run.Namespace,
		Name:      steps.BatchName(run.UID, req.BatchKey),
	}
	err := s.kube.client.Get(ctx, key, wf)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !steps.Resubmits(wf, req) || !metav1.IsControlledBy(wf, run) {
		return nil, nil
	}
	return wf, nil
}

// GetSteps handles GET /api/workflow/{agentName}/{workflowName}/run/{runName}/steps.
func (s *Service) GetSteps(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName, params gatewayapi.GetStepsParams) {
	ctx := r.Context()
	run, apiErr := s.sharedRun(ctx, agentName, workflowName, runName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	status, err := s.stepStatus(ctx, run)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if params.StepId != nil {
		status.Steps = slices.DeleteFunc(status.Steps, func(step gatewayapi.RunStep) bool {
			return !slices.Contains(*params.StepId, step.Id)
		})
	}
	delivered := make(map[string]bool, len(run.Status.Deliveries))
	for _, d := range run.Status.Deliveries {
		delivered[d.Step] = true
	}
	for i := range status.Steps {
		status.Steps[i].Delivered = new(delivered[status.Steps[i].Id])
	}
	apiutil.WriteJSON(w, http.StatusOK, status)
}

// stepRefresh paces re-reading a live run's steps from the gateway's cache
// of step batches and pods, and from Kueue's queue positions.
const stepRefresh = 2 * time.Second

// WatchWorkflowRun handles GET /api/workflow/{agentName}/{workflowName}/run/{runName}/watch.
// It sends the run with every batch and step, then whatever changes, while
// the run, its orchestrator tokens, or any of its steps can still change.
func (s *Service) WatchWorkflowRun(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName) {
	s.serveStream(w, r, func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError) {
		run, apiErr := s.sharedRun(r.Context(), agentName, workflowName, runName)
		if apiErr != nil {
			return nil, apiErr
		}
		stages, err := workflow.RunStages(r.Context(), s.db.pool, run)
		if err != nil {
			return nil, apiutil.RequestFailed(err)
		}
		s.kube.resolver.runs.notify(r.Context(), run.Namespace, func(changed *agentzv1alpha1.WorkflowRun) bool {
			return changed.Name == runName
		}, wake)
		sent := map[string]string{}
		changed := func(key string, item any) bool {
			raw, _ := json.Marshal(item)
			if sent[key] == string(raw) {
				return false
			}
			sent[key] = string(raw)
			return true
		}
		return &stream{update: func(ctx context.Context, out sseWriter) (time.Duration, error) {
			current, err := s.getWorkflowRun(ctx, run.Namespace, agentName, workflowName, runName)
			// A deleted run ends the stream. Reconnecting then reads 404.
			if apierrors.IsNotFound(err) {
				return 0, io.EOF
			}
			if err != nil {
				return 0, err
			}
			status, err := s.stepStatus(ctx, current)
			if err != nil {
				return 0, err
			}
			var refresh time.Duration
			live := !current.Status.Phase.Terminal() || current.Status.OrchestratorTokensPending(time.Now()) ||
				slices.ContainsFunc(status.Steps, func(step gatewayapi.RunStep) bool { return !steps.Finished(step.Status) })
			if live {
				refresh = stepRefresh
			}
			event := gatewayapi.WatchWorkflowRunEvent{
				Batches: []gatewayapi.RunBatch{},
				Steps:   []gatewayapi.RunStep{},
			}
			details := []gatewayapi.WorkflowRunDetail{workflow.RunDetail(current, stages)}
			if err := s.resolveCanceledBy(ctx, details); err != nil {
				return 0, err
			}
			if changed("run", details[0]) {
				event.Run = &details[0]
			}
			for _, batch := range status.Batches {
				if changed(batch.Id, batch) {
					event.Batches = append(event.Batches, batch)
				}
			}
			for _, step := range status.Steps {
				if changed(step.Id, step) {
					event.Steps = append(event.Steps, step)
				}
			}
			if event.Run == nil && len(event.Batches) == 0 && len(event.Steps) == 0 {
				return refresh, nil
			}
			return refresh, out.send("", event)
		}}, nil
	})
}

// ReceiveSteps handles POST /api/workflow/{agentName}/{workflowName}/run/{runName}/steps/receive.
func (s *Service) ReceiveSteps(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName, params gatewayapi.ReceiveStepsParams) {
	ctx := r.Context()
	run, apiErr := s.orchestratorRun(ctx, agentName, workflowName, runName, params.XAgentZSessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.ReceiveStepsRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	status, err := s.stepStatus(ctx, run)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	received := gatewayapi.ReceiveStepsResponse{
		Steps:    []gatewayapi.RunStep{},
		Notified: []gatewayapi.StepID{},
	}
	for _, step := range status.Steps {
		if slices.Contains(req.StepIds, step.Id) {
			received.Steps = append(received.Steps, step)
		}
	}
	// A step finished in this read stays finished. Claiming it is a
	// compare-and-swap on the run's ledger, which the reconciler's
	// notification claim races against.
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.WorkflowRun{}
		if err := s.kube.client.Get(ctx, ctrlclient.ObjectKeyFromObject(run), current); err != nil {
			return err
		}
		patch := ctrlclient.MergeFromWithOptions(current.DeepCopy(), ctrlclient.MergeFromWithOptimisticLock{})
		claimed := len(current.Status.Deliveries)
		received.Notified = received.Notified[:0]
		for _, step := range received.Steps {
			if !steps.Finished(step.Status) {
				continue
			}
			i := slices.IndexFunc(current.Status.Deliveries, func(d agentzv1alpha1.StepDelivery) bool {
				return d.Step == step.Id
			})
			switch {
			case i < 0:
				delivery := agentzv1alpha1.StepDelivery{
					Step:  step.Id,
					State: agentzv1alpha1.StepDeliveryInline,
				}
				current.Status.Deliveries = append(current.Status.Deliveries, delivery)
			case current.Status.Deliveries[i].State != agentzv1alpha1.StepDeliveryInline:
				received.Notified = append(received.Notified, step.Id)
			}
		}
		if len(current.Status.Deliveries) == claimed {
			return nil
		}
		return s.kube.client.Status().Patch(ctx, current, patch)
	})
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("receive steps", err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, received)
}

// stepStatus derives the run's batches and steps from Argo and Kueue.
func (s *Service) stepStatus(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (gatewayapi.GetStepsResponse, error) {
	batches, pods, err := steps.List(ctx, s.kube.cache, run)
	if err != nil {
		return gatewayapi.GetStepsResponse{}, err
	}
	gated := slices.ContainsFunc(pods, func(pod corev1.Pod) bool { return len(pod.Spec.SchedulingGates) > 0 })
	if !gated {
		return steps.Status(batches, pods, nil)
	}
	pending, err := s.kube.queues.LocalQueues(run.Namespace).GetPendingWorkloadsSummary(ctx, run.Spec.AgentName, metav1.GetOptions{})
	if err != nil {
		// Positions are advisory. A Kueue outage must not hide step status.
		slog.WarnContext(ctx, "read Kueue queue positions", "namespace", run.Namespace, "queue", run.Spec.AgentName, "error", err)
		return steps.Status(batches, pods, nil)
	}
	return steps.Status(batches, pods, pending.Items)
}

// batchCancelWait bounds how long cancelling a batch waits for its cleanup.
// About ten seconds is usual.
const batchCancelWait = time.Minute

// CancelStepBatch handles POST /api/workflow/{agentName}/{workflowName}/run/{runName}/batches/{batchId}/cancel.
// It persists the cancellation and stops the batch, then waits a while for
// the manager to confirm that nothing of the batch is left.
func (s *Service) CancelStepBatch(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName, batchID gatewayapi.StepBatchID, params gatewayapi.CancelStepBatchParams) {
	ctx := r.Context()
	run, apiErr := s.orchestratorRun(ctx, agentName, workflowName, runName, params.XAgentZSessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	wf := &wfv1.Workflow{}
	err := s.kube.client.Get(ctx, ctrlclient.ObjectKey{Namespace: run.Namespace, Name: batchID}, wf)
	if err == nil && wf.Labels[agentzv1alpha1.WorkflowRunUIDLabel] != string(run.UID) {
		err = apierrors.NewNotFound(wfv1.Resource("workflows"), batchID)
	}
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("step batch", err))
		return
	}
	if !steps.Settled(wf) {
		if err := steps.Cancel(ctx, s.kube.client, wf); err != nil {
			apiutil.WriteError(w, r, mapKubeHTTPError("cancel step batch", err))
			return
		}
	}
	// The cache may still hold the batch from before the cancellation, so
	// wait until it has settled rather than until it stops cancelling.
	confirm, stop := context.WithTimeout(ctx, batchCancelWait)
	defer stop()
	for !steps.Settled(wf) && confirm.Err() == nil {
		select {
		case <-confirm.Done():
		case <-time.After(time.Second):
			if err := s.kube.cache.Get(ctx, ctrlclient.ObjectKeyFromObject(wf), wf); err != nil {
				apiutil.WriteError(w, r, mapKubeHTTPError("step batch", err))
				return
			}
		}
	}
	status, err := steps.Status([]wfv1.Workflow{*wf}, nil, nil)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	// Every step the cancellation stops is Canceled once it is confirmed,
	// and unfinished until then.
	response := gatewayapi.CancelStepBatchResponse{
		BatchId: wf.Name,
		Steps:   []gatewayapi.StepID{},
	}
	for _, step := range status.Steps {
		if step.Status == gatewayapi.StepStatusCanceled || !steps.Finished(step.Status) {
			response.Steps = append(response.Steps, step.Id)
		}
	}
	code := http.StatusOK
	if !steps.Settled(wf) {
		code = http.StatusAccepted
	}
	apiutil.WriteJSON(w, code, response)
}

// agentRun resolves a WorkflowRun for any session of its own Agent. The
// Agent's ServiceAccount token alone reaches these routes.
func (s *Service) agentRun(ctx context.Context, agentName, workflowName, runName string) (*agentzv1alpha1.WorkflowRun, *apiutil.APIError) {
	auth, _ := requestAuthState(ctx)
	if auth.actorType != requestActorSystem || auth.actorName != agentName {
		return nil, apiutil.Forbidden("only the run's Agent can reach its steps", errors.New("caller is not the Agent ServiceAccount"))
	}
	return s.tenantRun(ctx, agentName, workflowName, runName)
}

// orchestratorRun resolves a WorkflowRun for its own session, the only
// caller that orchestrates its steps.
func (s *Service) orchestratorRun(ctx context.Context, agentName, workflowName, runName, session string) (*agentzv1alpha1.WorkflowRun, *apiutil.APIError) {
	run, apiErr := s.agentRun(ctx, agentName, workflowName, runName)
	if apiErr != nil {
		return nil, apiErr
	}
	if session != run.Status.SessionID {
		return nil, apiutil.Forbidden("only the run's own session can orchestrate its steps", errors.New("caller session is not the run session"))
	}
	return run, nil
}

// sharedRun resolves a WorkflowRun for any session of its Agent, as agentRun
// does, or for people who may use the Agent.
func (s *Service) sharedRun(ctx context.Context, agentName, workflowName, runName string) (*agentzv1alpha1.WorkflowRun, *apiutil.APIError) {
	auth, _ := requestAuthState(ctx)
	if auth.actorType != requestActorUser {
		return s.agentRun(ctx, agentName, workflowName, runName)
	}
	_, apiErr := s.resolveAgentAccess(ctx, agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return nil, apiErr
	}
	return s.tenantRun(ctx, agentName, workflowName, runName)
}

func (s *Service) tenantRun(ctx context.Context, agentName, workflowName, runName string) (*agentzv1alpha1.WorkflowRun, *apiutil.APIError) {
	ns, err := tenantNamespace(ctx)
	if err != nil {
		return nil, apiutil.Internal("unexpected server error", err)
	}
	run, err := s.getWorkflowRun(ctx, ns, agentName, workflowName, runName)
	if err != nil {
		return nil, mapKubeHTTPError("workflow run", err)
	}
	return run, nil
}
