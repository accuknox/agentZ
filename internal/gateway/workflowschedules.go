package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// CreateWorkflowSchedule handles POST /api/workflow/{agentName}/{workflowName}/schedule.
func (s *Service) CreateWorkflowSchedule(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, params gatewayapi.CreateWorkflowScheduleParams) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	var req gatewayapi.CreateWorkflowScheduleRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	fields := workflow.ValidateScheduleCreateRequest(agentName, workflowName, &req, time.Now())
	if len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}

	if req.ContextSessionId != nil {
		auth, _ := requestAuthState(r.Context())
		if auth.actorType != requestActorSystem {
			apiutil.WriteError(w, r, resourceForbidden(errors.New("tool context requires an authenticated agent")))
			return
		}
		req.Delivery = &gatewayapi.WorkflowDelivery{SessionId: *req.ContextSessionId}
	}
	if onCustomerCluster(r.Context()) {
		access, apiErr := s.scheduleAccess(r.Context(), agentName)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		view, apiErr := s.createPlacedSchedule(r.Context(), access, agentName, workflowName, req, params.IdempotencyKey)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		apiutil.WriteJSON(w, http.StatusCreated, view)
		return
	}

	tx, err := s.db.workflows.Begin(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	defer tx.Rollback(r.Context())
	_, err = workflow.LockDefinitions(r.Context(), tx, ns, agentName, []string{workflowName})
	if err != nil {
		apiutil.WriteError(w, r, workflow.MapMutationError(err))
		return
	}

	fields, err = workflow.ValidateScheduleInputs(r.Context(), tx, ns, agentName, workflowName, req.Inputs)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}
	delivery, release, bindingErr := s.workflowDelivery(r.Context(), agentName, req.Delivery)
	if bindingErr != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("bind conversation", bindingErr))
		return
	}
	defer release()
	resp, err := workflow.CreateSchedule(r.Context(), s.kube.client, ns, agentName, workflowName, req, delivery)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("create workflow schedule", err))
		return
	}

	apiutil.WriteJSON(w, http.StatusCreated, resp)
}

// ListAgentWorkflowSchedules handles GET /api/workflow/{agentName}/schedule.
func (s *Service) ListAgentWorkflowSchedules(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListAgentWorkflowSchedulesParams) {
	fields := workflow.ValidateAgentScheduleList(agentName)
	s.listWorkflowSchedules(w, r, agentName, "", fields, gatewayapi.ListWorkflowSchedulesParams{
		Limit:     params.Limit,
		PageToken: params.PageToken,
		SortBy:    (*gatewayapi.ListWorkflowSchedulesParamsSortBy)(params.SortBy),
		SortOrder: (*gatewayapi.ListWorkflowSchedulesParamsSortOrder)(params.SortOrder),
	})
}

// ListWorkflowSchedules handles GET /api/workflow/{agentName}/{workflowName}/schedule.
func (s *Service) ListWorkflowSchedules(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, params gatewayapi.ListWorkflowSchedulesParams) {
	fields := workflow.ValidateScheduleList(agentName, workflowName)
	s.listWorkflowSchedules(w, r, agentName, workflowName, fields, params)
}

// listWorkflowSchedules lists an agent's schedules, or one workflow's when
// workflowName is set.
func (s *Service) listWorkflowSchedules(w http.ResponseWriter, r *http.Request, agentName, workflowName string, fields []gatewayapi.FieldError, params gatewayapi.ListWorkflowSchedulesParams) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}
	limit := pageLimit(params.Limit)
	offset, apiErr := decodeOffsetPageToken(params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	sortBy := gatewayapi.WorkflowScheduleSortByQueryWorkflowScheduleSortName
	if params.SortBy != nil {
		sortBy = gatewayapi.WorkflowScheduleSortByQuery(*params.SortBy)
	}
	sortOrder := gatewayapi.SortOrderQueryAsc
	if params.SortOrder != nil {
		sortOrder = gatewayapi.SortOrderQuery(*params.SortOrder)
	}

	var items []gatewayapi.WorkflowSchedule
	var nextOffset int
	switch {
	case s.worker != nil:
		items, err = s.localSchedules(r.Context(), ns, agentName, workflowName)
		items, nextOffset = workflow.PageSchedules(items, sortBy, sortOrder, limit, offset)
	case onCustomerCluster(r.Context()):
		items, err = s.placedScheduleViews(r.Context(), agentName, workflowName)
		items, nextOffset = workflow.PageSchedules(items, sortBy, sortOrder, limit, offset)
	default:
		var destinations map[string]int64
		destinations, err = s.workflowDestinations(r.Context(), agentName)
		if err != nil {
			break
		}
		items, nextOffset, err = workflow.ListSchedules(
			r.Context(), s.kube.client, ns, agentName, workflowName, sortBy, sortOrder, limit, offset, destinations,
		)
	}
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("list workflow schedules", err))
		return
	}

	resp := gatewayapi.ListWorkflowSchedulesResponse{WorkflowSchedules: items}
	if nextOffset > 0 {
		resp.NextPageToken = encodeOffsetToken(nextOffset)
	}
	apiutil.WriteJSON(w, http.StatusOK, resp)
}

