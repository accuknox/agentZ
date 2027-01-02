package gateway

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/steps"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const defaultRunTimeoutSeconds int32 = 3600

// PatchWorkflowRunStatus handles PATCH /api/workflow/{agentName}/{workflowName}/run/{runName}/status.
func (s *Service) PatchWorkflowRunStatus(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName, params gatewayapi.PatchWorkflowRunStatusParams) {
	var req gatewayapi.PatchWorkflowRunStatusRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	run, apiErr := s.orchestratorRun(r.Context(), agentName, workflowName, runName, params.XAgentZSessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	message := strings.TrimSpace(ptr.Deref(req.Message, ""))

	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	err := workflow.PatchRunStatus(r.Context(), s.kube.client, run.Namespace, agentName, workflowName, runName, req, message)
	if err != nil {
		var phaseErr *workflow.RunPhaseConflictError
		switch {
		case errors.Is(err, workflow.ErrWorkflowRunTerminal):
			apiutil.WriteError(w, r, apiutil.Conflict("workflow run already has a terminal status", err))
		case errors.As(err, &phaseErr):
			apiutil.WriteError(w, r, apiutil.Conflict(err.Error(), err))
		default:
			apiutil.WriteError(w, r, mapKubeHTTPError("patch workflow run status", err))
		}
		return
	}

	if run.Spec.Delivery != nil && s.worker == nil {
		err = s.kube.client.Get(r.Context(), ctrlclient.ObjectKeyFromObject(run), run)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if err := s.enqueueWorkflowSession(r.Context(), access, run); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// PatchWorkflowRunNodeStatus handles PATCH /api/workflow/{agentName}/{workflowName}/run/{runName}/nodes/{nodeName}/status.
func (s *Service) PatchWorkflowRunNodeStatus(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName, nodeName gatewayapi.WorkflowNodeName, params gatewayapi.PatchWorkflowRunNodeStatusParams) {
	var req gatewayapi.PatchWorkflowRunNodeStatusRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	run, apiErr := s.orchestratorRun(r.Context(), agentName, workflowName, runName, params.XAgentZSessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	message := strings.TrimSpace(ptr.Deref(req.Message, ""))

	if req.Phase == gatewayapi.WorkflowRunNodePatchPhaseSucceeded {
		status, err := s.stepStatus(r.Context(), s.kube.live, run)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		var unfinished []string
		for _, step := range status.Steps {
			if step.NodeName == nodeName && !steps.Finished(step.Status) {
				unfinished = append(unfinished, step.Id)
			}
		}
		if len(unfinished) > 0 {
			pending := strings.Join(unfinished, ", ")
			reason := fmt.Sprintf("node %q has unfinished steps %s. Wait for them before marking it Succeeded", nodeName, pending)
			apiutil.WriteError(w, r, apiutil.Conflict(reason, nil))
			return
		}
	}

	err := workflow.PatchRunNodeStatus(r.Context(), s.kube.client, run.Namespace, agentName, workflowName, runName, nodeName, req, message)
	if err != nil {
		var phaseErr *workflow.RunPhaseConflictError
		var nodePhaseErr *workflow.NodePhaseConflictError
		switch {
		case errors.Is(err, workflow.ErrWorkflowNotFound):
			apiutil.WriteError(w, r, apiutil.NotFound("workflow not found", err))
		case errors.Is(err, workflow.ErrWorkflowRunNodeNotFound):
			apiutil.WriteError(w, r, apiutil.NotFound("workflow run node not found", err))
		case errors.Is(err, workflow.ErrWorkflowRunTerminal):
			apiutil.WriteError(w, r, apiutil.Conflict("workflow run already has a terminal status", err))
		case errors.As(err, &phaseErr), errors.As(err, &nodePhaseErr):
			apiutil.WriteError(w, r, apiutil.Conflict(err.Error(), err))
		default:
			apiutil.WriteError(w, r, mapKubeHTTPError("patch workflow run node status", err))
		}
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// InvokeWorkflowWebhook handles POST /api/workflow/{agentName}/{workflowName}/webhook.
func (s *Service) InvokeWorkflowWebhook(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, params gatewayapi.InvokeWorkflowWebhookParams) {
	var req gatewayapi.InvokeWorkflowWebhookJSONRequestBody
	if apiErr := apiutil.DecodeJSONBody(r, &req, true); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	auth, ok := requestAuthState(r.Context())
	if !ok || auth.apiKeyID == "" {
		apiutil.WriteError(w, r, apiutil.Unauthorized("missing or invalid credentials", errBadRequest))
		return
	}

	var key string
	if params.IdempotencyKey != nil {
		key = auth.apiKeyID + "\n" + *params.IdempotencyKey
	}
	start := gatewayapi.StartWorkflowRunRequest{
		Inputs:         &req,
		TimeoutSeconds: params.TimeoutSeconds,
	}
	s.startDirectRun(w, r, agentName, workflowName, start, auth.apiKeyID, key)
}

// StartWorkflowRun handles POST /api/workflow/{agentName}/{workflowName}/run.
func (s *Service) StartWorkflowRun(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, params gatewayapi.StartWorkflowRunParams) {
	var req gatewayapi.StartWorkflowRunRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	auth, _ := requestAuthState(r.Context())
	key := auth.actorID + "\n" + params.IdempotencyKey
	s.startDirectRun(w, r, agentName, workflowName, req, "", key)
}

func (s *Service) startDirectRun(w http.ResponseWriter, r *http.Request, agentName, workflowName string, start gatewayapi.StartWorkflowRunRequest, apiKeyID, key string) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	rawInputs, err := json.Marshal(start.Inputs)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("marshal workflow run inputs: %w", err)))
		return
	}
	timeoutSeconds := ptr.Deref(start.TimeoutSeconds, defaultRunTimeoutSeconds)
	continues := ptr.Deref(start.ContinueRun, "")
	if access, placed := placedAccess(r.Context()); placed {
		req := &pb.StartRunRequest{
			WorkflowName:    workflowName,
			RequestKey:      cmp.Or(key, rand.Text()),
			InputsJson:      rawInputs,
			TimeoutSeconds:  timeoutSeconds,
			WebhookApiKeyId: apiKeyID,
			ContinueRun:     continues,
		}
		s.startPlacedDirectRun(w, r, access, agentName, req, key != "", start.Delivery)
		return
	}
	if key != "" {
		existing, err := workflow.KeyedRun(r.Context(), s.kube.client, ns, agentName, workflowName, rawInputs, timeoutSeconds, key)
		if err != nil {
			apiutil.WriteError(w, r, mapKubeHTTPError("start workflow run", err))
			return
		}
		if existing != nil {
			apiutil.WriteJSON(w, http.StatusAccepted, existing)
			return
		}
	}

	var fields []gatewayapi.FieldError
	// Admission validates the inputs a continued run copies.
	if continues == "" {
		fields, err = workflow.ValidateRunInputs(r.Context(), s.db.pool, ns, agentName, workflowName, rawInputs)
	}
	if err != nil {
		if errors.Is(err, workflow.ErrWorkflowNotFound) {
			apiutil.WriteError(w, r, apiutil.NotFound("workflow not found", err))
			return
		}
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}

	delivery, release, err := s.workflowDelivery(r.Context(), agentName, start.Delivery)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("bind conversation", err))
		return
	}
	defer release()
	run := workflow.DirectRun(ns, agentName, workflowName, rawInputs, timeoutSeconds, apiKeyID, key, delivery)
	resp, err := workflow.CreateDirectRun(r.Context(), s.kube.client, run, continues)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("start workflow run", err))
		return
	}

	apiutil.WriteJSON(w, http.StatusAccepted, resp)
}

