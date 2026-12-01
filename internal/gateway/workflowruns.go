package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/accuknox/agentz/internal/authorization"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/steps"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const defaultRunTimeoutSeconds int32 = 3600

// PatchWorkflowRunStatus handles PATCH /api/workflow/{agentName}/{workflowName}/run/{runName}/status.
func (s *Service) PatchWorkflowRunStatus(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}

	var req gatewayapi.PatchWorkflowRunStatusRequest
	if !decodeJSONBody(w, r, &req, false) {
		return
	}

	agentName := strings.TrimSpace(agtName)
	workflowName = strings.TrimSpace(workflowName)
	runName = strings.TrimSpace(runName)
	boundRun, bindingErr := s.getWorkflowRun(r.Context(), ns, agentName, workflowName, runName)
	if bindingErr != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow run", bindingErr))
		return
	}

	var message string
	if req.Message != nil {
		message = strings.TrimSpace(*req.Message)
	}

	fields := workflow.ValidateLookupRequest(agentName, workflowName)
	fields = append(fields, workflow.ValidateRunName(runName)...)
	fields = append(fields, workflow.ValidateRunTerminalPhase(req.Phase)...)
	fields = append(fields, workflow.ValidateRunStatusMessage(message)...)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"request validation failed",
			errBadRequest,
			fields...,
		))
		return
	}

	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	err = workflow.PatchRunStatus(
		r.Context(),
		s.k8sClient,
		ns,
		agentName,
		workflowName,
		runName,
		req,
		message,
	)
	if err != nil {
		var phaseErr *workflow.RunPhaseConflictError
		switch {
		case errors.Is(err, workflow.ErrWorkflowRunTerminal):
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusConflict,
				"conflict",
				"workflow run already has a terminal status",
				err,
			))
		case errors.As(err, &phaseErr):
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusConflict,
				"conflict",
				err.Error(),
				err,
			))
		default:
			apiutil.WriteError(w, r, mapKubeHTTPError("patch workflow run status", err))
		}
		return
	}

	if boundRun.Spec.Delivery != nil {
		err = s.k8sClient.Get(r.Context(), ctrlclient.ObjectKeyFromObject(boundRun), boundRun)
		if err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
		if err := s.enqueueWorkflowSession(r.Context(), access, boundRun); err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// PatchWorkflowRunNodeStatus handles PATCH /api/workflow/{agentName}/{workflowName}/run/{runName}/nodes/{nodeName}/status.
func (s *Service) PatchWorkflowRunNodeStatus(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName, nodeName gatewayapi.WorkflowNodeName) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}

	var req gatewayapi.PatchWorkflowRunNodeStatusRequest
	if !decodeJSONBody(w, r, &req, false) {
		return
	}

	agentName := strings.TrimSpace(agtName)
	workflowName = strings.TrimSpace(workflowName)
	runName = strings.TrimSpace(runName)
	run, bindingErr := s.getWorkflowRun(r.Context(), ns, agentName, workflowName, runName)
	if bindingErr != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow run", bindingErr))
		return
	}

	nodeName = strings.TrimSpace(nodeName)

	var message string
	if req.Message != nil {
		message = strings.TrimSpace(*req.Message)
	}

	fields := workflow.ValidateLookupRequest(agentName, workflowName)
	fields = append(fields, workflow.ValidateRunName(runName)...)
	fields = append(fields, workflow.ValidateNodeName(nodeName)...)
	fields = append(fields, workflow.ValidateRunNodePatchPhase(req.Phase)...)
	fields = append(fields, workflow.ValidateRunStatusMessage(message)...)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"request validation failed",
			errBadRequest,
			fields...,
		))
		return
	}

	if req.Phase == gatewayapi.WorkflowRunNodePatchPhaseSucceeded {
		status, err := s.stepStatus(r.Context(), run)
		if err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
		var unfinished []string
		for _, step := range status.Steps {
			if step.NodeName == nodeName && !steps.Finished(step.Status) {
				unfinished = append(unfinished, step.Id)
			}
		}
		if len(unfinished) > 0 {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "conflict",
				fmt.Sprintf("node %q has unfinished steps %s; wait for them before marking it Succeeded",
					nodeName, strings.Join(unfinished, ", ")), nil))
			return
		}
	}

	err = workflow.PatchRunNodeStatus(
		r.Context(),
		s.db,
		s.k8sClient,
		ns,
		agentName,
		workflowName,
		runName,
		nodeName,
		req,
		message,
	)
	if err != nil {
		var phaseErr *workflow.RunPhaseConflictError
		var nodePhaseErr *workflow.NodePhaseConflictError
		switch {
		case errors.Is(err, workflow.ErrWorkflowNotFound):
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusNotFound,
				"not_found",
				"workflow not found",
				err,
			))
		case errors.Is(err, workflow.ErrWorkflowRunNodeNotFound):
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusNotFound,
				"not_found",
				"workflow run node not found",
				err,
			))
		case errors.Is(err, workflow.ErrWorkflowRunTerminal):
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusConflict,
				"conflict",
				"workflow run already has a terminal status",
				err,
			))
		case errors.As(err, &phaseErr):
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusConflict,
				"conflict",
				err.Error(),
				err,
			))
		case errors.As(err, &nodePhaseErr):
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusConflict,
				"conflict",
				err.Error(),
				err,
			))
		default:
			apiutil.WriteError(w, r, mapKubeHTTPError("patch workflow run node status", err))
		}
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// InvokeWorkflowWebhook handles POST /api/workflow/{agentName}/{workflowName}/webhook.
func (s *Service) InvokeWorkflowWebhook(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, params gatewayapi.InvokeWorkflowWebhookParams) {
	var req gatewayapi.InvokeWorkflowWebhookJSONRequestBody
	if !decodeJSONBody(w, r, &req, true) {
		return
	}

	auth, ok := requestAuthState(r.Context())
	if !ok || strings.TrimSpace(auth.apiKeyID) == "" {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusUnauthorized,
			"unauthorized",
			"missing or invalid credentials",
			errBadRequest,
		))
		return
	}

	var key string
	if params.IdempotencyKey != nil {
		key = auth.apiKeyID + "\n" + *params.IdempotencyKey
	}
	s.startDirectRun(w, r, agtName, workflowName, &req, params.TimeoutSeconds, auth.apiKeyID, key)
}