// localSchedules lists an agent's schedules on the cluster this process serves.
func (s *Service) localSchedules(ctx context.Context, ns, agentName, workflowName string) ([]gatewayapi.WorkflowSchedule, error) {
	list := &agentzv1alpha1.WorkflowScheduleList{}
	if err := s.kube.client.List(ctx, list, ctrlclient.InNamespace(ns)); err != nil {
		return nil, fmt.Errorf("list workflow schedules: %w", err)
	}
	views := make([]gatewayapi.WorkflowSchedule, 0, len(list.Items))
	for i := range list.Items {
		schedule := &list.Items[i]
		otherWorkflow := workflowName != "" && schedule.Spec.WorkflowName != workflowName
		if !configuration.Live(schedule) || schedule.Spec.AgentName != agentName || otherWorkflow {
			continue
		}
		view, err := workflow.ScheduleView(schedule)
		if err != nil {
			return nil, err
		}
		view.Revision = new(configuration.Revision(schedule))
		views = append(views, view)
	}
	return views, nil
}

func (s *Service) placedScheduleViews(ctx context.Context, agentName, workflowName string) ([]gatewayapi.WorkflowSchedule, error) {
	access, apiErr := s.scheduleAccess(ctx, agentName)
	if apiErr != nil {
		return nil, apiErr
	}
	destinations, err := s.workflowDestinations(ctx, agentName)
	if err != nil {
		return nil, err
	}
	schedules, err := s.placedSchedules(ctx, access, agentName)
	if err != nil {
		return nil, err
	}
	views := make([]gatewayapi.WorkflowSchedule, 0, len(schedules))
	for _, item := range schedules {
		hidden := !workflow.Delivered(item.object().Spec.Delivery, destinations)
		if hidden || workflowName != "" && item.row.WorkflowName != workflowName {
			continue
		}
		view, err := item.view()
		if err != nil {
			return nil, err
		}
		views = append(views, view)
	}
	return views, nil
}