func (s *Service) startPlacedDirectRun(w http.ResponseWriter, r *http.Request, a resourceAccess, agentName string, req *pb.StartRunRequest, retryable bool, conversation *gatewayapi.WorkflowDelivery) {
	delivery, release, err := s.workflowDelivery(r.Context(), agentName, conversation)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("bind conversation", err))
		return
	}
	// The delivery names this exact chat, and is checked again with the result.
	release()
	if delivery != nil {
		req.DeliveryJson, err = json.Marshal(delivery)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	}
	summary, apiErr := s.startPlacedRun(r.Context(), a, agentName, req, retryable)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusAccepted, summary)
}

// ListWorkflowWebhookTriggers handles GET /api/workflow/{agentName}/webhook.
func (s *Service) ListWorkflowWebhookTriggers(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListWorkflowWebhookTriggersParams) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	limit := pageLimit(params.Limit)

	offset, apiErr := decodeOffsetPageToken(params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	workflowName := ptr.Deref(params.WorkflowName, "")
	if access, placed := placedAccess(r.Context()); placed {
		items, err := s.placedWebhookTriggers(r.Context(), access, agentName, workflowName)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		page, next := offsetPage(items, offset, limit)
		apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListWorkflowWebhookTriggersResponse{
			WebhookTriggers: page,
			NextPageToken:   next,
		})
		return
	}
	items, nextOffset, err := workflow.ListWebhookTriggers(r.Context(), s.kube.client, ns, agentName, workflowName, limit, offset)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("list workflow webhook triggers", err))
		return
	}

	resp := gatewayapi.ListWorkflowWebhookTriggersResponse{WebhookTriggers: items}
	if nextOffset > 0 {
		resp.NextPageToken = encodeOffsetToken(nextOffset)
	}
	apiutil.WriteJSON(w, http.StatusOK, resp)
}