// StartWorkflowRun handles POST /api/workflow/{agentName}/{workflowName}/run.
func (s *Service) StartWorkflowRun(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, params gatewayapi.StartWorkflowRunParams) {
	var req gatewayapi.StartWorkflowRunRequest
	if !decodeJSONBody(w, r, &req, false) {
		return
	}
	auth, _ := requestAuthState(r.Context())
	s.startDirectRun(w, r, agtName, workflowName, req.Inputs, req.TimeoutSeconds, "", auth.actorID+"\n"+params.IdempotencyKey)
}

func (s *Service) startDirectRun(w http.ResponseWriter, r *http.Request, agentName string, workflowName string, inputs *gatewayapi.JSONValue, timeout *int32, apiKeyID string, key string) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}

	timeoutSeconds := defaultRunTimeoutSeconds
	if timeout != nil {
		timeoutSeconds = *timeout
	}

	agentName = strings.TrimSpace(agentName)
	workflowName = strings.TrimSpace(workflowName)
	fields := workflow.ValidateLookupRequest(agentName, workflowName)
	if timeoutSeconds < 1 || timeoutSeconds > 604800 {
		fields = append(
			fields,
			gatewayapi.FieldError{
				Field:   "timeout_seconds",
				Message: "must be between 1 and 604800",
			},
		)
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"request validation failed",
			errBadRequest,
			fields...,
		))
		return
	}

	rawInputs, err := json.Marshal(inputs)
	if err != nil {
		apiutil.WriteInternalError(w, r, fmt.Errorf("marshal workflow run inputs: %w", err))
		return
	}

	fields, err = workflow.ValidateRunInputs(
		r.Context(),
		s.db,
		ns,
		agentName,
		workflowName,
		rawInputs,
	)
	if err != nil {
		if errors.Is(err, workflow.ErrWorkflowNotFound) {
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusNotFound,
				"not_found",
				"workflow not found",
				err,
			))
			return
		}
		apiutil.WriteInternalError(w, r, err)
		return
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"request validation failed",
			errBadRequest,
			fields...,
		))
		return
	}

	stages, err := workflow.SavedStages(r.Context(), s.db, ns, agentName)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	resp, err := workflow.CreateDirectRun(
		r.Context(),
		s.k8sClient,
		ns,
		agentName,
		workflowName,
		rawInputs,
		timeoutSeconds,
		apiKeyID,
		key,
		stages,
	)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("start workflow run", err))
		return
	}

	apiutil.WriteJSON(w, http.StatusAccepted, resp)
}