// DeleteWorkflowSchedule handles DELETE /api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}.
func (s *Service) DeleteWorkflowSchedule(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, scheduleName gatewayapi.WorkflowScheduleName) {
	if onCustomerCluster(r.Context()) {
		s.deletePlacedSchedule(w, r, agentName, workflowName, scheduleName)
		return
	}
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	tx, err := s.db.workflows.Begin(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	defer tx.Rollback(r.Context())
	_, err = workflow.LockDefinitions(r.Context(), tx, ns, agentName, []string{workflowName})
	if err != nil {
		apiutil.WriteError(w, r, workflow.MapMutationError(err))
		return
	}

	err = s.authorizeWorkflowSchedule(r.Context(), ns, agentName, workflowName, scheduleName)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow schedule", err))
		return
	}

	fields := workflow.ValidateScheduleLookup(agentName, workflowName, scheduleName)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}

	err = workflow.DeleteSchedule(r.Context(), s.kube.client, ns, agentName, workflowName, scheduleName)
	if err != nil {
		if errors.Is(err, workflow.ErrScheduleAgentMismatch) {
			apiutil.WriteError(w, r, apiutil.NotFound(
				"delete workflow schedule not found",
				apierrors.NewNotFound(agentzv1alpha1.Resource("workflowschedule"), scheduleName),
			))
			return
		}
		apiutil.WriteError(w, r, mapKubeHTTPError("delete workflow schedule", err))
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) deletePlacedSchedule(w http.ResponseWriter, r *http.Request, agentName, workflowName, name string) {
	access, apiErr := s.scheduleAccess(r.Context(), agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	current, apiErr := s.placedSchedule(r.Context(), access, agentName, workflowName, name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	applied, apiErr := s.restrictSchedule(r.Context(), access, name, current.row.ID.String(), restrictionDelete)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if applied {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (s *Service) updatePlacedSchedule(w http.ResponseWriter, r *http.Request, agentName, workflowName, name string, req gatewayapi.UpdateWorkflowScheduleRequest, params gatewayapi.UpdateWorkflowScheduleParams) {
	ctx := r.Context()
	access, apiErr := s.scheduleAccess(ctx, agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	current, apiErr := s.placedSchedule(ctx, access, agentName, workflowName, name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	// A pause takes effect whatever else changed, so it needs no connection.
	pause := req.Suspend != nil && *req.Suspend
	if pause && req == (gatewayapi.UpdateWorkflowScheduleRequest{Suspend: req.Suspend}) {
		if current.change == "create" {
			apiutil.WriteError(w, r, scheduleCreating())
			return
		}
		_, apiErr := s.restrictSchedule(ctx, access, name, current.row.ID.String(), restrictionPause)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		current, apiErr = s.placedSchedule(ctx, access, agentName, workflowName, name)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		view, err := current.view()
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		apiutil.WriteJSON(w, http.StatusOK, view)
		return
	}
	edit := scheduleEdit{
		agent:       agentName,
		workflow:    workflowName,
		name:        name,
		settings:    req,
		delivery:    req.Delivery,
		key:         params.IdempotencyKey,
		checkInputs: req.Inputs != nil,
	}
	switch {
	case params.IfMatch != nil:
		edit.revision = *params.IfMatch
	case current.live != nil:
		edit.revision = configuration.Revision(current.live)
	}
	if params.IdempotencyKey != nil && params.IfMatch == nil {
		attempted, err := s.attemptedRevision(ctx, *params.IdempotencyKey)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		edit.revision = cmp.Or(attempted, edit.revision)
	}
	view, apiErr := s.savePlacedSchedule(ctx, access, edit)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

// UpdateWorkflowSchedule handles PUT /api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}.
// It changes only the fields the request gives.
func (s *Service) UpdateWorkflowSchedule(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, scheduleName gatewayapi.WorkflowScheduleName, params gatewayapi.UpdateWorkflowScheduleParams) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	var req gatewayapi.UpdateWorkflowScheduleRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	fields := workflow.ValidateScheduleUpdateRequest(agentName, workflowName, scheduleName, &req, time.Now())
	if len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}
	if onCustomerCluster(r.Context()) {
		s.updatePlacedSchedule(w, r, agentName, workflowName, scheduleName, req, params)
		return
	}

	err = s.authorizeWorkflowSchedule(r.Context(), ns, agentName, workflowName, scheduleName)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow schedule", err))
		return
	}

	tx, err := s.db.workflows.Begin(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	defer tx.Rollback(r.Context())
	_, err = workflow.LockDefinitions(r.Context(), tx, ns, agentName, []string{workflowName})
	if err != nil {
		apiutil.WriteError(w, r, workflow.MapMutationError(err))
		return
	}

	if req.Inputs != nil {
		fields, err = workflow.ValidateScheduleInputs(r.Context(), tx, ns, agentName, workflowName, req.Inputs)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if len(fields) > 0 {
			apiutil.WriteError(w, r, invalidRequest(fields...))
			return
		}
	}

	delivery, release, bindingErr := s.workflowDelivery(r.Context(), agentName, req.Delivery)
	if bindingErr != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("bind conversation", bindingErr))
		return
	}
	defer release()
	resp, err := workflow.UpdateSchedule(r.Context(), s.kube.client, ns, agentName, workflowName, scheduleName, req, delivery)
	if err != nil {
		if errors.Is(err, workflow.ErrScheduleAgentMismatch) {
			apiutil.WriteError(w, r, apiutil.NotFound(
				"update workflow schedule not found",
				apierrors.NewNotFound(agentzv1alpha1.Resource("workflowschedule"), scheduleName),
			))
			return
		}
		if errors.Is(err, inputworkflow.ErrRunAtPassed) {
			apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{Field: "run_at", Message: err.Error()}))
			return
		}
		apiutil.WriteError(w, r, mapKubeHTTPError("update workflow schedule", err))
		return
	}

	apiutil.WriteJSON(w, http.StatusOK, resp)
}

func (s *Service) runPlacedSchedule(w http.ResponseWriter, r *http.Request, agentName, workflowName, name, key string) {
	access, apiErr := s.scheduleAccess(r.Context(), agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	current, apiErr := s.placedSchedule(r.Context(), access, agentName, workflowName, name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	switch {
	case current.row.Restriction == restrictionDelete:
		apiutil.WriteError(w, r, apiutil.Conflict("This schedule is being deleted", errBadRequest))
		return
	case current.change == "create":
		apiutil.WriteError(w, r, scheduleCreating())
		return
	}
	run, apiErr := s.startPlacedRun(r.Context(), access, agentName, &pb.StartRunRequest{
		WorkflowName: workflowName,
		RequestKey:   cmp.Or(key, uuid.NewString()),
		ScheduleName: name,
		ScheduleUid:  current.row.KubernetesUid,
	}, key != "")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusAccepted, run)
}

// scheduledRunKey scopes a caller's key to that caller. It is empty without one.
func scheduledRunKey(ctx context.Context, params gatewayapi.CreateWorkflowRunParams) string {
	if params.IdempotencyKey == nil {
		return ""
	}
	auth, _ := requestAuthState(ctx)
	return auth.actorID + "\n" + *params.IdempotencyKey
}

// CreateWorkflowRun handles POST /api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}/run.
func (s *Service) CreateWorkflowRun(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName, scheduleName gatewayapi.WorkflowScheduleName, params gatewayapi.CreateWorkflowRunParams) {
	key := scheduledRunKey(r.Context(), params)
	if onCustomerCluster(r.Context()) {
		s.runPlacedSchedule(w, r, agentName, workflowName, scheduleName, key)
		return
	}
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	err = s.authorizeWorkflowSchedule(r.Context(), ns, agentName, workflowName, scheduleName)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get workflow schedule", err))
		return
	}

	fields := workflow.ValidateScheduleLookup(agentName, workflowName, scheduleName)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}

	resp, err := workflow.CreateScheduledRun(r.Context(), s.kube.client, ns, agentName, workflowName, scheduleName, key)
	if err != nil {
		if errors.Is(err, workflow.ErrWorkflowRunScopeMismatch) {
			apiutil.WriteError(w, r, apiutil.NotFound(
				"create workflow run not found",
				apierrors.NewNotFound(agentzv1alpha1.Resource("workflowschedule"), scheduleName),
			))
			return
		}
		apiutil.WriteError(w, r, mapKubeHTTPError("create workflow run", err))
		return
	}

	apiutil.WriteJSON(w, http.StatusAccepted, resp)
}