// ListWorkflowRuns handles GET /api/workflow/{agentName}/{workflowName}/run.
func (s *Service) ListWorkflowRuns(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, params gatewayapi.ListWorkflowRunsParams) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	if fields := workflow.ValidateRunListFilters(params); len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}

	limit := pageLimit(params.Limit)

	offset, apiErr := decodeOffsetPageToken(params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	if access, placed := placedAccess(r.Context()); placed {
		s.writePlacedRuns(w, r, access, agentName, workflowName, params, limit, offset)
		return
	}
	destinations, err := s.workflowDestinations(r.Context(), agentName)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("list workflow destinations", err))
		return
	}
	runs, nextOffset, err := workflow.ListRuns(
		r.Context(), s.kube.client, ns, agentName, workflowName, params, limit, offset, deliveredTo(destinations),
	)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("list workflow runs", err))
		return
	}

	resp := gatewayapi.ListWorkflowRunsResponse{
		WorkflowRuns: make([]gatewayapi.WorkflowRunSummary, len(runs)),
	}
	for i, run := range runs {
		resp.WorkflowRuns[i] = workflow.RunSummary(run)
	}
	if nextOffset > 0 {
		resp.NextPageToken = encodeOffsetToken(nextOffset)
	}
	apiutil.WriteJSON(w, http.StatusOK, resp)
}

func deliveredTo(destinations map[string]int64) func(*agentzv1alpha1.WorkflowDelivery) bool {
	return func(delivery *agentzv1alpha1.WorkflowDelivery) bool {
		return workflow.Delivered(delivery, destinations)
	}
}

// WatchWorkflowRuns handles POST /api/workflow/{agentName}/{workflowName}/run/watch.
func (s *Service) WatchWorkflowRuns(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName) {
	s.serveStream(w, r, func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError) {
		ns, err := tenantNamespace(r.Context())
		if err != nil {
			return nil, apiutil.RequestFailed(err)
		}
		var req gatewayapi.WatchWorkflowRunsRequest
		if apiErr := apiutil.DecodeJSONBody(r, &req, true); apiErr != nil {
			return nil, apiErr
		}
		runNames := ptr.Deref(req.RunNames, nil)
		if access, placed := placedAccess(r.Context()); placed {
			return s.watchPlacedRuns(access, agentName, workflowName, runNames), nil
		}
		// Watch before listing so no change slips in between.
		watched := s.kube.resolver.runs.watch(
			r.Context(),
			ns,
			func(run *agentzv1alpha1.WorkflowRun) bool {
				ofWorkflow := run.Spec.AgentName == agentName && run.Spec.WorkflowName == workflowName
				return ofWorkflow && (len(runNames) == 0 || slices.Contains(runNames, run.Name))
			},
			wake,
		)
		initial, err := s.watchedWorkflowRuns(r.Context(), ns, agentName, workflowName, runNames)
		if err != nil {
			return nil, apiutil.RequestFailed(err)
		}
		sent := sentItems[gatewayapi.WorkflowRunDetail]{}
		return &stream{
			update: func(ctx context.Context, out sseWriter) (time.Duration, error) {
				runs := initial
				initial = nil
				// Each change carries its run, so only the caller's right to see
				// it is checked before it is sent.
				var deleted []gatewayapi.WorkflowRunDetail
				for _, c := range watched.take() {
					_, wasSent := sent[c.object.Name]
					if c.deleted && !wasSent {
						continue
					}
					err := s.authorizeRunDelivery(ctx, agentName, c.object)
					if errors.Is(err, pgx.ErrNoRows) {
						continue
					}
					if err != nil {
						return 0, err
					}
					if !c.deleted {
						runs = append(runs, c.object)
						continue
					}
					item, _ := sent.forget(c.object.Name)
					deleted = append(deleted, item)
				}
				if len(deleted) > 0 {
					err := out.send("DELETE", gatewayapi.WatchWorkflowRunsEvent{WorkflowRuns: deleted})
					if err != nil {
						return 0, err
					}
				}
				items := make([]gatewayapi.WorkflowRunDetail, 0, len(runs))
				for _, run := range runs {
					items = append(items, workflow.RunDetail(run))
				}
				if err := s.resolveCanceledBy(ctx, items); err != nil {
					return 0, err
				}
				changed, err := sent.changed(items, func(item gatewayapi.WorkflowRunDetail) string { return item.Name })
				if err != nil || len(changed) == 0 {
					return 0, err
				}
				return 0, out.send("", gatewayapi.WatchWorkflowRunsEvent{WorkflowRuns: changed})
			},
		}, nil
	})
}