// ListWorkflowWebhookTriggers handles GET /api/workflow/{agentName}/webhook.
func (s *Service) ListWorkflowWebhookTriggers(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath, params gatewayapi.ListWorkflowWebhookTriggersParams) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}

	agentName := strings.TrimSpace(agtName)
	fields := workflow.ValidateListRequest(agentName)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"request validation failed",
			errBadRequest,
			fields...,
		))
		return
	}

	limit := 50
	if params.Limit != nil {
		limit = int(*params.Limit)
	}
	if limit < 1 || limit > 200 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"limit must be between 1 and 200",
			errBadRequest,
		))
		return
	}

	offset, ok := decodeOffsetPageToken(w, r, params.PageToken)
	if !ok {
		return
	}

	var workflowName string
	if params.WorkflowName != nil {
		workflowName = strings.TrimSpace(*params.WorkflowName)
	}
	items, nextOffset, err := workflow.ListWebhookTriggers(
		r.Context(),
		s.k8sClient,
		ns,
		agentName,
		workflowName,
		limit,
		offset,
	)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("list workflow webhook triggers", err))
		return
	}

	resp := gatewayapi.ListWorkflowWebhookTriggersResponse{
		WebhookTriggers: items,
	}
	if nextOffset > 0 {
		resp.NextPageToken = encodeOffsetToken(nextOffset)
	}
	apiutil.WriteJSON(w, http.StatusOK, resp)
}

// ListWorkflowRuns handles GET /api/workflow/{agentName}/{workflowName}/run.
func (s *Service) ListWorkflowRuns(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, params gatewayapi.ListWorkflowRunsParams) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}

	agentName := strings.TrimSpace(agtName)
	workflowName = strings.TrimSpace(workflowName)
	fields := workflow.ValidateLookupRequest(agentName, workflowName)
	fields = append(fields, workflow.ValidateRunListFilters(params)...)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"request validation failed",
			errBadRequest,
			fields...,
		))
		return
	}

	limit := 50
	if params.Limit != nil {
		limit = int(*params.Limit)
	}
	if limit < 1 || limit > 200 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"limit must be between 1 and 200",
			errBadRequest,
		))
		return
	}

	offset, ok := decodeOffsetPageToken(w, r, params.PageToken)
	if !ok {
		return
	}

	destinations, err := s.workflowDestinations(r.Context(), agentName)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("list workflow destinations", err))
		return
	}
	stages, err := workflow.SavedStages(r.Context(), s.db, ns, agentName)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	items, nextOffset, err := workflow.ListRuns(
		r.Context(),
		s.k8sClient,
		ns,
		agentName,
		workflowName,
		params,
		limit,
		offset,
		destinations,
		stages,
	)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("list workflow runs", err))
		return
	}

	resp := gatewayapi.ListWorkflowRunsResponse{WorkflowRuns: items}
	if nextOffset > 0 {
		resp.NextPageToken = encodeOffsetToken(nextOffset)
	}
	apiutil.WriteJSON(w, http.StatusOK, resp)
}