func (s *Service) workflowDelivery(ctx context.Context, agent string, input *gatewayapi.WorkflowDelivery) (*agentzv1alpha1.WorkflowDelivery, func(), error) {
	if input == nil {
		return nil, func() {}, nil
	}
	access, apiErr := s.resolveAgentAccess(ctx, agent, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return nil, nil, apiErr
	}
	release, err := s.lockChatInputs(ctx, access.workspaceID, agent, input.SessionId, "")
	if err != nil {
		return nil, nil, err
	}
	if access.installationID != "" {
		target, err := s.placedWorkflowDelivery(ctx, access, agent, input.SessionId)
		if err != nil {
			release()
			return nil, nil, err
		}
		return target, release, nil
	}
	root, eligible, err := s.authorizeChat(ctx, access, agent, input.SessionId)
	if err != nil {
		release()
		return nil, nil, err
	}
	if !eligible {
		release()
		return nil, nil, pgx.ErrNoRows
	}
	return &agentzv1alpha1.WorkflowDelivery{
		SessionID:  root.SessionID,
		Generation: root.Generation,
	}, release, nil
}

func (s *Service) placedWorkflowDelivery(ctx context.Context, access resourceAccess, agent, session string) (*agentzv1alpha1.WorkflowDelivery, error) {
	installation, err := uuid.Parse(access.installationID)
	if err != nil {
		return nil, err
	}
	target, err := s.db.queries.GatewayLockWorkflowDestination(ctx, gatewaydb.GatewayLockWorkflowDestinationParams{
		InstallationID: installation,
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		WorkerUid:      string(access.owner.UID),
		AgentName:      agent,
		SessionID:      session,
	})
	if err != nil {
		return nil, err
	}
	return &agentzv1alpha1.WorkflowDelivery{
		ActorID:          cmp.Or(access.userID, target.OwnerUserID),
		AgentUID:         target.KubernetesUid,
		WorkspaceUID:     string(access.owner.UID),
		SessionID:        session,
		Generation:       target.Generation,
		SessionCreatedAt: target.CreatedAt.Time.UnixMicro(),
	}, nil
}

func (s *Service) authorizeWorkflowSchedule(ctx context.Context, namespace, agent, workflowName, name string) error {
	schedule := &agentzv1alpha1.WorkflowSchedule{}
	err := s.kube.client.Get(ctx, ctrlclient.ObjectKey{Namespace: namespace, Name: name}, schedule)
	if err != nil {
		return err
	}
	if schedule.Spec.AgentName != agent || schedule.Spec.WorkflowName != workflowName {
		return pgx.ErrNoRows
	}
	if schedule.Spec.Delivery == nil {
		return nil
	}
	access, apiErr := s.resolveAgentAccess(ctx, agent, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return apiErr
	}
	return s.authorizeWorkflowDelivery(ctx, access, agent, schedule.Spec.Delivery)
}
