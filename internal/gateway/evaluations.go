package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
	"github.com/accuknox/agentz/internal/link"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
)

// CreateWorkflowEvaluation compares model executions on the same workflow and input.
func (s *Service) CreateWorkflowEvaluation(w http.ResponseWriter, r *http.Request, agentName, workflowName string) {
	var input gatewayapi.WorkflowEvaluationRequest
	if apiErr := apiutil.DecodeJSONBody(r, &input, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	target, apiErr := s.evaluationTarget(r.Context(), access, agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var definition gatewayapi.Workflow
	if access.installationID != "" {
		definition, apiErr = s.placedWorkflow(r.Context(), access, agentName, workflowName)
	} else {
		var err error
		definition, err = workflow.Get(r.Context(), s.db.pool, access.namespace, agentName, workflowName)
		if err != nil {
			apiErr = workflow.MapGetError(err)
		}
	}
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var fields []gatewayapi.FieldError
	raw, err := json.Marshal(input.Inputs)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	issues, err := inputworkflow.ValidateValues(raw, definition.Inputs, definition.ArbitraryJson, "inputs")
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	for _, issue := range issues {
		fields = append(fields, gatewayapi.FieldError{Field: issue.Field, Message: issue.Message})
	}
	seen := make(map[[3]string]bool)
	for _, model := range input.Models {
		key := [3]string{model.ProviderId, model.ModelId, ""}
		if model.Variant != nil {
			key[2] = *model.Variant
		}
		if seen[key] {
			fields = append(fields, gatewayapi.FieldError{
				Field:   "models",
				Message: "Select each model configuration once",
			})
		}
		seen[key] = true
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.BadRequest("Review the highlighted fields", nil, fields...))
		return
	}
	if apiErr := target.validate(r.Context(), &definition, input.Models, input.Judge, raw); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	now := time.Now().UTC()
	result := gatewayapi.WorkflowEvaluation{
		Id:             input.Id,
		Request:        input,
		Workflow:       definition,
		State:          gatewayapi.WorkflowEvaluationStateQueued,
		CreatedAt:      now,
		UpdatedAt:      now,
		ScoringVersion: gatewayapi.TraceV1,
		Executions:     []gatewayapi.EvaluationExecution{},
	}
	incarnation := uuid.New()
	for i, model := range input.Models {
		result.Executions = append(result.Executions, gatewayapi.EvaluationExecution{
			Model:   model,
			RunName: fmt.Sprintf("eval-%s-%d", incarnation, i),
			State:   gatewayapi.EvaluationExecutionStateQueued,
		})
	}
	request, err := json.Marshal(input)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	body, err := json.Marshal(result)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	q := workflowdb.New(s.db.pool)
	_, err = q.RunEvaluationCreate(r.Context(), workflowdb.RunEvaluationCreateParams{
		ID:              input.Id,
		TenantNamespace: access.namespace,
		WorkspaceID:     access.workspaceID,
		OrganizationID:  access.organizationID,
		OwnerID:         access.userID,
		AgentName:       agentName,
		WorkflowName:    workflowName,
		Request:         request,
		Result:          body,
		KubernetesUid:   target.agent.Uid,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		previous, getErr := q.RunEvaluationGet(r.Context(), workflowdb.RunEvaluationGetParams{
			ID:              input.Id,
			TenantNamespace: access.namespace,
			AgentName:       agentName,
			WorkflowName:    workflowName,
		})
		if getErr != nil {
			apiutil.WriteError(w, r, apiutil.Conflict("Evaluation ID is already in use", nil))
			return
		}
		var original gatewayapi.WorkflowEvaluationRequest
		if err = json.Unmarshal(previous.Request, &original); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		canonical, marshalErr := json.Marshal(original)
		if marshalErr != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(marshalErr))
			return
		}
		if previous.OwnerID != access.userID || previous.AgentUid != target.agent.Uid || !bytes.Equal(canonical, request) {
			apiutil.WriteError(w, r, apiutil.Conflict("Evaluation ID belongs to different settings", nil))
			return
		}
		if err = json.Unmarshal(previous.Result, &result); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	case err != nil:
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	for i := range result.Executions {
		result.Executions[i].Transcript = nil
		result.Executions[i].Run = nil
	}
	apiutil.WriteJSON(w, http.StatusAccepted, result)
}

// ListWorkflowEvaluations lists recent comparisons without loading transcripts into the UI.
func (s *Service) ListWorkflowEvaluations(w http.ResponseWriter, r *http.Request, agentName, workflowName string) {
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	rows, err := workflowdb.New(s.db.pool).RunEvaluationList(r.Context(), workflowdb.RunEvaluationListParams{
		TenantNamespace: access.namespace,
		AgentName:       agentName,
		WorkflowName:    workflowName,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	results := make([]gatewayapi.WorkflowEvaluationSummary, 0, len(rows))
	for _, row := range rows {
		var result gatewayapi.WorkflowEvaluationSummary
		if err := json.Unmarshal(row, &result); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		results = append(results, result)
	}
	apiutil.WriteJSON(w, http.StatusOK, results)
}

// GetWorkflowEvaluation returns results, with native evidence on request.
func (s *Service) GetWorkflowEvaluation(w http.ResponseWriter, r *http.Request, agentName, workflowName string, id uuid.UUID, params gatewayapi.GetWorkflowEvaluationParams) {
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	row, err := workflowdb.New(s.db.pool).RunEvaluationView(r.Context(), workflowdb.RunEvaluationViewParams{
		ID:              id,
		TranscriptRun:   ptr.Deref(params.TranscriptRun, ""),
		TenantNamespace: access.namespace,
		AgentName:       agentName,
		WorkflowName:    workflowName,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get evaluation", err))
		return
	}
	var result gatewayapi.WorkflowEvaluation
	if err = json.Unmarshal(row.Result, &result); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	result.State = gatewayapi.WorkflowEvaluationState(row.State)
	apiutil.WriteJSON(w, http.StatusOK, result)
}

// DeleteWorkflowEvaluation hides the evaluation while its worker removes owned resources.
func (s *Service) DeleteWorkflowEvaluation(w http.ResponseWriter, r *http.Request, agentName, workflowName string, id uuid.UUID) {
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	err := workflowdb.New(s.db.pool).RunEvaluationRequestDeletion(r.Context(), workflowdb.RunEvaluationRequestDeletionParams{
		ID:              id,
		TenantNamespace: access.namespace,
		AgentName:       agentName,
		WorkflowName:    workflowName,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// UpdateWorkflowEvaluation judges retained executions with a selected model.
func (s *Service) UpdateWorkflowEvaluation(w http.ResponseWriter, r *http.Request, agentName, workflowName string, id uuid.UUID) {
	var input gatewayapi.UpdateWorkflowEvaluationJSONRequestBody
	if apiErr := apiutil.DecodeJSONBody(r, &input, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	q := workflowdb.New(s.db.pool)
	row, err := q.RunEvaluationGet(r.Context(), workflowdb.RunEvaluationGetParams{
		ID:              id,
		TenantNamespace: access.namespace,
		AgentName:       agentName,
		WorkflowName:    workflowName,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get evaluation", err))
		return
	}
	var result gatewayapi.WorkflowEvaluation
	if err = json.Unmarshal(row.Result, &result); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if row.State != string(gatewayapi.WorkflowEvaluationStateCompleted) {
		apiutil.WriteError(w, r, apiutil.Conflict("Judge again after execution finishes", nil))
		return
	}
	judge := ptr.Deref(input.Judge, result.Request.Judge)
	target, apiErr := s.evaluationTarget(r.Context(), access, agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if row.AgentUid != target.agent.Uid {
		apiutil.WriteError(w, r, apiutil.Conflict("The evaluation's agent was replaced", nil))
		return
	}
	if apiErr := target.validate(r.Context(), nil, nil, judge, nil); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	ready := false
	for i := range result.Executions {
		execution := &result.Executions[i]
		if execution.Transcript == nil {
			continue
		}
		execution.State = gatewayapi.EvaluationExecutionStateJudging
		execution.Judgment = nil
		execution.JudgeContextCompacted = nil
		execution.Score = nil
		execution.Message = nil
		ready = true
	}
	if !ready {
		missing := apiutil.NewError(http.StatusConflict, "no_evidence", "No complete transcripts are available to judge", nil)
		apiutil.WriteError(w, r, missing)
		return
	}
	result.Request.Judge = judge
	if input.JudgeInstructions != nil {
		result.Request.JudgeInstructions = input.JudgeInstructions
	}
	result.State = gatewayapi.WorkflowEvaluationStateQueued
	result.UpdatedAt = time.Now().UTC()
	result.Message = nil
	body, err := json.Marshal(result)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	affected, err := q.RunEvaluationRetryJudge(r.Context(), workflowdb.RunEvaluationRetryJudgeParams{
		ID:              id,
		TenantNamespace: access.namespace,
		AgentName:       agentName,
		WorkflowName:    workflowName,
		Result:          body,
		UpdatedAt:       row.UpdatedAt,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if affected == 0 {
		apiutil.WriteError(w, r, apiutil.Conflict("Evaluation changed. Refresh and try again.", nil))
		return
	}
	for i := range result.Executions {
		result.Executions[i].Transcript = nil
		result.Executions[i].Run = nil
	}
	apiutil.WriteJSON(w, http.StatusOK, result)
}

// evaluationStepTimeout bounds one advancement, well inside the claim's lease.
const evaluationStepTimeout = time.Minute

func (s *Service) runEvaluations(ctx context.Context, cleanup bool) {
	q := workflowdb.New(s.db.pool)
	idle := time.NewTimer(0)
	defer idle.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-idle.C:
		}
		claim, err := q.RunEvaluationClaim(ctx, workflowdb.RunEvaluationClaimParams{
			LeaseToken: uuid.NewString(),
			Cleanup:    cleanup,
		})
		if err != nil {
			if !errors.Is(err, pgx.ErrNoRows) {
				slog.ErrorContext(ctx, "claim workflow evaluation", "error", err)
			}
			idle.Reset(time.Second)
			continue
		}
		idle.Reset(0)
		job := claim.WorkflowRunEvaluation
		if job.DeleteRequested {
			step, cancel := context.WithTimeout(ctx, 2*time.Minute)
			err = s.deleteEvaluation(step, claim)
			cancel()
			if err != nil {
				slog.ErrorContext(ctx, "delete workflow evaluation", "id", job.ID, "error", err)
			}
			err = q.RunEvaluationRelease(ctx, workflowdb.RunEvaluationReleaseParams{
				ID:         job.ID,
				LeaseToken: job.LeaseToken,
			})
			if err != nil {
				slog.ErrorContext(ctx, "release evaluation cleanup", "id", job.ID, "error", err)
			}
			continue
		}
		err = s.advanceEvaluation(ctx, q, claim)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.ErrorContext(ctx, "save workflow evaluation", "id", job.ID, "error", err)
		}
	}
}

// advanceEvaluation steps a claimed evaluation once and saves it if it changed.
func (s *Service) advanceEvaluation(ctx context.Context, q *workflowdb.Queries, claim workflowdb.RunEvaluationClaimRow) error {
	job := claim.WorkflowRunEvaluation
	var result gatewayapi.WorkflowEvaluation
	if err := json.Unmarshal(job.Result, &result); err != nil {
		return err
	}
	before, err := json.Marshal(result)
	if err != nil {
		return err
	}
	step, cancel := context.WithTimeout(ctx, evaluationStepTimeout)
	cancelling := job.CancelRequested
	work, err := s.evaluationWork(step, claim)
	if err == nil {
		err = work.stepEvaluation(step, &result)
		job.CancelRequested = work.job.CancelRequested
		uids, marshalErr := json.Marshal(work.uids)
		if marshalErr != nil {
			cancel()
			return marshalErr
		}
		job.RunUids = uids
	}
	cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		slog.ErrorContext(ctx, "advance workflow evaluation", "id", job.ID, "error", err)
		result.Message = new("Could not reach the agent. Retrying...")
	}
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	if bytes.Equal(body, before) && job.CancelRequested == cancelling {
		return q.RunEvaluationRelease(ctx, workflowdb.RunEvaluationReleaseParams{
			ID:         job.ID,
			LeaseToken: job.LeaseToken,
		})
	}
	result.UpdatedAt = time.Now().UTC()
	if body, err = json.Marshal(result); err != nil {
		return err
	}
	saved, err := q.RunEvaluationSave(ctx, workflowdb.RunEvaluationSaveParams{
		ID:              job.ID,
		LeaseToken:      job.LeaseToken,
		Result:          body,
		State:           string(result.State),
		RunUids:         job.RunUids,
		CancelRequested: job.CancelRequested,
	})
	if err == nil && saved == 0 {
		return q.RunEvaluationRelease(ctx, workflowdb.RunEvaluationReleaseParams{ID: job.ID, LeaseToken: job.LeaseToken})
	}
	return err
}

func (s *evaluationWork) stepEvaluation(ctx context.Context, result *gatewayapi.WorkflowEvaluation) error {
	result.State = gatewayapi.WorkflowEvaluationStateRunning
	result.Message = nil
	job := s.job
	if job.CancelRequested {
		result.Message = new("Access was revoked. Waiting for outstanding work to stop.")
		return s.cancelEvaluation(ctx, result)
	}
	effective, err := authorization.New(s.db.queries).Resolve(ctx, authorization.Subject{
		UserID:         job.OwnerID,
		OrganizationID: job.OrganizationID,
	})
	if err != nil {
		return err
	}
	s.access.effective = effective
	allowed, err := s.agentOperationAllowed(ctx, s.access, job.AgentName, authorization.OperationUseSharedAgent)
	if err != nil {
		return err
	}
	if !allowed {
		// Commit revocation before cleanup, even when the cluster is offline.
		s.job.CancelRequested = true
		result.Message = new("Access was revoked. Waiting for outstanding work to stop.")
		return nil
	}
	judging := judgingExecutions(result)
	if err := s.advanceEvaluationRuns(ctx, result); err != nil {
		return err
	}
	// Judgments can finish before the cohort, but scores wait for all run metrics.
	scoreEvaluation(result)
	pending := slices.ContainsFunc(result.Executions, func(execution gatewayapi.EvaluationExecution) bool {
		switch execution.State {
		case gatewayapi.EvaluationExecutionStateQueued,
			gatewayapi.EvaluationExecutionStateRunning,
			gatewayapi.EvaluationExecutionStateJudging:
			return true
		}
		return false
	})
	if !pending {
		// Judge sessions outlive the step that saw their verdict. Deleting
		// one before that verdict was saved would bill a retry for it again.
		if err := s.removeJudges(ctx, judgedExecutions(result)); err != nil {
			return err
		}
		result.State = gatewayapi.WorkflowEvaluationStateCompleted
		return nil
	}
	// Save evidence before opening any judge sessions so a lost claim
	// never sends the judge a different transcript or hides it from cleanup.
	if judgingExecutions(result) > judging {
		return nil
	}
	if err := s.judgeEvaluation(ctx, result); err != nil {
		return err
	}
	// A finished judgment frees its slot for the next run right away.
	if judgingExecutions(result) < judging {
		if err := s.advanceEvaluationRuns(ctx, result); err != nil {
			return err
		}
	}
	scoreEvaluation(result)
	return nil
}

func judgingExecutions(result *gatewayapi.WorkflowEvaluation) int {
	n := 0
	for _, execution := range result.Executions {
		if execution.State == gatewayapi.EvaluationExecutionStateJudging {
			n++
		}
	}
	return n
}

// advanceEvaluationRuns holds each slot through transcript collection and judging.
// At concurrency one, later runs cannot change resources before judgment.
func (s *evaluationWork) advanceEvaluationRuns(ctx context.Context, result *gatewayapi.WorkflowEvaluation) error {
	active := 0
	for _, execution := range result.Executions {
		switch execution.State {
		case gatewayapi.EvaluationExecutionStateRunning, gatewayapi.EvaluationExecutionStateJudging:
			active++
		}
	}
	for i := range result.Executions {
		execution := &result.Executions[i]
		switch execution.State {
		case gatewayapi.EvaluationExecutionStateQueued:
			if active >= result.Request.Concurrency {
				continue
			}
			active++
		case gatewayapi.EvaluationExecutionStateRunning:
		default:
			continue
		}
		model, err := json.Marshal(execution.Model)
		if err != nil {
			return err
		}
		name := execution.RunName
		req := &pb.EvaluationCandidate{
			Agent:          s.agent,
			EvaluationId:   result.Id.String(),
			WorkflowName:   s.job.WorkflowName,
			Name:           name,
			Uid:            s.uids[name],
			ModelJson:      model,
			TimeoutSeconds: result.Request.TimeoutSeconds,
		}
		if execution.State == gatewayapi.EvaluationExecutionStateQueued && !slices.Contains(s.job.Issued, name) {
			if req.WorkflowJson, err = json.Marshal(result.Workflow); err != nil {
				return err
			}
			if req.InputsJson, err = json.Marshal(result.Request.Inputs); err != nil {
				return err
			}
			if pub := result.Workflow.Publication; pub != nil && pub.ActiveRevision != nil {
				req.Revision = pub.ActiveRevision.String()
			}
			if err := s.reserve(ctx, name); err != nil {
				return err
			}
		}
		next, uid, err := s.candidate(ctx, req)
		if err != nil {
			if len(req.WorkflowJson) > 0 && link.Undelivered(err) {
				return s.unissued(ctx, name, err)
			}
			return err
		}
		if next.RunName != name || req.Uid != "" && req.Uid != uid || uid == "" && next.State != gatewayapi.EvaluationExecutionStateError {
			return errors.New("evaluation candidate identity changed")
		}
		s.uids[name] = uid
		*execution = *next
		if execution.State == gatewayapi.EvaluationExecutionStateError {
			active--
		}
	}
	s.recordCandidates(ctx, result.Executions)
	return nil
}

// recordCandidates adds running placed candidates to the runs the control
// plane knows, as startPlacedRun does, so they can be read and stopped offline.
func (s *evaluationWork) recordCandidates(ctx context.Context, executions []gatewayapi.EvaluationExecution) {
	running := map[string]string{}
	for _, execution := range executions {
		uid := s.uids[execution.RunName]
		if uid != "" && execution.State == gatewayapi.EvaluationExecutionStateRunning {
			running[uid] = execution.RunName
		}
	}
	if s.access.installationID == "" || len(running) == 0 {
		return
	}
	installation, err := uuid.Parse(s.access.installationID)
	if err != nil {
		slog.WarnContext(ctx, "record evaluation candidates", "evaluation", s.job.ID, "err", err)
		return
	}
	recorded, err := s.db.queries.GatewayRecordedWorkflowRuns(ctx, gatewaydb.GatewayRecordedWorkflowRunsParams{
		InstallationID: installation,
		RunUids:        slices.Collect(maps.Keys(running)),
	})
	if err != nil {
		slog.WarnContext(ctx, "record evaluation candidates", "evaluation", s.job.ID, "err", err)
		return
	}
	for _, uid := range recorded {
		delete(running, uid)
	}
	for uid, name := range running {
		readAt := time.Now()
		item, err := s.livePlacedRun(ctx, s.access, s.job.AgentName, s.job.WorkflowName, name, false)
		if err == nil && item.Uid != uid {
			err = errors.New("the name belongs to another run")
		}
		if err == nil {
			err = s.observeRuns(ctx, s.access, readAt, item)
		}
		if err != nil {
			slog.WarnContext(ctx, "record evaluation candidate", "evaluation", s.job.ID, "run", name, "err", err)
		}
	}
}

func (s *Service) deleteEvaluation(ctx context.Context, claim workflowdb.RunEvaluationClaimRow) error {
	job := claim.WorkflowRunEvaluation
	work, err := s.evaluationWork(ctx, claim)
	if err != nil {
		return err
	}
	var result gatewayapi.WorkflowEvaluation
	if err := json.Unmarshal(job.Result, &result); err != nil {
		return err
	}
	complete, err := work.cleanup(ctx, &result, true)
	if err != nil || !complete {
		return err
	}
	_, err = workflowdb.New(s.db.pool).RunEvaluationDelete(ctx, workflowdb.RunEvaluationDeleteParams{
		ID:         job.ID,
		LeaseToken: job.LeaseToken,
	})
	return err
}

func (s *evaluationWork) cleanup(ctx context.Context, result *gatewayapi.WorkflowEvaluation, deleting bool) (bool, error) {
	runs := map[string]string{}
	for _, execution := range result.Executions {
		if deleting || execution.State == gatewayapi.EvaluationExecutionStateRunning || execution.State == gatewayapi.EvaluationExecutionStateQueued {
			runs[execution.RunName] = s.uids[execution.RunName]
		}
	}
	removed, err := s.remove(ctx, &pb.EvaluationCleanup{
		Agent:        s.agent,
		EvaluationId: result.Id.String(),
		WorkflowName: s.job.WorkflowName,
		Runs:         runs,
	})
	if err != nil {
		return false, err
	}
	if err := s.removeJudges(ctx, judgedExecutions(result)); err != nil {
		return false, err
	}
	return removed.Complete, nil
}

func (s *evaluationWork) cancelEvaluation(ctx context.Context, result *gatewayapi.WorkflowEvaluation) error {
	complete, err := s.cleanup(ctx, result, false)
	if err != nil || !complete {
		return err
	}
	for i := range result.Executions {
		execution := &result.Executions[i]
		switch execution.State {
		case gatewayapi.EvaluationExecutionStateRunning, gatewayapi.EvaluationExecutionStateQueued, gatewayapi.EvaluationExecutionStateJudging:
			execution.State = gatewayapi.EvaluationExecutionStateCancelled
		}
	}
	result.State = gatewayapi.WorkflowEvaluationStateCancelled
	result.Message = new("Access to this agent was revoked.")
	return nil
}

type evaluationJudgeInput struct {
	Workflow  gatewayapi.Workflow             `json:"workflow"`
	Inputs    *gatewayapi.JSONValue           `json:"inputs"`
	Execution *gatewayapi.EvaluationExecution `json:"execution"`
}

type evaluationJudgePrompt struct {
	Instructions string
	Schema       string
	Evidence     string
}

// judgeTimeout bounds one judgment, from its session's creation.
const judgeTimeout = 2 * time.Minute

// judgeFailure ends a judgment that retrying cannot complete.
type judgeFailure struct{ error }

// judgeEvaluation advances the judges of up to Concurrency executions without
// waiting for them. Each judge's session and prompts are named after the
// judgment they ask for, so a retry after a crash or a lost response finds
// them instead of billing another judgment.
func (s *evaluationWork) judgeEvaluation(ctx context.Context, result *gatewayapi.WorkflowEvaluation) error {
	job := s.job
	var judging []int
	for i, execution := range result.Executions {
		if len(judging) == result.Request.Concurrency {
			break
		}
		if execution.State == gatewayapi.EvaluationExecutionStateJudging {
			judging = append(judging, i)
		}
	}
	if len(judging) == 0 {
		return nil
	}
	upstream, err := s.judge(ctx)
	if err != nil {
		return err
	}
	active, err := upstream.SessionActiveWithResponse(ctx, job.AgentName)
	if err != nil {
		return err
	}
	if active.JSON200 == nil {
		return fmt.Errorf("read session status: HTTP %d", active.StatusCode())
	}
	for _, i := range judging {
		err := s.advanceJudge(ctx, upstream, job, result, i, active.JSON200.Data)
		var failure judgeFailure
		if errors.As(err, &failure) {
			execution := &result.Executions[i]
			slog.WarnContext(ctx, "judge workflow execution", "run", execution.RunName, "error", err)
			execution.State = gatewayapi.EvaluationExecutionStateError
			execution.Message = new("No valid judgment was confirmed. Judging this transcript again may incur another charge.")
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func judgePrompt(job workflowdb.WorkflowRunEvaluation, index int) string {
	return inputworkflow.MessageID(job.CreatedAt, strings.TrimPrefix(judgeSession(job, index), "ses_"))
}

// judgeSession names the session judging one execution after the evaluation's
// secret judge key. No other user of the agent can create it first, or derive
// one judge's session from another's.
func judgeSession(job workflowdb.WorkflowRunEvaluation, index int) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s/%d", job.JudgeKey, index))
	return "ses_judge_" + hex.EncodeToString(sum[:16])
}

// advanceJudge starts, polls or finishes one execution's judgment.
func (s *evaluationWork) advanceJudge(ctx context.Context, upstream gatewayapi.ClientWithResponsesInterface, job workflowdb.WorkflowRunEvaluation, result *gatewayapi.WorkflowEvaluation, index int, active map[string]gatewayapi.OpencodeSessionActive) error {
	agent := job.AgentName
	session := judgeSession(job, index)
	execution := &result.Executions[index]
	prompt := judgePrompt(job, index)
	info, err := upstream.SessionGetWithResponse(ctx, agent, session)
	if err != nil {
		return err
	}
	if info.StatusCode() == http.StatusNotFound {
		if slices.Contains(job.Issued, prompt) {
			return judgeFailure{errors.New("the issued judge session disappeared")}
		}
		return s.startJudge(ctx, upstream, job, result, index, prompt)
	}
	if info.JSON200 == nil {
		return judgeResponse("read judge session", info.StatusCode())
	}
	expired := time.Since(time.UnixMilli(int64(info.JSON200.Data.Time.Created))) > judgeTimeout
	if _, running := active[session]; running {
		if !expired {
			return nil
		}
		if err := interruptSession(ctx, upstream, agent, session); err != nil {
			return err
		}
		return judgeFailure{errors.New("judge timed out")}
	}
	reply, err := lastJudgeMessage(ctx, upstream, agent, session, "assistant")
	if err != nil {
		return err
	}
	if reply == nil {
		if expired {
			return judgeFailure{errors.New("judge returned no response")}
		}
		if slices.Contains(job.Issued, prompt) {
			return nil
		}
		return s.promptJudge(ctx, upstream, job, result, index, prompt, "workflow-evaluation.tmpl")
	}
	answer, err := reply.AsOpencodeSessionMessageAssistant()
	if err != nil {
		return err
	}
	if answer.Time.Completed == nil {
		if expired {
			return judgeFailure{errors.New("judge response incomplete")}
		}
		return nil
	}
	judgment, invalid := parseJudgment(s.openAPI.Components.Schemas["EvaluationJudgment"].Value, answer)
	if answer.Error == nil && invalid != nil {
		asked, err := lastJudgeMessage(ctx, upstream, agent, session, "user")
		if err != nil {
			return err
		}
		if asked == nil {
			return judgeFailure{errors.New("judge prompt is missing")}
		}
		question, err := asked.AsOpencodeSessionMessageUser()
		if err != nil {
			return err
		}
		if question.Id == prompt {
			if expired {
				return judgeFailure{fmt.Errorf("validate judgment: %w", invalid)}
			}
			// Ask once more in the same session so a judge that answered in
			// prose, or lost the format to compaction, can finish from its
			// context. The resume sorts after the reply it follows.
			resume := inputworkflow.MessageID(time.UnixMilli(int64(*answer.Time.Completed)+1), strings.TrimPrefix(session, "ses_"))
			if slices.Contains(job.Issued, resume) {
				return nil
			}
			return s.promptJudge(ctx, upstream, job, result, index, resume, "workflow-evaluation-resume")
		}
		if question.Id > answer.Id {
			if expired {
				return judgeFailure{errors.New("judge did not answer the resume")}
			}
			return nil
		}
	}
	// Compaction replaces the judge's conversation with a summary. The
	// result records that it happened without changing the score.
	compacted := &gatewayapi.SessionMessageListParams{Limit: new("1"), Type: new("compaction")}
	compactions, err := upstream.SessionMessageListWithResponse(ctx, agent, session, compacted)
	if err != nil {
		return err
	}
	if compactions.JSON200 == nil {
		return judgeResponse("read judge compactions", compactions.StatusCode())
	}
	execution.JudgeContextCompacted = new(len(compactions.JSON200.Data) > 0)
	switch {
	case answer.Error != nil:
		return judgeFailure{fmt.Errorf("judge failed: %s", answer.Error.Message)}
	case invalid != nil:
		return judgeFailure{fmt.Errorf("validate judgment: %w", invalid)}
	}
	execution.Judgment = judgment
	execution.State = gatewayapi.EvaluationExecutionStateCompleted
	return nil
}

func (s *evaluationWork) startJudge(ctx context.Context, upstream gatewayapi.ClientWithResponsesInterface, job workflowdb.WorkflowRunEvaluation, result *gatewayapi.WorkflowEvaluation, index int, prompt string) error {
	judge := result.Request.Judge
	session, err := upstream.SessionCreateWithResponse(ctx, job.AgentName, gatewayapi.SessionCreateJSONRequestBody{
		Agent:    new(inputworkflow.JudgeAgent),
		Id:       new(judgeSession(job, index)),
		Title:    new("Judge workflow execution"),
		Metadata: &map[string]any{"agentz.evaluation_id": job.ID.String()},
		Model: &gatewayapi.OpencodeModelRef{
			ProviderID: judge.ProviderId,
			Id:         judge.ModelId,
			Variant:    judge.Variant,
		},
		Permissions: &gatewayapi.OpencodePermissionRuleset{
			{Action: "*", Resource: "*", Effect: gatewayapi.Deny},
		},
	})
	if err != nil {
		return err
	}
	if session.JSON200 == nil {
		return judgeResponse("create judge session", session.StatusCode())
	}
	return s.promptJudge(ctx, upstream, job, result, index, prompt, "workflow-evaluation.tmpl")
}

func (s *evaluationWork) promptJudge(ctx context.Context, upstream gatewayapi.ClientWithResponsesInterface, job workflowdb.WorkflowRunEvaluation, result *gatewayapi.WorkflowEvaluation, index int, id, template string) error {
	schema := s.openAPI.Components.Schemas["EvaluationJudgment"].Value
	// The judge receives a standalone schema. Inline its evidence reference
	// without modifying the OpenAPI document shared with request validation.
	output := *schema
	output.Properties = maps.Clone(schema.Properties)
	references := *schema.Properties["references"].Value
	references.Items = &openapi3.SchemaRef{Value: references.Items.Value}
	output.Properties["references"] = &openapi3.SchemaRef{Value: &references}
	raw, err := json.Marshal(&output)
	if err != nil {
		return err
	}
	data := evaluationJudgePrompt{Schema: string(raw)}
	raw, err = json.Marshal(evaluationJudgeInput{
		Workflow:  result.Workflow,
		Inputs:    result.Request.Inputs,
		Execution: &result.Executions[index],
	})
	if err != nil {
		return err
	}
	data.Evidence = string(raw)
	if result.Request.JudgeInstructions != nil {
		data.Instructions = strings.TrimSpace(*result.Request.JudgeInstructions)
	}
	var prompt bytes.Buffer
	if err = gatewayPrompts.ExecuteTemplate(&prompt, template, data); err != nil {
		return err
	}
	body := gatewayapi.SessionPromptJSONRequestBody{Id: &id, Text: prompt.String()}
	if err := s.reserve(ctx, id); err != nil {
		return err
	}
	response, err := upstream.SessionPromptWithResponse(ctx, job.AgentName, judgeSession(job, index), body)
	if err != nil {
		apiErr, ok := errors.AsType[*apiutil.APIError](err)
		if ok && apiErr.Cause != nil && link.Undelivered(apiErr.Cause) {
			return s.unissued(ctx, id, err)
		}
		return err
	}
	if response.JSON200 == nil {
		return judgeResponse("prompt judge", response.StatusCode())
	}
	return nil
}

func lastJudgeMessage(ctx context.Context, upstream gatewayapi.ClientWithResponsesInterface, agent, session, kind string) (*gatewayapi.OpencodeSessionMessageInfo, error) {
	params := &gatewayapi.SessionMessageListParams{
		Limit: new("1"),
		Order: new("desc"),
		Type:  &kind,
	}
	messages, err := upstream.SessionMessageListWithResponse(ctx, agent, session, params)
	if err != nil {
		return nil, err
	}
	if messages.JSON200 == nil {
		return nil, judgeResponse("read judge "+kind+" message", messages.StatusCode())
	}
	if len(messages.JSON200.Data) == 0 {
		return nil, nil
	}
	return &messages.JSON200.Data[0], nil
}

// judgeResponse reports an unexpected status, which only rate limits and
// server errors make worth retrying.
func judgeResponse(action string, status int) error {
	err := fmt.Errorf("%s: HTTP %d", action, status)
	if status == http.StatusTooManyRequests || status >= http.StatusInternalServerError {
		return err
	}
	return judgeFailure{err}
}

func parseJudgment(schema *openapi3.Schema, reply gatewayapi.OpencodeSessionMessageAssistant) (*gatewayapi.EvaluationJudgment, error) {
	var text strings.Builder
	for _, content := range reply.Content {
		kind, err := content.Discriminator()
		if err != nil {
			return nil, err
		}
		if kind != "text" {
			continue
		}
		part, err := content.AsOpencodeSessionMessageAssistantText()
		if err != nil {
			return nil, err
		}
		text.WriteString(part.Text)
	}
	// kin-openapi validates decoded JSON values, not typed structs.
	var structured any
	if err := json.Unmarshal([]byte(text.String()), &structured); err != nil {
		return nil, err
	}
	if err := schema.VisitJSON(structured); err != nil {
		return nil, err
	}
	var judgment gatewayapi.EvaluationJudgment
	if err := json.Unmarshal([]byte(text.String()), &judgment); err != nil {
		return nil, err
	}
	return &judgment, nil
}

// judgedExecutions lists the executions that had a transcript to judge, and
// so may have a judge session.
func judgedExecutions(result *gatewayapi.WorkflowEvaluation) []int {
	var judged []int
	for i, execution := range result.Executions {
		if execution.Transcript != nil {
			judged = append(judged, i)
		}
	}
	return judged
}

// removeJudges stops and deletes the judge sessions of executions.
func (s *evaluationWork) removeJudges(ctx context.Context, executions []int) error {
	job := s.job
	if len(executions) == 0 {
		return nil
	}
	upstream, err := s.judge(ctx)
	if err != nil {
		return err
	}
	for _, i := range executions {
		if err := removeSession(ctx, upstream, job.AgentName, judgeSession(job, i)); err != nil {
			return err
		}
	}
	return nil
}

// interruptSession stops a session's agent. A missing session has nothing to stop.
func interruptSession(ctx context.Context, upstream gatewayapi.ClientWithResponsesInterface, agent, session string) error {
	stopped, err := upstream.SessionInterruptWithResponse(ctx, agent, session, nil)
	if err != nil {
		return err
	}
	if stopped.StatusCode() != http.StatusOK && stopped.StatusCode() != http.StatusNotFound {
		return fmt.Errorf("abort session: HTTP %d", stopped.StatusCode())
	}
	return nil
}

// removeSession stops and deletes a session, if it still exists.
func removeSession(ctx context.Context, upstream gatewayapi.ClientWithResponsesInterface, agent, session string) error {
	if err := interruptSession(ctx, upstream, agent, session); err != nil {
		return err
	}
	deleted, err := upstream.SessionRemoveWithResponse(ctx, agent, session)
	if err != nil {
		return err
	}
	if deleted.StatusCode() != http.StatusNoContent && deleted.StatusCode() != http.StatusNotFound {
		return fmt.Errorf("delete session: HTTP %d", deleted.StatusCode())
	}
	return nil
}

func scoreEvaluation(evaluation *gatewayapi.WorkflowEvaluation) {
	if evaluation.References == nil {
		var metrics [2][]float64
		for _, execution := range evaluation.Executions {
			switch execution.State {
			case gatewayapi.EvaluationExecutionStateQueued, gatewayapi.EvaluationExecutionStateRunning:
				return
			}
			if execution.RunStatus == nil || *execution.RunStatus != gatewayapi.WorkflowRunStatusSucceeded {
				continue
			}
			if execution.Tokens == nil || execution.ToolCalls == nil {
				continue
			}
			values := []float64{*execution.Tokens, float64(*execution.ToolCalls)}
			invalid := slices.ContainsFunc(values, func(value float64) bool {
				return value < 0 || math.IsNaN(value) || math.IsInf(value, 0)
			})
			if invalid {
				continue
			}
			metrics[0] = append(metrics[0], *execution.Tokens)
			metrics[1] = append(metrics[1], float64(*execution.ToolCalls))
		}
		if len(metrics[0]) > 0 {
			var medians [2]float64
			for i, values := range metrics {
				slices.Sort(values)
				middle := len(values) / 2
				medians[i] = values[middle]
				if len(values)%2 == 0 {
					medians[i] = (values[middle-1] + values[middle]) / 2
				}
			}
			evaluation.References = &gatewayapi.EvaluationReferences{Tokens: medians[0], ToolCalls: medians[1]}
		}
	}
	for i := range evaluation.Executions {
		execution := &evaluation.Executions[i]
		execution.Score = nil
		execution.MeasuredEfficiency = nil
		if execution.Tokens == nil || execution.ToolCalls == nil {
			continue
		}
		values := [2]float64{*execution.Tokens, float64(*execution.ToolCalls)}
		invalid := slices.ContainsFunc(values[:], func(value float64) bool {
			return value < 0 || math.IsNaN(value) || math.IsInf(value, 0)
		})
		if invalid {
			continue
		}
		if evaluation.References != nil {
			ref := evaluation.References
			references := [2]float64{ref.Tokens, ref.ToolCalls}
			efficiency := 0.0
			for j, value := range values {
				ratio := 0.5
				if references[j]+value > 0 {
					ratio = references[j] / (references[j] + value)
				}
				efficiency += ratio / 2
			}
			execution.MeasuredEfficiency = &efficiency
		}
		if execution.Judgment == nil || execution.RunStatus == nil {
			continue
		}
		failed := *execution.RunStatus != gatewayapi.WorkflowRunStatusSucceeded || execution.Judgment.Correctness < 3
		if failed {
			execution.Score = new(0.0)
			continue
		}
		if execution.MeasuredEfficiency == nil {
			continue
		}
		quality := float64(execution.Judgment.Correctness) / 4
		efficiency := float64(execution.Judgment.Efficiency) / 4
		measured := *execution.MeasuredEfficiency
		execution.Score = new(100 * quality * (0.8 + 0.1*efficiency + 0.1*measured))
	}
}