// watchedWorkflowRuns lists the runs a new stream starts with: the named
// ones, or else the newest. Listing hides runs delivered to chats the caller
// cannot see.
func (s *Service) watchedWorkflowRuns(ctx context.Context, ns, agentName, workflowName string, runNames []string) ([]*agentzv1alpha1.WorkflowRun, error) {
	if len(runNames) == 0 {
		destinations, err := s.workflowDestinations(ctx, agentName)
		if err != nil {
			return nil, err
		}
		params := gatewayapi.ListWorkflowRunsParams{}
		runs, _, err := workflow.ListRuns(ctx, s.kube.client, ns, agentName, workflowName, params, 200, 0, deliveredTo(destinations))
		return runs, err
	}
	var runs []*agentzv1alpha1.WorkflowRun
	for _, name := range runNames {
		run, err := s.getWorkflowRun(ctx, ns, agentName, workflowName, name)
		if apierrors.IsNotFound(err) || errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, nil
}

// GetWorkflowRun handles GET /api/workflow/{agentName}/{workflowName}/run/{runName}.
func (s *Service) GetWorkflowRun(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName) {
	if access, placed := placedAccess(r.Context()); placed {
		run, apiErr := s.readPlacedRun(r.Context(), access, agentName, workflowName, runName)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		details := []gatewayapi.WorkflowRunDetail{run.view}
		if err := s.resolveCanceledBy(r.Context(), details); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		apiutil.WriteJSON(w, http.StatusOK, details[0])
		return
	}
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	run, err := s.getWorkflowRun(r.Context(), ns, agentName, workflowName, runName)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow run", err))
		return
	}

	details := []gatewayapi.WorkflowRunDetail{workflow.RunDetail(run)}
	if err := s.resolveCanceledBy(r.Context(), details); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, details[0])
}

// GetWorkflowRunDefinition handles GET /api/workflow/{agentName}/{workflowName}/run/{runName}/definition.
func (s *Service) GetWorkflowRunDefinition(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	access, placed := placedAccess(r.Context())
	var id string
	switch {
	case placed:
		run, apiErr := s.readPlacedRun(r.Context(), access, agentName, workflowName, runName)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		id = ptr.Deref(run.view.Revision, "")
	default:
		run, err := s.getWorkflowRun(r.Context(), ns, agentName, workflowName, runName)
		if err != nil {
			apiutil.WriteError(w, r, mapKubeHTTPError("get workflow run", err))
			return
		}
		id = run.Spec.Revision
	}
	definition, apiErr := s.workflowRevision(r.Context(), ns, agentName, workflowName, id)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, definition)
}

