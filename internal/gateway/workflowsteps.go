package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/accuknox/agentz/internal/gateway/steps"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// SubmitSteps handles POST /api/workflow/{agentName}/{workflowName}/run/{runName}/batches.
func (s *Service) SubmitSteps(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName, params gatewayapi.SubmitStepsParams) {
	ctx := r.Context()
	run, apiErr := s.agentRun(ctx, agentName, workflowName, runName, params.XAgentZSessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.SubmitStepsRequest
	if !decodeJSONBody(w, r, &req, false) {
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
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "conflict", reason, nil))
		return
	}
	definition, err := workflow.RunDefinition(ctx, s.db, run)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow definition", err))
		return
	}
	nodes := make([]string, len(definition.Nodes))
	for i, node := range definition.Nodes {
		nodes[i] = node.Name
	}
	var earlier wfv1.WorkflowList
	if err := s.steps.List(ctx, &earlier, steps.OfRun(run)...); err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	stepTemplates := &wfv1.WorkflowTemplate{}
	templatesKey := ctrlclient.ObjectKey{
		Namespace: run.Namespace,
		Name:      agentName + agentzv1alpha1.StepTemplateSuffix,
	}
	err = s.k8sClient.Get(ctx, templatesKey, stepTemplates)
	if apierrors.IsNotFound(err) {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusConflict, "conflict", "the Agent is not ready to run steps yet. Retry shortly", err,
		))
		return
	}
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	batch, fields, err := steps.Resolve(run, req, nodes, earlier.Items, stepTemplates)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"steps are invalid. Correct the listed fields and retry",
			errBadRequest,
			fields...,
		))
		return
	}
	// Without the Agent's LocalQueue and the Organisation's ClusterQueue no
	// step pod could ever be admitted.
	local := &kueue.LocalQueue{}
	err = s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Namespace: run.Namespace, Name: agentName}, local)
	queue := &kueue.ClusterQueue{}
	if err == nil {
		err = s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Name: string(local.Spec.ClusterQueue)}, queue)
	}
	if err == nil && !queue.DeletionTimestamp.IsZero() {
		err = apierrors.NewNotFound(kueue.SchemeGroupVersion.WithResource("clusterqueues").GroupResource(), queue.Name)
	}
	if apierrors.IsNotFound(err) {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "no_quota", "no quota configured for this Organisation", err))
		return
	}
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	if reason := steps.OverQuota(batch, queue); reason != "" {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "exceeds_quota", reason, nil))
		return
	}

	tenant, err := s.runTenant(ctx, run)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("workflow run", err))
		return
	}
	wf, err := steps.Compile(run, tenant, batch, stepTemplates, s.cfg.InternalK8sTokenAudience)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	if err := s.stageSkills(ctx, steps.RunPrefix(tenant, run.Namespace, run.UID), wf); err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	err = s.k8sClient.Create(ctx, wf)
	if apierrors.IsAlreadyExists(err) {
		submitted := &wfv1.Workflow{}
		err = s.k8sClient.Get(ctx, ctrlclient.ObjectKeyFromObject(wf), submitted)
		if err == nil && (!metav1.IsControlledBy(submitted, run) || !steps.SameSubmission(submitted, wf)) {
			reason := fmt.Sprintf("batch_key %q was already submitted with different steps. Choose a new batch_key", req.BatchKey)
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "batch_key_conflict", reason, nil))
			return
		}
		wf = submitted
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
	err := s.k8sClient.Get(ctx, key, wf)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	same, err := steps.Resubmits(wf, req)
	if err != nil || !same || !metav1.IsControlledBy(wf, run) {
		return nil, err
	}
	return wf, nil
}

// GetSteps handles GET /api/workflow/{agentName}/{workflowName}/run/{runName}/steps.
func (s *Service) GetSteps(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName, params gatewayapi.GetStepsParams) {
	ctx := r.Context()
	run, apiErr := s.sharedRun(ctx, agentName, workflowName, runName, params.XAgentZSessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	status, err := s.stepStatus(ctx, run)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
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
	ctx := r.Context()
	run, apiErr := s.sharedRun(ctx, agentName, workflowName, runName, nil)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	stages, err := workflow.RunStages(ctx, s.db, run)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusInternalServerError, "internal_error", "streaming is unavailable", nil))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	runs, cancel := s.resolver.watchWorkflowRuns()
	defer cancel()
	refresh := time.NewTicker(stepRefresh)
	defer refresh.Stop()

	sent := map[string]string{}
	live := true
	write := func() error {
		run, err := s.getWorkflowRun(ctx, run.Namespace, agentName, workflowName, runName)
		if err != nil {
			return err
		}
		status, err := s.stepStatus(ctx, run)
		if err != nil {
			return err
		}
		live = !run.Status.Phase.Terminal() || run.Status.OrchestratorTokensPending(time.Now())
		if !live {
			live = slices.ContainsFunc(status.Steps, func(step gatewayapi.RunStep) bool {
				return !steps.Finished(step.Status)
			})
		}
		event := gatewayapi.WatchWorkflowRunEvent{
			Batches: []gatewayapi.RunBatch{},
			Steps:   []gatewayapi.RunStep{},
		}
		var marshalErr error
		changed := func(key string, item any) bool {
			raw, err := json.Marshal(item)
			if err != nil {
				marshalErr = err
				return false
			}
			if sent[key] == string(raw) {
				return false
			}
			sent[key] = string(raw)
			return true
		}
		details := []gatewayapi.WorkflowRunDetail{workflow.RunDetail(run, stages)}
		if err := s.resolveCanceledBy(ctx, details); err != nil {
			return err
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
		if marshalErr != nil {
			return marshalErr
		}
		if event.Run == nil && len(event.Batches) == 0 && len(event.Steps) == 0 {
			return nil
		}
		raw, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}

	err = write()
	for err == nil {
		select {
		case <-ctx.Done():
			return
		case <-refresh.C:
			if live {
				err = write()
			}
		case event, open := <-runs:
			if !open {
				return
			}
			if event.Run.Namespace == run.Namespace && event.Run.Name == runName {
				err = write()
			}
		}
	}
	// A deleted run ends the stream. Reconnecting then reads 404.
	if !apierrors.IsNotFound(err) && !errors.Is(err, context.Canceled) {
		apiutil.RecordRequestError(w, "internal_error", err)
	}
}

