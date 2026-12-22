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
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
	"github.com/accuknox/agentz/internal/steps"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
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
	s.wakeAgent(r.Context(), access.namespace, agentName)
	definition, err := workflow.Get(r.Context(), s.db.pool, access.namespace, agentName, workflowName)
	if err != nil {
		apiutil.WriteError(w, r, workflow.MapGetError(err))
		return
	}
	fields, err := s.validateEvaluationModels(r.Context(), access.namespace, agentName, input.Models, input.Judge)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("validate evaluation models", err))
		return
	}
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
	for i, model := range input.Models {
		result.Executions = append(result.Executions, gatewayapi.EvaluationExecution{
			Model:   model,
			RunName: fmt.Sprintf("eval-%s-%d", input.Id, i),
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
		if !bytes.Equal(canonical, request) {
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

func (s *Service) validateEvaluationModels(ctx context.Context, namespace, agentName string, models []gatewayapi.EvaluationModel, judge gatewayapi.EvaluationModel) ([]gatewayapi.FieldError, error) {
	agt, err := s.kube.resolver.getAgent(ctx, namespace, agentName)
	if err != nil {
		return nil, err
	}
	sandbox, err := s.agentSandbox(ctx, agt)
	if err != nil {
		return nil, err
	}
	configs := append(slices.Clone(models), judge)
	var catalog []gatewayapi.OpencodeModelInfo
	variants := slices.ContainsFunc(configs, func(model gatewayapi.EvaluationModel) bool {
		return model.Variant != nil && *model.Variant != ""
	})
	if variants {
		const unavailable = "Could not load the agent's model variants. Try again"
		upstream, err := s.agentClient(ctx, namespace, agentName, s.agents.http)
		if err != nil {
			return nil, apiutil.NewError(http.StatusServiceUnavailable, "model_catalog_unavailable", unavailable, err)
		}
		response, err := upstream.ModelListWithResponse(ctx, agentName, nil)
		if err != nil || response.JSON200 == nil {
			return nil, apiutil.NewError(http.StatusServiceUnavailable, "model_catalog_unavailable", unavailable, err)
		}
		catalog = response.JSON200.Data
	}
	sandboxModels := sandbox.Spec.Inference.Models
	var fields []gatewayapi.FieldError
	for i, model := range configs {
		field := "models"
		if i == len(models) {
			field = "judge"
		}
		available := slices.ContainsFunc(sandboxModels, func(candidate agentzv1alpha1.InferenceModelRef) bool {
			return candidate.Provider == model.ProviderId && candidate.Model == model.ModelId
		})
		if !available {
			fields = append(fields, gatewayapi.FieldError{
				Field:   field,
				Message: model.Label + " is not available to this agent",
			})
			continue
		}
		if model.Variant == nil || *model.Variant == "" {
			continue
		}
		offered := false
		for _, candidate := range catalog {
			if candidate.ProviderID != model.ProviderId || candidate.Id != model.ModelId {
				continue
			}
			offered = slices.ContainsFunc(candidate.Variants, func(variant gatewayapi.OpencodeModelVariant) bool {
				return variant.Id == *model.Variant
			})
			if offered {
				break
			}
		}
		if !offered {
			fields = append(fields, gatewayapi.FieldError{
				Field:   field,
				Message: model.Label + " does not offer variant " + *model.Variant,
			})
		}
	}
	return fields, nil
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
	fields, err := s.validateEvaluationModels(r.Context(), access.namespace, agentName, nil, judge)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("validate evaluation models", err))
		return
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.BadRequest("Judge is unavailable", nil, fields...))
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
		job, err := q.RunEvaluationClaim(ctx, workflowdb.RunEvaluationClaimParams{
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
		if job.DeleteRequested {
			step, cancel := context.WithTimeout(ctx, 2*time.Minute)
			err = s.deleteEvaluation(step, job)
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
		err = s.advanceEvaluation(ctx, q, job)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.ErrorContext(ctx, "save workflow evaluation", "id", job.ID, "error", err)
		}
	}
}

// advanceEvaluation steps a claimed evaluation once and saves it if it changed.
func (s *Service) advanceEvaluation(ctx context.Context, q *workflowdb.Queries, job workflowdb.WorkflowRunEvaluation) error {
	var result gatewayapi.WorkflowEvaluation
	if err := json.Unmarshal(job.Result, &result); err != nil {
		return err
	}
	before, err := json.Marshal(result)
	if err != nil {
		return err
	}
	step, cancel := context.WithTimeout(ctx, evaluationStepTimeout)
	err = s.stepEvaluation(step, job, &result)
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
	if bytes.Equal(body, before) {
		return q.RunEvaluationRelease(ctx, workflowdb.RunEvaluationReleaseParams{
			ID:         job.ID,
			LeaseToken: job.LeaseToken,
		})
	}
	result.UpdatedAt = time.Now().UTC()
	if body, err = json.Marshal(result); err != nil {
		return err
	}
	_, err = q.RunEvaluationSave(ctx, workflowdb.RunEvaluationSaveParams{
		ID:         job.ID,
		LeaseToken: job.LeaseToken,
		Result:     body,
		State:      string(result.State),
	})
	return err
}

// stepEvaluation performs one bounded advancement and never writes the database.
// The evaluation is finished once result.State is completed or cancelled.
func (s *Service) stepEvaluation(ctx context.Context, job workflowdb.WorkflowRunEvaluation, result *gatewayapi.WorkflowEvaluation) error {
	result.State = gatewayapi.WorkflowEvaluationStateRunning
	result.Message = nil
	effective, err := authorization.New(s.db.queries).Resolve(ctx, authorization.Subject{
		UserID:         job.OwnerID,
		OrganizationID: job.OrganizationID,
	})
	if err != nil {
		return err
	}
	access := resourceAccess{
		userID:         job.OwnerID,
		organizationID: job.OrganizationID,
		workspaceID:    job.WorkspaceID,
		operation:      authorization.OperationUseSharedAgent,
		effective:      effective,
	}
	allowed, err := s.agentOperationAllowed(ctx, access, job.AgentName, authorization.OperationUseSharedAgent)
	if err != nil {
		return err
	}
	if !allowed {
		if err := s.cancelEvaluation(ctx, job, result); err != nil {
			return err
		}
		result.Message = new("Access to this agent was revoked.")
		return nil
	}
	if err := s.advanceEvaluationRuns(ctx, job, result); err != nil {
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
		if err := s.removeJudges(ctx, job, judgedExecutions(result)); err != nil {
			return err
		}
		result.State = gatewayapi.WorkflowEvaluationStateCompleted
		return nil
	}
	judging := judgingExecutions(result)
	if err := s.judgeEvaluation(ctx, job, result); err != nil {
		return err
	}
	// A finished judgment frees its slot for the next run right away.
	if judgingExecutions(result) < judging {
		if err := s.advanceEvaluationRuns(ctx, job, result); err != nil {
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
func (s *Service) advanceEvaluationRuns(ctx context.Context, job workflowdb.WorkflowRunEvaluation, result *gatewayapi.WorkflowEvaluation) error {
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
		var run agentzv1alpha1.WorkflowRun
		runKey := client.ObjectKey{Namespace: job.TenantNamespace, Name: execution.RunName}
		err := s.kube.client.Get(ctx, runKey, &run)
		if apierrors.IsNotFound(err) && execution.State == gatewayapi.EvaluationExecutionStateQueued {
			definition, err := json.Marshal(result.Workflow)
			if err != nil {
				return err
			}
			inputs, err := json.Marshal(result.Request.Inputs)
			if err != nil {
				return err
			}
			model := &agentzv1alpha1.WorkflowRunModel{
				ProviderID: execution.Model.ProviderId,
				ModelID:    execution.Model.ModelId,
			}
			if execution.Model.Variant != nil {
				model.Variant = *execution.Model.Variant
			}
			var agent agentzv1alpha1.Agent
			agentKey := client.ObjectKey{Namespace: job.TenantNamespace, Name: job.AgentName}
			if err := s.kube.client.Get(ctx, agentKey, &agent); err != nil {
				return err
			}
			run = agentzv1alpha1.WorkflowRun{
				ObjectMeta: metav1.ObjectMeta{
					Name:      execution.RunName,
					Namespace: job.TenantNamespace,
					Labels: map[string]string{
						agentzv1alpha1.WorkflowRunLabelEvaluation: result.Id.String(),
					},
					OwnerReferences: []metav1.OwnerReference{
						*metav1.NewControllerRef(&agent, agentzv1alpha1.SchemeGroupVersion.WithKind("Agent")),
					},
				},
				Spec: agentzv1alpha1.WorkflowRunSpec{
					AgentName:      job.AgentName,
					WorkflowName:   job.WorkflowName,
					Model:          model,
					Definition:     apiextensionsv1.JSON{Raw: definition},
					Inputs:         apiextensionsv1.JSON{Raw: inputs},
					TimeoutSeconds: result.Request.TimeoutSeconds,
				},
			}
			err = s.kube.client.Create(ctx, &run)
			if err != nil && !apierrors.IsAlreadyExists(err) {
				return err
			}
			execution.State = gatewayapi.EvaluationExecutionStateRunning
			continue
		}
		if apierrors.IsNotFound(err) {
			execution.State = gatewayapi.EvaluationExecutionStateError
			active--
			execution.Message = new("Workflow run is no longer available.")
			continue
		}
		if err != nil {
			return err
		}
		owned := run.Labels[agentzv1alpha1.WorkflowRunLabelEvaluation] == result.Id.String()
		matches := run.Spec.AgentName == job.AgentName && run.Spec.WorkflowName == job.WorkflowName
		if !owned || !matches {
			execution.State = gatewayapi.EvaluationExecutionStateError
			active--
			execution.Message = new("Workflow run does not belong to this evaluation.")
			continue
		}
		execution.State = gatewayapi.EvaluationExecutionStateRunning
		execution.RunStatus = new(workflow.RunStatus(run.Status.Phase))
		if !run.Status.Phase.Terminal() {
			continue
		}
		detail := workflow.RunDetail(&run)
		execution.Run = &detail
		execution.RunReason = new(detail.Message)
		if run.Status.SessionID == "" {
			execution.State = gatewayapi.EvaluationExecutionStateError
			active--
			execution.Message = new("The run ended before a transcript was recorded.")
			continue
		}
		execution.SessionId = &run.Status.SessionID
		runSteps, err := s.finishedSteps(ctx, &run)
		if err == nil {
			err = s.collectEvaluationTranscript(ctx, job.TenantNamespace, job.AgentName, execution)
		}
		if err != nil {
			if run.Status.CompletedAt != nil && time.Since(run.Status.CompletedAt.Time) < 2*time.Minute {
				continue
			}
			slog.WarnContext(ctx, "collect evaluation execution", "run", run.Name, "error", err)
			execution.State = gatewayapi.EvaluationExecutionStateError
			active--
			execution.Message = new("The complete execution record is unavailable.")
			continue
		}
		countStepTokens(execution, runSteps)
		execution.State = gatewayapi.EvaluationExecutionStateJudging
	}
	return nil
}

// deleteEvaluation runs after the execution worker releases its lease. Keep the
// cleanup record until every owned resource is gone so retries survive crashes.
func (s *Service) deleteEvaluation(ctx context.Context, job workflowdb.WorkflowRunEvaluation) error {
	var runs agentzv1alpha1.WorkflowRunList
	err := s.kube.client.List(ctx, &runs, client.InNamespace(job.TenantNamespace), client.MatchingLabels{
		agentzv1alpha1.WorkflowRunLabelEvaluation: job.ID.String(),
	})
	if err != nil {
		return err
	}
	for i := range runs.Items {
		run := &runs.Items[i]
		if run.Spec.AgentName != job.AgentName || run.Spec.WorkflowName != job.WorkflowName {
			return fmt.Errorf("evaluation run %q has a different owner", run.Name)
		}
		if err := s.kube.client.Delete(ctx, run); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	// Finalizers abort run sessions before removing them. Wait for them before
	// sweeping judge sessions, including any left by a crashed worker.
	if len(runs.Items) > 0 {
		return nil
	}
	upstream, err := s.agentClient(ctx, job.TenantNamespace, job.AgentName, s.agents.http)
	if err != nil {
		return err
	}
	params := gatewayapi.SessionListParams{
		Limit:  new("100"),
		Search: new("Judge workflow execution"),
	}
	for {
		page, err := upstream.SessionListWithResponse(ctx, job.AgentName, &params)
		if err != nil {
			return err
		}
		if page.JSON200 == nil {
			return fmt.Errorf("list evaluation sessions: HTTP %d", page.StatusCode())
		}
		for _, item := range page.JSON200.Data {
			session, err := upstream.SessionGetWithResponse(ctx, job.AgentName, item.Id)
			if err != nil {
				return err
			}
			if session.StatusCode() == http.StatusNotFound {
				continue
			}
			if session.JSON200 == nil {
				return fmt.Errorf("read evaluation session: HTTP %d", session.StatusCode())
			}
			metadata := session.JSON200.Data.Metadata
			if metadata == nil || (*metadata)["agentz.evaluation_id"] != job.ID.String() {
				continue
			}
			if err := removeSession(ctx, upstream, job.AgentName, item.Id); err != nil {
				return err
			}
		}
		params.Cursor = page.JSON200.Cursor.Next
		if params.Cursor == nil {
			break
		}
	}
	_, err = workflowdb.New(s.db.pool).RunEvaluationDelete(ctx, workflowdb.RunEvaluationDeleteParams{
		ID:         job.ID,
		LeaseToken: job.LeaseToken,
	})
	return err
}

func (s *Service) cancelEvaluation(ctx context.Context, job workflowdb.WorkflowRunEvaluation, result *gatewayapi.WorkflowEvaluation) error {
	pending := false
	for i := range result.Executions {
		execution := &result.Executions[i]
		switch execution.State {
		case gatewayapi.EvaluationExecutionStateCompleted,
			gatewayapi.EvaluationExecutionStateError,
			gatewayapi.EvaluationExecutionStateCancelled:
			continue
		case gatewayapi.EvaluationExecutionStateJudging:
			execution.State = gatewayapi.EvaluationExecutionStateCancelled
			continue
		}
		var run agentzv1alpha1.WorkflowRun
		runKey := client.ObjectKey{Namespace: job.TenantNamespace, Name: execution.RunName}
		err := s.kube.client.Get(ctx, runKey, &run)
		if apierrors.IsNotFound(err) {
			execution.State = gatewayapi.EvaluationExecutionStateCancelled
			continue
		}
		if err != nil {
			return err
		}
		owned := run.Labels[agentzv1alpha1.WorkflowRunLabelEvaluation] == result.Id.String()
		matches := run.Spec.AgentName == job.AgentName && run.Spec.WorkflowName == job.WorkflowName
		if !owned || !matches {
			execution.State = gatewayapi.EvaluationExecutionStateError
			execution.Message = new("Run identity changed. Cancellation skipped.")
			continue
		}
		if err = s.kube.client.Delete(ctx, &run); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		pending = true
	}
	if err := s.removeJudges(ctx, job, judgedExecutions(result)); err != nil {
		return err
	}
	if !pending {
		result.State = gatewayapi.WorkflowEvaluationStateCancelled
	}
	return nil
}

// finishedSteps returns a run's steps once every one has finished. A canceled
// step can report its tokens after the run ends.
func (s *Service) finishedSteps(ctx context.Context, run *agentzv1alpha1.WorkflowRun) ([]gatewayapi.RunStep, error) {
	child, err := steps.ForWorkflow(ctx, s.kube.client, run)
	if err != nil || child == nil {
		return nil, err
	}
	batches, err := steps.Batches(ctx, s.kube.client, child)
	if err != nil {
		return nil, err
	}
	status, err := steps.Status(batches, nil, nil)
	if err != nil {
		return nil, err
	}
	for _, step := range status.Steps {
		if !steps.Finished(step.Status) {
			return nil, fmt.Errorf("step %s has not finished", step.Id)
		}
	}
	return status.Steps, nil
}

func (s *Service) collectEvaluationTranscript(ctx context.Context, namespace, agent string, execution *gatewayapi.EvaluationExecution) error {
	httpClient := *s.agents.http
	httpClient.Timeout = 30 * time.Second
	upstream, err := s.agentClient(ctx, namespace, agent, &httpClient)
	if err != nil {
		return err
	}
	active, err := upstream.SessionActiveWithResponse(ctx, agent)
	if err != nil {
		return err
	}
	if active.JSON200 == nil {
		return fmt.Errorf("read session status: HTTP %d", active.StatusCode())
	}
	if _, running := active.JSON200.Data[*execution.SessionId]; running {
		return fmt.Errorf("session %s is still active", *execution.SessionId)
	}
	run, err := inputworkflow.ReadExecution(ctx, upstream, agent, *execution.SessionId)
	if err != nil {
		return err
	}
	if len(run.Missing) > 0 {
		return fmt.Errorf("subagent sessions %v are gone", run.Missing)
	}
	transcript := []gatewayapi.EvaluationTranscriptSession{}
	// Workflow bookkeeping is not work the model chose to do.
	bookkeeping := []string{"get_workflow", "set_workflowrun_status", "report_progress"}
	var calls int
	for _, item := range run.Sessions {
		if _, running := active.JSON200.Data[item.ID]; running {
			return fmt.Errorf("session %s is still active", item.ID)
		}
		session, err := upstream.SessionGetWithResponse(ctx, agent, item.ID)
		if err != nil {
			return err
		}
		if session.JSON200 == nil {
			return fmt.Errorf("read session: HTTP %d", session.StatusCode())
		}
		if len(item.Messages) == 0 {
			return fmt.Errorf("session %s has no transcript", item.ID)
		}
		transcript = append(transcript, gatewayapi.EvaluationTranscriptSession{
			SessionId: item.ID,
			Session:   session.JSON200.Data,
			Messages:  item.Messages,
		})
		answered := false
		for _, message := range item.Messages {
			kind, err := message.Discriminator()
			if err != nil {
				return err
			}
			if kind != "assistant" {
				continue
			}
			info, err := message.AsOpencodeSessionMessageAssistant()
			if err != nil {
				return err
			}
			if info.Time.Completed == nil {
				return errors.New("assistant response is incomplete")
			}
			answered = true
			if info.Time.Created < run.Started {
				continue
			}
			for _, content := range info.Content {
				kind, err := content.Discriminator()
				if err != nil {
					return err
				}
				if kind != "tool" {
					continue
				}
				tool, err := content.AsOpencodeSessionMessageAssistantTool()
				if err != nil {
					return err
				}
				state, err := tool.State.Discriminator()
				if err != nil {
					return err
				}
				if state != "completed" && state != "error" {
					return fmt.Errorf("tool %s is incomplete", tool.Id)
				}
				if !slices.Contains(bookkeeping, tool.Name) {
					calls++
				}
			}
		}
		if !answered {
			return fmt.Errorf("session %s has no completed response", item.ID)
		}
	}
	if run.Started == 0 || run.Completed < run.Started {
		return errors.New("execution timestamps are unavailable")
	}
	// Zero tokens cannot establish completeness, so leave that metric unavailable.
	execution.Transcript = &transcript
	execution.ToolCalls = &calls
	execution.DurationSeconds = new((run.Completed - run.Started) / 1000)
	if run.Tokens > 0 {
		execution.Tokens = &run.Tokens
	}
	return nil
}

// countStepTokens charges an execution for its steps, which report the tokens
// they used outside the run's sessions.
func countStepTokens(execution *gatewayapi.EvaluationExecution, runSteps []gatewayapi.RunStep) {
	var used float64
	for _, step := range runSteps {
		if step.Tokens != nil {
			used += float64(*step.Tokens)
		}
	}
	if used == 0 {
		return
	}
	execution.StepTokens = &used
	if execution.Tokens != nil {
		execution.Tokens = new(*execution.Tokens + used)
	}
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
func (s *Service) judgeEvaluation(ctx context.Context, job workflowdb.WorkflowRunEvaluation, result *gatewayapi.WorkflowEvaluation) error {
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
	upstream, err := s.judgeClient(ctx, job)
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
			execution.Message = new("Judging failed. Retry with a judge that supports the full transcript.")
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) judgeClient(ctx context.Context, job workflowdb.WorkflowRunEvaluation) (*gatewayapi.ClientWithResponses, error) {
	httpClient := *s.agents.http
	httpClient.Timeout = 30 * time.Second
	return s.agentClient(ctx, job.TenantNamespace, job.AgentName, &httpClient)
}

// judgeSession names the session judging one execution after the evaluation's
// secret judge key. No other user of the agent can create it first, or derive
// one judge's session from another's.
func judgeSession(job workflowdb.WorkflowRunEvaluation, index int) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "%s/%d", job.JudgeKey, index))
	return "ses_judge_" + hex.EncodeToString(sum[:16])
}

// advanceJudge starts, polls or finishes one execution's judgment.
func (s *Service) advanceJudge(ctx context.Context, upstream *gatewayapi.ClientWithResponses, job workflowdb.WorkflowRunEvaluation, result *gatewayapi.WorkflowEvaluation, index int, active map[string]gatewayapi.OpencodeSessionActive) error {
	agent := job.AgentName
	session := judgeSession(job, index)
	execution := &result.Executions[index]
	prompt := inputworkflow.MessageID(job.CreatedAt, strings.TrimPrefix(session, "ses_"))
	info, err := upstream.SessionGetWithResponse(ctx, agent, session)
	if err != nil {
		return err
	}
	if info.StatusCode() == http.StatusNotFound {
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
		// A lost response hides whether the prompt arrived. Its id makes
		// sending it again safe.
		return s.promptJudge(ctx, upstream, job, result, index, prompt, "workflow-evaluation.tmpl")
	}
	answer, err := reply.AsOpencodeSessionMessageAssistant()
	if err != nil {
		return err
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
			answered := answer.Time.Created
			if answer.Time.Completed != nil {
				answered = *answer.Time.Completed
			}
			resume := inputworkflow.MessageID(time.UnixMilli(int64(answered)+1), strings.TrimPrefix(session, "ses_"))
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

func (s *Service) startJudge(ctx context.Context, upstream *gatewayapi.ClientWithResponses, job workflowdb.WorkflowRunEvaluation, result *gatewayapi.WorkflowEvaluation, index int, prompt string) error {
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

func (s *Service) promptJudge(ctx context.Context, upstream *gatewayapi.ClientWithResponses, job workflowdb.WorkflowRunEvaluation, result *gatewayapi.WorkflowEvaluation, index int, id, template string) error {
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
	response, err := upstream.SessionPromptWithResponse(ctx, job.AgentName, judgeSession(job, index), body)
	if err != nil {
		return err
	}
	if response.JSON200 == nil {
		return judgeResponse("prompt judge", response.StatusCode())
	}
	return nil
}

func lastJudgeMessage(ctx context.Context, upstream *gatewayapi.ClientWithResponses, agent, session, kind string) (*gatewayapi.OpencodeSessionMessageInfo, error) {
	params := &gatewayapi.SessionMessageListParams{Limit: new("1"), Order: new("desc"), Type: &kind}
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
func (s *Service) removeJudges(ctx context.Context, job workflowdb.WorkflowRunEvaluation, executions []int) error {
	if len(executions) == 0 {
		return nil
	}
	upstream, err := s.judgeClient(ctx, job)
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
func interruptSession(ctx context.Context, upstream *gatewayapi.ClientWithResponses, agent, session string) error {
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
func removeSession(ctx context.Context, upstream *gatewayapi.ClientWithResponses, agent, session string) error {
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
