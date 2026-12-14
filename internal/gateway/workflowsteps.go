package gateway

import (
	"context"
	"encoding/json"
	"errors"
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
	visibility "sigs.k8s.io/kueue/apis/visibility/v1beta2"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	"github.com/accuknox/agentz/internal/steps"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// GetSteps handles GET /api/agent/{agentName}/steps/{scope}/{scopeId}.
func (s *Service) GetSteps(w http.ResponseWriter, r *http.Request, agent string, scope gatewayapi.StepScope, id string, params gatewayapi.GetStepsParams) {
	ctx := r.Context()
	target, apiErr := s.readSteps(ctx, agent, scope, id, params.XAgentZSessionID, params.XAgentZInputID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	status, err := s.runSteps(ctx, s.kube.cache, target.run, params.Detail != nil && *params.Detail)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	filterSteps(&status, params)
	delivered := make(map[string]bool)
	switch {
	case target.workflow != nil:
		for _, d := range target.workflow.Status.Deliveries {
			delivered[d.Step] = true
		}
	case len(status.Steps) != 0:
		claims, err := s.db.queries.GatewayStepDeliveries(ctx, string(target.run.UID))
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		for _, claim := range claims {
			delivered[claim.StepID] = claim.Delivered
		}
	}
	for i := range status.Steps {
		status.Steps[i].Delivered = new(delivered[status.Steps[i].Id])
	}
	apiutil.WriteJSON(w, http.StatusOK, status)
}

func filterSteps(status *gatewayapi.GetStepsResponse, params gatewayapi.GetStepsParams) {
	status.Steps = slices.DeleteFunc(status.Steps, func(step gatewayapi.RunStep) bool {
		return params.StepId != nil && !slices.Contains(*params.StepId, step.Id) ||
			params.Name != nil && !slices.Contains(*params.Name, step.Name)
	})
	status.Total = new(len(status.Steps))
	if params.Offset != nil {
		status.Steps = status.Steps[min(*params.Offset, len(status.Steps)):]
	}
	if params.Limit != nil && *params.Limit < len(status.Steps) {
		status.Steps = status.Steps[:*params.Limit]
	}
	included := make(map[string]bool)
	for _, step := range status.Steps {
		included[step.BatchId] = true
	}
	status.Batches = slices.DeleteFunc(status.Batches, func(batch gatewayapi.RunBatch) bool {
		return !included[batch.Id]
	})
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
			status, err := s.stepStatus(ctx, s.kube.cache, current)
			if err != nil {
				return 0, err
			}
			var refresh time.Duration
			live := !current.Status.Phase.Terminal() || current.Status.OrchestratorTokensPending(time.Now())
			if !live {
				live = slices.ContainsFunc(status.Steps, func(step gatewayapi.RunStep) bool {
					return !steps.Finished(step.Status)
				})
			}
			if live {
				refresh = stepRefresh
			}
			event := gatewayapi.WatchWorkflowRunEvent{
				Batches: []gatewayapi.RunBatch{},
				Steps:   []gatewayapi.RunStep{},
			}
			details := []gatewayapi.WorkflowRunDetail{workflow.RunDetail(current)}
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

// ReceiveSteps handles POST /api/agent/{agentName}/steps/{scope}/{scopeId}/receive.
func (s *Service) ReceiveSteps(w http.ResponseWriter, r *http.Request, agent string, scope gatewayapi.StepScope, id string, params gatewayapi.ReceiveStepsParams) {
	ctx := r.Context()
	target, release, apiErr := s.writeSteps(ctx, agent, scope, id, params.XAgentZSessionID, params.XAgentZInputID, false)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	defer release()
	var req gatewayapi.ReceiveStepsRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	status, err := s.runSteps(ctx, s.kube.cache, target.run, false)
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
	run := target.workflow
	if run == nil {
		var finished []string
		for _, step := range received.Steps {
			if steps.Finished(step.Status) {
				finished = append(finished, step.Id)
			}
		}
		received.Notified, apiErr = s.receiveChatSteps(ctx, target, finished, req.MessageId, req.CallId)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		apiutil.WriteJSON(w, http.StatusOK, received)
		return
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
func (s *Service) stepStatus(ctx context.Context, reader ctrlclient.Reader, run *agentzv1alpha1.WorkflowRun) (gatewayapi.GetStepsResponse, error) {
	child, err := s.workflowStepRun(ctx, run, false)
	if err != nil {
		return gatewayapi.GetStepsResponse{}, err
	}
	return s.runSteps(ctx, reader, child, false)
}

func (s *Service) runSteps(ctx context.Context, reader ctrlclient.Reader, run *agentzv1alpha1.StepRun, detail bool) (gatewayapi.GetStepsResponse, error) {
	if run == nil {
		return steps.Status(nil, nil, nil)
	}
	batches, pods, err := steps.List(ctx, reader, run)
	if err != nil {
		return gatewayapi.GetStepsResponse{}, err
	}
	gated := slices.ContainsFunc(pods, func(pod corev1.Pod) bool { return len(pod.Spec.SchedulingGates) > 0 })
	var positions []visibility.PendingWorkload
	if gated {
		queue := s.kube.queues.LocalQueues(run.Namespace)
		pending, err := queue.GetPendingWorkloadsSummary(ctx, run.Spec.AgentName, metav1.GetOptions{})
		if err != nil {
			slog.WarnContext(ctx, "read Kueue queue positions", "namespace", run.Namespace, "queue", run.Spec.AgentName, "error", err)
			pending = &visibility.PendingWorkloadsSummary{}
		}
		positions = pending.Items
	}
	if detail {
		return steps.Details(batches, pods, positions, run.Spec.Environment.Image)
	}
	return steps.Status(batches, pods, positions)
}

// batchCancelWait bounds how long cancelling a batch waits for its cleanup.
// About ten seconds is usual.
const batchCancelWait = time.Minute

// CancelStepBatch handles POST /api/agent/{agentName}/steps/{scope}/{scopeId}/batches/{batchId}/cancel.
func (s *Service) CancelStepBatch(w http.ResponseWriter, r *http.Request, agent string, scope gatewayapi.StepScope, id string, batchID gatewayapi.StepBatchID, params gatewayapi.CancelStepBatchParams) {
	ctx := r.Context()
	target, release, apiErr := s.writeSteps(ctx, agent, scope, id, params.XAgentZSessionID, params.XAgentZInputID, false)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	wf := &wfv1.Workflow{}
	err := s.kube.client.Get(ctx, ctrlclient.ObjectKey{Namespace: target.run.Namespace, Name: batchID}, wf)
	if err == nil && !metav1.IsControlledBy(wf, target.run) {
		err = apierrors.NewNotFound(wfv1.Resource("workflows"), batchID)
	}
	if err == nil && !steps.Settled(wf) && !steps.Canceling(wf) {
		err = steps.Cancel(ctx, s.kube.client, wf)
	}
	release()
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("cancel step batch", err))
		return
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
		cause := errors.New("caller is not the Agent ServiceAccount")
		return nil, apiutil.Forbidden("only the run's Agent can reach its steps", cause)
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
		cause := errors.New("caller session is not the run session")
		return nil, apiutil.Forbidden("only the run's own session can orchestrate its steps", cause)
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