// ReceiveSteps handles POST /api/workflow/{agentName}/{workflowName}/run/{runName}/steps/receive.
func (s *Service) ReceiveSteps(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName, params gatewayapi.ReceiveStepsParams) {
	ctx := r.Context()
	run, apiErr := s.agentRun(ctx, agentName, workflowName, runName, params.XAgentZSessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.ReceiveStepsRequest
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	status, err := s.stepStatus(ctx, run)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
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
		if err := s.k8sClient.Get(ctx, ctrlclient.ObjectKeyFromObject(run), current); err != nil {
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
		return s.k8sClient.Status().Patch(ctx, current, patch)
	})
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("receive steps", err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, received)
}

// stepStatus derives the run's batches and steps from Argo and Kueue.
func (s *Service) stepStatus(ctx context.Context, run *agentzv1alpha1.WorkflowRun) (gatewayapi.GetStepsResponse, error) {
	batches, pods, err := steps.List(ctx, s.steps, run)
	if err != nil {
		return gatewayapi.GetStepsResponse{}, err
	}
	gated := slices.ContainsFunc(pods, func(pod corev1.Pod) bool { return len(pod.Spec.SchedulingGates) > 0 })
	if !gated {
		return steps.Status(batches, pods, nil)
	}
	pending, err := s.queues.LocalQueues(run.Namespace).GetPendingWorkloadsSummary(ctx, run.Spec.AgentName, metav1.GetOptions{})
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
	run, apiErr := s.sharedRun(ctx, agentName, workflowName, runName, params.XAgentZSessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	wf := &wfv1.Workflow{}
	err := s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Namespace: run.Namespace, Name: batchID}, wf)
	if err == nil && wf.Labels[agentzv1alpha1.WorkflowRunUIDLabel] != string(run.UID) {
		err = apierrors.NewNotFound(wfv1.Resource("workflows"), batchID)
	}
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("step batch", err))
		return
	}
	if !steps.Settled(wf) {
		if err := steps.Cancel(ctx, s.k8sClient, wf); err != nil {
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
			if err := s.steps.Get(ctx, ctrlclient.ObjectKeyFromObject(wf), wf); err != nil {
				apiutil.WriteError(w, r, mapKubeHTTPError("step batch", err))
				return
			}
		}
	}
	status, err := steps.Status([]wfv1.Workflow{*wf}, nil, nil)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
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

// agentRun resolves a WorkflowRun for its own Agent acting from the run's
// session. The Agent's ServiceAccount token alone reaches orchestration
// routes. The session pins its tools to the run they serve.
func (s *Service) agentRun(ctx context.Context, agentName, workflowName, runName string, session *string) (*agentzv1alpha1.WorkflowRun, *apiutil.APIError) {
	auth, _ := requestAuthState(ctx)
	if auth.actorType != requestActorSystem || auth.actorName != agentName {
		return nil, apiutil.NewError(
			http.StatusForbidden,
			"forbidden",
			"only the run's Agent can orchestrate its steps",
			errors.New("caller is not the Agent ServiceAccount"),
		)
	}
	run, apiErr := s.tenantRun(ctx, agentName, workflowName, runName)
	if apiErr != nil {
		return nil, apiErr
	}
	if session == nil || *session != run.Status.SessionID {
		return nil, apiutil.NewError(
			http.StatusForbidden,
			"forbidden",
			"only the run's own session can orchestrate its steps",
			errors.New("caller session is not the run session"),
		)
	}
	return run, nil
}

// sharedRun resolves a WorkflowRun for its Agent, as agentRun does, or for
// people who may use the Agent.
func (s *Service) sharedRun(ctx context.Context, agentName, workflowName, runName string, session *string) (*agentzv1alpha1.WorkflowRun, *apiutil.APIError) {
	auth, _ := requestAuthState(ctx)
	if auth.actorType != requestActorUser {
		return s.agentRun(ctx, agentName, workflowName, runName, session)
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
		return nil, apiutil.NewError(http.StatusInternalServerError, "internal_error", "unexpected server error", err)
	}
	run, err := s.getWorkflowRun(ctx, ns, agentName, workflowName, runName)
	if err != nil {
		return nil, mapKubeHTTPError("workflow run", err)
	}
	return run, nil
}