// WatchWorkflowRuns handles POST /api/workflow/{agentName}/{workflowName}/run/watch.
//
//nolint:gocyclo
func (s *Service) WatchWorkflowRuns(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}

	var req gatewayapi.WatchWorkflowRunsRequest
	if r.Body != nil && !decodeJSONBody(w, r, &req, true) {
		return
	}

	agentName := strings.TrimSpace(agtName)
	workflowName = strings.TrimSpace(workflowName)
	fields := workflow.ValidateLookupRequest(agentName, workflowName)
	fields = append(fields, workflow.ValidateRunWatchNames(req.RunNames)...)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"request validation failed",
			errBadRequest,
			fields...,
		))
		return
	}

	runFilter := map[string]struct{}{}
	if req.RunNames != nil {
		for _, runName := range *req.RunNames {
			runFilter[strings.TrimSpace(runName)] = struct{}{}
		}
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusInternalServerError,
			"internal_error",
			"streaming is unavailable",
			nil,
		))
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	// The first event can be far off when there are no runs yet.
	flusher.Flush()

	prev := make(map[string]gatewayapi.WorkflowRunDetail)
	prevRaw := make(map[string]string)
	send := func(event string, items []gatewayapi.WorkflowRunDetail) bool {
		if len(items) == 0 {
			return true
		}

		raw, err := json.Marshal(gatewayapi.WatchWorkflowRunsEvent{
			WorkflowRuns: items,
		})
		if err != nil {
			apiutil.RecordRequestError(w, "internal_error", err)
			return false
		}
		if event != "" {
			if _, err := fmt.Fprintf(w, "event: %s\n", event); err != nil {
				return false
			}
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	events, cancel := s.resolver.watchWorkflowRuns()
	defer cancel()

	// Saved stages are read once per stream, and only for a run that reads
	// its saved workflow.
	var saved workflow.Stages
	sendChanged := func(runs ...*agentzv1alpha1.WorkflowRun) bool {
		items := make([]gatewayapi.WorkflowRunDetail, 0, len(runs))
		for _, run := range runs {
			if saved == nil && run.Spec.Definition == nil {
				if saved, err = workflow.SavedStages(r.Context(), s.db, ns, agentName); err != nil {
					apiutil.RecordRequestError(w, "internal_error", err)
					return false
				}
			}
			items = append(items, workflow.RunDetail(run, saved))
		}
		if err := s.resolveCanceledBy(r.Context(), items); err != nil {
			apiutil.RecordRequestError(w, "internal_error", err)
			return false
		}

		changed := make([]gatewayapi.WorkflowRunDetail, 0, len(items))
		for _, item := range items {
			raw, err := json.Marshal(item)
			if err != nil {
				apiutil.RecordRequestError(w, "internal_error", err)
				return false
			}
			if prevRaw[item.Name] == string(raw) {
				continue
			}

			prev[item.Name] = item
			prevRaw[item.Name] = string(raw)
			changed = append(changed, item)
		}

		return send("", changed)
	}

	names := slices.Collect(maps.Keys(runFilter))
	if len(runFilter) == 0 {
		destinations, err := s.workflowDestinations(r.Context(), agentName)
		if err != nil {
			return
		}
		listed, _, err := workflow.ListRuns(r.Context(), s.k8sClient, ns, agentName, workflowName, gatewayapi.ListWorkflowRunsParams{}, 200, 0, destinations, nil)
		if err != nil {
			apiutil.RecordRequestError(w, "internal_error", err)
			return
		}
		for _, item := range listed {
			names = append(names, item.Name)
		}
	}
	runs := make([]*agentzv1alpha1.WorkflowRun, 0, len(names))
	for _, name := range names {
		run, err := s.getWorkflowRun(r.Context(), ns, agentName, workflowName, name)
		if apierrors.IsNotFound(err) || errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return
		}
		runs = append(runs, run)
	}
	if !sendChanged(runs...) {
		return
	}

	// Each event carries its run, so only the caller's right to see it is
	// checked before it is sent.
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.ctx.Done():
			return
		case evt, ok := <-events:
			if !ok {
				return
			}
			run := evt.Run
			if run.Namespace != ns || run.Spec.AgentName != agentName || run.Spec.WorkflowName != workflowName {
				continue
			}
			if _, ok := runFilter[run.Name]; len(runFilter) > 0 && !ok {
				continue
			}
			item, sent := prev[run.Name]
			deleted := evt.Type == workflowRunWatchEventDeleted
			if deleted && !sent {
				continue
			}
			if err := s.authorizeRunDelivery(r.Context(), agentName, run); errors.Is(err, pgx.ErrNoRows) {
				continue
			} else if err != nil {
				return
			}
			if !deleted {
				if !sendChanged(run) {
					return
				}
				continue
			}
			delete(prev, run.Name)
			delete(prevRaw, run.Name)
			if !send("DELETE", []gatewayapi.WorkflowRunDetail{item}) {
				return
			}
		}
	}
}

