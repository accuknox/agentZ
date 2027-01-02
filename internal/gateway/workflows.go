package gateway

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowstore "github.com/accuknox/agentz/internal/gateway/workflow"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
	"github.com/accuknox/agentz/internal/workflow"
)

// GetWorkflow handles GET /api/workflow/{agentName}/{workflowName}.
func (s *Service) GetWorkflow(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	fields := workflowstore.ValidateLookupRequest(agtName, workflowName)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.BadRequest("request validation failed", nil, fields...))
		return
	}

	var view gatewayapi.Workflow
	var apiErr *apiutil.APIError
	auth, _ := requestAuthState(r.Context())
	revision := r.Header.Get(workflow.RevisionHeader)
	switch {
	case revision != "" && auth.actorType == requestActorSystem && auth.actorID == "":
		view, apiErr = s.workflowRevision(r.Context(), ns, agtName, workflowName, revision)
	default:
		view, apiErr = s.publishedWorkflow(r.Context(), ns, agtName, workflowName)
	}
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

// CreateWorkflow handles POST /api/workflow/{agentName}.
func (s *Service) CreateWorkflow(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath, params gatewayapi.CreateWorkflowParams) {
	_, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	var req gatewayapi.CreateWorkflowRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	req.WorkflowName = strings.TrimSpace(req.WorkflowName)
	req.Title = strings.TrimSpace(req.Title)
	req.Summary = strings.TrimSpace(req.Summary)
	if req.Inputs != nil {
		for name, input := range *req.Inputs {
			if input.Description != nil {
				trimmed := strings.TrimSpace(*input.Description)
				input.Description = &trimmed
			}
			if input.Pattern != nil {
				trimmed := strings.TrimSpace(*input.Pattern)
				input.Pattern = &trimmed
			}
			(*req.Inputs)[name] = input
		}
	}
	if req.ArbitraryJson != nil && req.ArbitraryJson.Description != nil {
		trimmed := strings.TrimSpace(*req.ArbitraryJson.Description)
		req.ArbitraryJson.Description = &trimmed
	}

	for nodeIndex := range req.Nodes {
		node := &req.Nodes[nodeIndex]
		node.Name = strings.TrimSpace(node.Name)
		node.Instructions = strings.TrimSpace(node.Instructions)
		node.Goal = strings.TrimSpace(node.Goal)
		node.DoneCriteria = strings.TrimSpace(node.DoneCriteria)

		if node.PreferredTools != nil {
			for toolIndex, toolName := range *node.PreferredTools {
				(*node.PreferredTools)[toolIndex] = strings.TrimSpace(toolName)
			}
		}
		if node.PreferredSkills != nil {
			for skillIndex, skillName := range *node.PreferredSkills {
				(*node.PreferredSkills)[skillIndex] = strings.TrimSpace(skillName)
			}
		}
	}

	for edgeIndex := range req.Edges {
		edge := &req.Edges[edgeIndex]
		edge.Source = strings.TrimSpace(edge.Source)
		edge.Target = strings.TrimSpace(edge.Target)
		edge.BranchLabel = strings.TrimSpace(edge.BranchLabel)
		edge.ConditionSummary = strings.TrimSpace(edge.ConditionSummary)
	}

	fields, err := workflowstore.ValidateCreateRequest(agtName, req)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.BadRequest("request validation failed", nil, fields...))
		return
	}

	access, _ := placedAccess(r.Context())
	view, apiErr := s.publishWorkflow(r.Context(), access, agtName, req, params.IdempotencyKey)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusCreated, view)
}

// DeleteWorkflows handles DELETE /api/workflow/{agentName}.
func (s *Service) DeleteWorkflows(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath, params gatewayapi.DeleteWorkflowsParams) {
	_, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	var req gatewayapi.DeleteWorkflowsRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	for i := range req.WorkflowNames {
		req.WorkflowNames[i] = strings.TrimSpace(req.WorkflowNames[i])
	}

	fields := workflowstore.ValidateDeleteRequest(agtName, req.WorkflowNames)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.BadRequest("request validation failed", nil, fields...))
		return
	}

	access, _ := placedAccess(r.Context())
	complete, apiErr := s.deleteWorkflows(r.Context(), access, agtName, req.WorkflowNames, params.IdempotencyKey)
	writeStopped(w, r, complete, apiErr)
}

var _ gatewayapi.ServerInterface = (*Service)(nil)

// writeStopped answers a cancellation or deletion, which is accepted before its
// cluster confirms it.
func writeStopped(w http.ResponseWriter, r *http.Request, complete bool, apiErr *apiutil.APIError) {
	switch {
	case apiErr != nil:
		apiutil.WriteError(w, r, apiErr)
	case complete:
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusAccepted)
	}
}

// ListWorkflowSummaries handles GET /api/workflow/{agentName}.
func (s *Service) ListWorkflowSummaries(w http.ResponseWriter, r *http.Request, agtName gatewayapi.AgentNamePath) {
	ns, err := tenantNamespace(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	fields := workflowstore.ValidateListRequest(agtName)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.BadRequest("request validation failed", nil, fields...))
		return
	}

	workflows, err := s.listWorkflows(r.Context(), ns, []string{agtName})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	summaries := make([]gatewayapi.WorkflowSummary, len(workflows))
	for i, workflow := range workflows {
		summaries[i] = workflow.Workflow
	}
	apiutil.WriteJSON(w, http.StatusOK, summaries)
}