// resolveCanceledBy fills in the people who canceled runs.
func (s *Service) resolveCanceledBy(ctx context.Context, details []gatewayapi.WorkflowRunDetail) error {
	var ids []string
	for _, detail := range details {
		if detail.CanceledBy != nil {
			ids = append(ids, detail.CanceledBy.Id)
		}
	}
	actors, err := s.resourceActors(ctx, ids...)
	if err != nil {
		return err
	}
	for i, detail := range details {
		if detail.CanceledBy != nil {
			actor := actors[detail.CanceledBy.Id]
			details[i].CanceledBy = &actor
		}
	}
	return nil
}

// DeleteWorkflowRun handles DELETE /api/workflow/{agentName}/{workflowName}/run/{runName}.
func (s *Service) DeleteWorkflowRun(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName) {
	if onCustomerCluster(r.Context()) {
		s.stopPlacedRunRequest(w, r, agentName, workflowName, runName, nil)
		return
	}
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	run, err := s.getWorkflowRun(r.Context(), ns, agentName, workflowName, runName)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow run", err))
		return
	}
	if err := workflow.DeleteRun(r.Context(), s.kube.client, run); err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("delete workflow run", err))
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// CancelWorkflowRun handles POST /api/workflow/{agentName}/{workflowName}/run/{runName}/cancel.
func (s *Service) CancelWorkflowRun(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName) {
	auth, _ := requestAuthState(r.Context())
	var userID string
	if auth.actorType == requestActorUser {
		userID = auth.actorID
	}
	if auth.installationID != "" {
		s.stopPlacedRunRequest(w, r, agentName, workflowName, runName, &userID)
		return
	}
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	run, err := s.getWorkflowRun(r.Context(), ns, agentName, workflowName, runName)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow run", err))
		return
	}
	_, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	message := "Canceled"
	if auth.actorName != "" {
		message += " by " + auth.actorName
	}
	err = workflow.CancelRun(r.Context(), s.kube.client, run, userID, message)
	if errors.Is(err, workflow.ErrWorkflowRunTerminal) {
		apiutil.WriteError(w, r, apiutil.Conflict("workflow run already finished", err))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("cancel workflow run", err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// stopPlacedRunRequest deletes a run on a customer cluster, or cancels it
// when canceledBy is set.
func (s *Service) stopPlacedRunRequest(w http.ResponseWriter, r *http.Request, agentName, workflowName, runName string, canceledBy *string) {
	access, _ := placedAccess(r.Context())
	run, apiErr := s.readPlacedRun(r.Context(), access, agentName, workflowName, runName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	complete, apiErr := s.stopPlacedRun(r.Context(), access, run, canceledBy)
	writeStopped(w, r, complete, apiErr)
}

func (s *Service) getWorkflowRun(ctx context.Context, namespace, agent, workflowName, name string) (*agentzv1alpha1.WorkflowRun, error) {
	run := &agentzv1alpha1.WorkflowRun{}
	err := s.kube.client.Get(ctx, ctrlclient.ObjectKey{Namespace: namespace, Name: name}, run)
	if err != nil {
		return nil, err
	}
	if run.Spec.AgentName != agent || run.Spec.WorkflowName != workflowName {
		return nil, pgx.ErrNoRows
	}
	if err := s.authorizeRunDelivery(ctx, agent, run); err != nil {
		return nil, err
	}
	return run, nil
}

// authorizeRunDelivery lets the caller see a run delivered into a chat only
// when they can see that chat.
func (s *Service) authorizeRunDelivery(ctx context.Context, agent string, run *agentzv1alpha1.WorkflowRun) error {
	// A customer cluster serves its runs only to the agent they belong to.
	if s.worker != nil {
		auth, _ := requestAuthState(ctx)
		if auth.workerAgent == nil || !run.DeletionTimestamp.IsZero() {
			return pgx.ErrNoRows
		}
		own, err := inputworkflow.BelongsTo(ctx, s.kube.live, run, auth.workerAgent)
		if err != nil {
			return err
		}
		if !own {
			return pgx.ErrNoRows
		}
		return nil
	}
	if run.Spec.Delivery == nil {
		return nil
	}
	access, apiErr := s.resolveAgentAccess(ctx, agent, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return apiErr
	}
	return s.authorizeWorkflowDelivery(ctx, access, agent, run.Spec.Delivery)
}

// DeliverWorkflowSession queues a finished run's result into the chat session it delivers to.
func (s *Service) DeliverWorkflowSession(w http.ResponseWriter, r *http.Request, agent, workflowName, name string) {
	namespace, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	run, err := s.getWorkflowRun(r.Context(), namespace, agent, workflowName, name)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow run", err))
		return
	}
	access, apiErr := s.resolveAgentAccess(r.Context(), agent, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if err := s.enqueueWorkflowSession(r.Context(), access, run); err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("deliver workflow session", err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// workflowResult is what workflow-result.tmpl renders: the run, and why it
// ended as the API reports it.
type workflowResult struct {
	*agentzv1alpha1.WorkflowRun
	Reason gatewayapi.WorkflowRunReason
}

func (s *Service) enqueueWorkflowSession(ctx context.Context, access resourceAccess, run *agentzv1alpha1.WorkflowRun) error {
	if run.Spec.Delivery == nil {
		return nil
	}
	release, err := s.lockChatInputs(ctx, access.workspaceID, run.Spec.AgentName, run.Spec.Delivery.SessionID, "")
	if err != nil {
		return err
	}
	defer release()
	err = s.authorizeWorkflowDelivery(ctx, access, run.Spec.AgentName, run.Spec.Delivery)
	if err != nil {
		return err
	}
	if !run.DeletionTimestamp.IsZero() {
		return pgx.ErrNoRows
	}
	if run.Spec.ScheduleRef != nil {
		schedule := &agentzv1alpha1.WorkflowSchedule{}
		key := ctrlclient.ObjectKey{Namespace: run.Namespace, Name: run.Spec.ScheduleRef.Name}
		err := s.kube.client.Get(ctx, key, schedule)
		if apierrors.IsNotFound(err) {
			return pgx.ErrNoRows
		}
		if err != nil {
			return err
		}
		// A recreated schedule is a new subscription and cannot revive an old run.
		owner := metav1.GetControllerOf(run)
		if owner == nil || owner.UID != schedule.UID || !schedule.DeletionTimestamp.IsZero() {
			return pgx.ErrNoRows
		}
	}
	// A quiet run found nothing to report, so it does not wake the conversation.
	if !run.Status.Phase.Terminal() || run.Status.Quiet {
		return nil
	}
	aborted := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionSessionAborted)
	if aborted != nil && aborted.Status != metav1.ConditionTrue {
		return nil
	}
	if run.Status.SessionID != "" {
		client, err := s.agentClient(ctx, access.namespace, run.Spec.AgentName, s.agents.http)
		if err != nil {
			return err
		}
		// Results are delivered once the background work the run started
		// has reported back too. A deleted session has nothing left to report.
		settled, err := inputworkflow.SessionSettled(ctx, client, run.Spec.AgentName, run.Status.SessionID)
		if errors.Is(err, inputworkflow.ErrSessionNotFound) {
			settled, err = true, nil
		}
		if err != nil || !settled {
			return err
		}
	}
	_, err = enqueueWorkflowResult(ctx, s.db.queries, access.workspaceID, run)
	return err
}

func enqueueWorkflowResult(ctx context.Context, q gatewaydb.Querier, workspaceID string, run *agentzv1alpha1.WorkflowRun) (int64, error) {
	var text strings.Builder
	err := gatewayPrompts.ExecuteTemplate(&text, "workflow-result.tmpl", workflowResult{run, workflow.RunSummary(run).Reason})
	if err != nil {
		return 0, fmt.Errorf("render workflow result: %w", err)
	}
	content, err := json.Marshal(gatewayapi.ChatInputContent{
		Text:        text.String(),
		Attachments: []gatewayapi.ChatAttachment{},
	})
	if err != nil {
		return 0, err
	}
	return q.GatewayEnqueueWorkflowSession(ctx, gatewaydb.GatewayEnqueueWorkflowSessionParams{
		WorkspaceID:     workspaceID,
		AgentName:       run.Spec.AgentName,
		SessionID:       run.Spec.Delivery.SessionID,
		Generation:      run.Spec.Delivery.Generation,
		RunUid:          pgtype.Text{String: string(run.UID), Valid: true},
		Content:         content,
		WorkflowName:    run.Spec.WorkflowName,
		WorkflowRunName: run.Name,
	})
}