// GetWorkflowRun handles GET /api/workflow/{agentName}/{workflowName}/run/{runName}.
func (s *Service) GetWorkflowRun(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}

	agentName := strings.TrimSpace(agtName)
	workflowName = strings.TrimSpace(workflowName)
	runName = strings.TrimSpace(runName)
	run, bindingErr := s.getWorkflowRun(r.Context(), ns, agentName, workflowName, runName)
	if bindingErr != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow run", bindingErr))
		return
	}

	fields := workflow.ValidateLookupRequest(agentName, workflowName)
	fields = append(fields, workflow.ValidateRunName(runName)...)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"request validation failed",
			errBadRequest,
			fields...,
		))
		return
	}

	stages, err := workflow.RunStages(r.Context(), s.db, run)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	details := []gatewayapi.WorkflowRunDetail{workflow.RunDetail(run, stages)}
	if err := s.resolveCanceledBy(r.Context(), details); err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, details[0])
}

// GetWorkflowRunDefinition handles GET /api/workflow/{agentName}/{workflowName}/run/{runName}/definition.
func (s *Service) GetWorkflowRunDefinition(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	agentName, workflowName, runName = strings.TrimSpace(agentName), strings.TrimSpace(workflowName), strings.TrimSpace(runName)
	if fields := append(workflow.ValidateLookupRequest(agentName, workflowName), workflow.ValidateRunName(runName)...); len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadRequest, "invalid_request", "request validation failed", errBadRequest, fields...))
		return
	}
	run, err := s.getWorkflowRun(r.Context(), ns, agentName, workflowName, runName)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow run", err))
		return
	}
	definition, err := workflow.RunDefinition(r.Context(), s.db, run)
	if err != nil {
		apiutil.WriteError(w, r, workflow.MapGetError(err))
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
func (s *Service) DeleteWorkflowRun(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}

	agentName := strings.TrimSpace(agtName)
	workflowName = strings.TrimSpace(workflowName)
	runName = strings.TrimSpace(runName)
	_, bindingErr := s.getWorkflowRun(r.Context(), ns, agentName, workflowName, runName)
	if bindingErr != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow run", bindingErr))
		return
	}

	fields := workflow.ValidateLookupRequest(agentName, workflowName)
	fields = append(fields, workflow.ValidateRunName(runName)...)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"request validation failed",
			errBadRequest,
			fields...,
		))
		return
	}

	err = workflow.DeleteRun(
		r.Context(),
		s.k8sClient,
		ns,
		agentName,
		workflowName,
		runName,
	)
	if err != nil {
		if errors.Is(err, workflow.ErrWorkflowRunScopeMismatch) {
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusNotFound,
				"not_found",
				"workflow run not found",
				apierrors.NewNotFound(
					agentzv1alpha1.Resource("workflowrun"),
					runName,
				),
			))
			return
		}
		apiutil.WriteError(w, r, mapKubeHTTPError("delete workflow run", err))
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// CancelWorkflowRun handles POST /api/workflow/{agentName}/{workflowName}/run/{runName}/cancel.
func (s *Service) CancelWorkflowRun(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, runName gatewayapi.WorkflowRunName) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	if _, err := s.getWorkflowRun(r.Context(), ns, agentName, workflowName, runName); err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow run", err))
		return
	}
	if _, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	message := "Canceled"
	var userID string
	if auth, ok := requestAuthState(r.Context()); ok {
		if auth.actorName != "" {
			message += " by " + auth.actorName
		}
		if auth.actorType == requestActorUser {
			userID = auth.actorID
		}
	}
	err = workflow.CancelRun(r.Context(), s.k8sClient, ns, runName, userID, message)
	if errors.Is(err, workflow.ErrWorkflowRunTerminal) {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "conflict", "workflow run already finished", err))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("cancel workflow run", err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) getWorkflowRun(ctx context.Context, namespace, agent, workflowName, name string) (*agentzv1alpha1.WorkflowRun, error) {
	run := &agentzv1alpha1.WorkflowRun{}
	err := s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Namespace: namespace, Name: name}, run)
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
	if run.Spec.Delivery == nil {
		return nil
	}
	access, apiErr := s.resolveAgentAccess(ctx, agent, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return apiErr
	}
	return s.authorizeWorkflowDelivery(ctx, access, agent, run.Spec.Delivery)
}