// ListWorkspaceWorkflows handles GET /api/workflow.
func (s *Service) ListWorkspaceWorkflows(w http.ResponseWriter, r *http.Request, params gatewayapi.ListWorkspaceWorkflowsParams) {
	access, apiErr := s.resolveAgentAccess(r.Context(), "", authorization.OperationListAgents)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	capabilities, err := s.agentCapabilityProjections(r.Context(), access, "")
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	var selected []string
	if params.AgentName != nil {
		selected = []string{*params.AgentName}
	}
	agentNames := usableAgentNames(selected, capabilities)
	workflows, err := s.listWorkflows(r.Context(), access.namespace, agentNames)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	rows, err := s.db.queries.GatewayWorkflowDestinations(r.Context(), gatewaydb.GatewayWorkflowDestinationsParams{
		WorkspaceID: access.workspaceID,
		AgentNames:  agentNames,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	destinations := make(map[string]map[string]int64, len(agentNames))
	for _, name := range agentNames {
		destinations[name] = map[string]int64{}
	}
	for _, row := range rows {
		destinations[row.AgentName][row.SessionID] = row.Generation
	}
	var runs map[workflowstore.Key]gatewayapi.WorkflowRunSummary
	var nextRuns map[workflowstore.Key]*time.Time
	switch {
	case access.installationID != "":
		runs, err = s.latestPlacedRuns(r.Context(), access, agentNames)
		if err == nil {
			nextRuns, err = s.nextPlacedRuns(r.Context(), access, destinations)
		}
	default:
		runs, err = workflowstore.LatestRuns(r.Context(), s.kube.client, access.namespace, destinations)
		if err == nil {
			nextRuns, err = workflowstore.NextRuns(r.Context(), s.kube.client, access.namespace, destinations)
		}
	}
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("list workflows", err))
		return
	}
	for i := range workflows {
		key := workflowstore.Key{
			AgentName:    workflows[i].AgentName,
			WorkflowName: workflows[i].Workflow.WorkflowName,
		}
		if run, ok := runs[key]; ok {
			workflows[i].LastRun = &run
		}
		workflows[i].NextRunAt = nextRuns[key]
	}
	apiutil.WriteJSON(w, http.StatusOK, workflows)
}

// SetWorkflowLock changes workflow protection only for a live browser user with agent Use access.
func (s *Service) SetWorkflowLock(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, workflowName gatewayapi.WorkflowName) {
	auth, ok := requestAuthState(r.Context())
	browserUser := ok && auth.actorType == requestActorUser && auth.claims != nil && auth.claims.BrowserSessionID != ""
	if !browserUser {
		denied := errors.New("workflow locks can only be changed by a user in the Workflows page")
		apiutil.WriteError(w, r, resourceForbidden(denied))
		return
	}
	expiry, err := s.db.queries.GatewayGetBrowserSessionExpiry(r.Context(), gatewaydb.GatewayGetBrowserSessionExpiryParams{
		ID:     auth.claims.BrowserSessionID,
		UserID: auth.claims.UserID,
	})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !expiry.After(time.Now()) {
		apiutil.WriteError(w, r, apiutil.Unauthorized("browser session has expired", err))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.SetWorkflowLockRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	fields := workflowstore.ValidateLookupRequest(agentName, workflowName)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.BadRequest("request validation failed", nil, fields...))
		return
	}
	tx, err := s.db.workflows.Begin(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	defer tx.Rollback(r.Context())
	state, err := workflowstore.LockDefinition(r.Context(), tx, access.namespace, agentName, workflowName)
	if err != nil {
		apiutil.WriteError(w, r, workflowstore.MapMutationError(err))
		return
	}
	if state.Version != req.ExpectedVersion {
		message := "workflow lock changed. Review its current state and try again"
		apiErr := apiutil.NewError(http.StatusConflict, "workflow_lock_conflict", message, nil)
		apiErr.CurrentWorkflowLock = &state
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if state.Locked == req.Locked {
		apiutil.WriteJSON(w, http.StatusOK, state)
		return
	}
	actors, err := s.resourceActors(r.Context(), access.userID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	actor := actors[access.userID]
	now := time.Now().UTC()
	before := "unlocked"
	after := "locked"
	if !req.Locked {
		before, after = after, before
	}
	state = gatewayapi.WorkflowLock{
		Locked:    req.Locked,
		Version:   state.Version + 1,
		ChangedAt: &now,
		Actor:     &actor,
	}
	err = workflowdb.New(tx).WorkflowSetLock(r.Context(), workflowdb.WorkflowSetLockParams{
		TenantNamespace: access.namespace,
		AgentName:       agentName,
		WorkflowName:    workflowName,
		LockState:       state,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	event := gatewaydb.GatewayCreateEventTrailEventParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    pgtype.Text{String: access.workspaceID, Valid: true},
		ActorType:      gatewaydb.EventTrailActorUser,
		ActorID:        pgtype.Text{String: access.userID, Valid: true},
		TargetType:     gatewaydb.EventTrailTargetWorkflow,
		TargetID:       agentName + "/" + workflowName,
		Category:       "workflow",
		Action:         "workflow." + after,
		Result:         gatewaydb.EventTrailResultSucceeded,
	}
	previous := []gatewayapi.EventTrailField{{Field: gatewayapi.EventTrailFieldState, Value: before}}
	changed := []gatewayapi.EventTrailField{{Field: gatewayapi.EventTrailFieldState, Value: after}}
	err = recordChange(r.Context(), gatewaydb.New(tx), event, previous, changed)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, state)
}