// DeliverWorkflowSession hands the root a reference to canonical OpenCode execution history.
func (s *Service) DeliverWorkflowSession(w http.ResponseWriter, r *http.Request, agent, workflowName, name string) {
	namespace, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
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
		err := s.k8sClient.Get(ctx, key, schedule)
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
	if !run.Status.Phase.Terminal() {
		return nil
	}
	aborted := apimeta.FindStatusCondition(run.Status.Conditions, agentzv1alpha1.WorkflowRunConditionSessionAborted)
	if aborted != nil && aborted.Status != metav1.ConditionTrue {
		return nil
	}
	if run.Status.SessionID != "" {
		client, err := s.agentClient(ctx, access.namespace, run.Spec.AgentName, s.outboundHTTP)
		if err != nil {
			return err
		}
		// Results are delivered once the background work the run started
		// has reported back too.
		settled, err := inputworkflow.SessionSettled(ctx, client, s.k8sClient, run.Namespace, run.Spec.AgentName, run.Status.SessionID)
		if err != nil || !settled {
			return err
		}
	}
	var text strings.Builder
	err = gatewayPrompts.ExecuteTemplate(&text, "workflow-result.tmpl", run)
	if err != nil {
		return fmt.Errorf("render workflow result: %w", err)
	}
	content, err := json.Marshal(gatewayapi.ChatInputContent{
		Text:        text.String(),
		Attachments: []gatewayapi.ChatAttachment{},
	})
	if err != nil {
		return err
	}
	return s.queries.GatewayEnqueueWorkflowSession(ctx, gatewaydb.GatewayEnqueueWorkflowSessionParams{
		WorkspaceID:     access.workspaceID,
		AgentName:       run.Spec.AgentName,
		SessionID:       run.Spec.Delivery.SessionID,
		Generation:      run.Spec.Delivery.Generation,
		RunUid:          pgtype.Text{String: string(run.UID), Valid: true},
		Content:         content,
		WorkflowName:    run.Spec.WorkflowName,
		WorkflowRunName: run.Name,
	})
}
