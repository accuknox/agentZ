package gateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
	"github.com/accuknox/agentz/internal/scope"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// CreateWorkflowEvaluation compares model executions on the same workflow and input.
func (s *Service) CreateWorkflowEvaluation(w http.ResponseWriter, r *http.Request, agentName, workflowName string) {
	var input gatewayapi.WorkflowEvaluationRequest
	if !decodeJSONBody(w, r, &input, false) {
		return
	}
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	definition, err := workflow.Get(r.Context(), s.db, access.namespace, agentName, workflowName)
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
		apiutil.WriteInternalError(w, r, err)
		return
	}
	issues, err := inputworkflow.ValidateValues(raw, definition.Inputs, definition.ArbitraryJson, "inputs")
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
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
		apiutil.WriteError(w, r, apiutil.NewError(
			400,
			"invalid_request",
			"Review the highlighted fields",
			nil,
			fields...,
		))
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
		apiutil.WriteInternalError(w, r, err)
		return
	}
	body, err := json.Marshal(result)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	q := workflowdb.New(s.db)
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
	if errors.Is(err, pgx.ErrNoRows) {
		previous, getErr := q.RunEvaluationGet(r.Context(), workflowdb.RunEvaluationGetParams{
			ID:              input.Id,
			TenantNamespace: access.namespace,
			AgentName:       agentName,
			WorkflowName:    workflowName,
		})
		if getErr != nil {
			apiutil.WriteError(w, r, apiutil.NewError(
				409,
				"conflict",
				"Evaluation ID is already in use",
				nil,
			))
			return
		}
		var original gatewayapi.WorkflowEvaluationRequest
		if err = json.Unmarshal(previous.Request, &original); err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
		canonical, marshalErr := json.Marshal(original)
		if marshalErr != nil {
			apiutil.WriteInternalError(w, r, marshalErr)
			return
		}
		if !bytes.Equal(canonical, request) {
			apiutil.WriteError(w, r, apiutil.NewError(
				409,
				"conflict",
				"Evaluation ID belongs to different settings",
				nil,
			))
			return
		}
		if err = json.Unmarshal(previous.Result, &result); err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
	}
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	for i := range result.Executions {
		if run := result.Executions[i].Run; run != nil {
			result.Executions[i].RunReason = new(run.Message)
		}
		result.Executions[i].Transcript = nil
		result.Executions[i].Run = nil
	}
	apiutil.WriteJSON(w, http.StatusAccepted, result)
}

func (s *Service) validateEvaluationModels(ctx context.Context, namespace, agentName string, models []gatewayapi.EvaluationModel, judge gatewayapi.EvaluationModel) ([]gatewayapi.FieldError, error) {
	resolved, err := s.resolver.resolveAgent(ctx, namespace, agentName)
	if err != nil {
		return nil, err
	}
	ref := resolved.Agent.Spec.SandboxRef
	ns, err := scope.SelectedNamespace(ctx, s.k8sClient, namespace, scope.Selection{
		Scope: ref.Scope,
		Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
		Name:  ref.Name,
	})
	if err != nil {
		return nil, err
	}
	var sandbox agentzv1alpha1.Sandbox
	err = s.k8sClient.Get(ctx, client.ObjectKey{Namespace: ns, Name: ref.Name}, &sandbox)
	if err != nil {
		return nil, err
	}
	configs := append(slices.Clone(models), judge)
	var providers []gatewayapi.OpencodeProvider
	variants := slices.ContainsFunc(configs, func(model gatewayapi.EvaluationModel) bool {
		return model.Variant != nil && *model.Variant != ""
	})
	if variants {
		upstream, err := s.agentClient(ctx, namespace, agentName, s.outboundHTTP)
		if err != nil {
			return nil, apiutil.NewError(503, "model_catalog_unavailable",
				"Could not load the agent's model variants; try again", err)
		}
		catalog, err := upstream.ConfigProvidersWithResponse(ctx, agentName, nil)
		unavailable := err != nil || catalog.JSON200 == nil || catalog.JSON200.Providers == nil
		if unavailable {
			return nil, apiutil.NewError(503, "model_catalog_unavailable",
				"Could not load the agent's model variants; try again", err)
		}
		providers = catalog.JSON200.Providers
	}
	var fields []gatewayapi.FieldError
	for i, model := range configs {
		field := "models"
		if i == len(models) {
			field = "judge"
		}
		available := slices.ContainsFunc(sandbox.Spec.Inference.Models, func(candidate agentzv1alpha1.InferenceModelRef) bool {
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
		available = false
		for _, provider := range providers {
			if provider.Id != model.ProviderId {
				continue
			}
			candidate := provider.Models[model.ModelId]
			if candidate.Variants != nil {
				_, available = (*candidate.Variants)[*model.Variant]
			}
			break
		}
		if !available {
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
	rows, err := workflowdb.New(s.db).RunEvaluationList(r.Context(), workflowdb.RunEvaluationListParams{
		TenantNamespace: access.namespace,
		AgentName:       agentName,
		WorkflowName:    workflowName,
	})
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	results := make([]gatewayapi.WorkflowEvaluationSummary, 0, len(rows))
	for _, row := range rows {
		var result gatewayapi.WorkflowEvaluationSummary
		if err := json.Unmarshal(row, &result); err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
		results = append(results, result)
	}
	apiutil.WriteJSON(w, 200, results)
}

// GetWorkflowEvaluation returns results, with native evidence on request.
func (s *Service) GetWorkflowEvaluation(w http.ResponseWriter, r *http.Request, agentName, workflowName string, id uuid.UUID, params gatewayapi.GetWorkflowEvaluationParams) {
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	transcriptRun := ""
	if params.TranscriptRun != nil {
		transcriptRun = *params.TranscriptRun
	}
	row, err := workflowdb.New(s.db).RunEvaluationView(r.Context(), workflowdb.RunEvaluationViewParams{
		ID:              id,
		TranscriptRun:   transcriptRun,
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
		apiutil.WriteInternalError(w, r, err)
		return
	}
	result.State = gatewayapi.WorkflowEvaluationState(row.State)
	if row.CancelRequested && result.State != gatewayapi.WorkflowEvaluationStateCancelled {
		result.State = gatewayapi.WorkflowEvaluationStateCancelling
	}
	apiutil.WriteJSON(w, 200, result)
}

// DeleteWorkflowEvaluation hides the evaluation while its worker removes owned resources.
func (s *Service) DeleteWorkflowEvaluation(w http.ResponseWriter, r *http.Request, agentName, workflowName string, id uuid.UUID) {
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	err := workflowdb.New(s.db).RunEvaluationRequestDeletion(r.Context(), workflowdb.RunEvaluationRequestDeletionParams{
		ID:              id,
		TenantNamespace: access.namespace,
		AgentName:       agentName,
		WorkflowName:    workflowName,
	})
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// UpdateWorkflowEvaluation judges retained executions with a selected model.
func (s *Service) UpdateWorkflowEvaluation(w http.ResponseWriter, r *http.Request, agentName, workflowName string, id uuid.UUID) {
	var input gatewayapi.UpdateWorkflowEvaluationJSONRequestBody
	if !decodeJSONBody(w, r, &input, false) {
		return
	}
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	q := workflowdb.New(s.db)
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
		apiutil.WriteInternalError(w, r, err)
		return
	}
	if input.Judge == nil || row.State != "completed" {
		apiutil.WriteError(w, r, apiutil.NewError(
			409,
			"conflict",
			"Choose a judge after execution finishes",
			nil,
		))
		return
	}
	fields, err := s.validateEvaluationModels(r.Context(), access.namespace, agentName, nil, *input.Judge)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("validate evaluation models", err))
		return
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			400,
			"invalid_request",
			"Judge is unavailable",
			nil,
			fields...,
		))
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
		apiutil.WriteError(w, r, apiutil.NewError(
			409,
			"no_evidence",
			"No complete transcripts are available to judge",
			nil,
		))
		return
	}
	result.Request.Judge = *input.Judge
	if input.JudgeInstructions != nil {
		result.Request.JudgeInstructions = input.JudgeInstructions
	}
	result.State = gatewayapi.WorkflowEvaluationStateQueued
	result.UpdatedAt = time.Now().UTC()
	result.Message = nil
	body, err := json.Marshal(result)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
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
		apiutil.WriteInternalError(w, r, err)
		return
	}
	if affected == 0 {
		apiutil.WriteError(w, r, apiutil.NewError(
			409,
			"conflict",
			"Evaluation changed. Refresh and try again.",
			nil,
		))
		return
	}
	for i := range result.Executions {
		if run := result.Executions[i].Run; run != nil {
			result.Executions[i].RunReason = new(run.Message)
		}
		result.Executions[i].Transcript = nil
		result.Executions[i].Run = nil
	}
	apiutil.WriteJSON(w, 200, result)
}

func (s *Service) runEvaluations(ctx context.Context, cleanup bool) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	q := workflowdb.New(s.db)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		job, err := q.RunEvaluationClaim(ctx, workflowdb.RunEvaluationClaimParams{
			LeaseToken: uuid.NewString(),
			Cleanup:    cleanup,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			slog.ErrorContext(ctx, "claim workflow evaluation", "error", err)
			continue
		}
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
		var result gatewayapi.WorkflowEvaluation
		if err = json.Unmarshal(job.Result, &result); err != nil {
			slog.ErrorContext(ctx, "decode workflow evaluation", "error", err)
			continue
		}
		step, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			if cleanup {
				return
			}
			poll := time.NewTicker(time.Second)
			defer poll.Stop()
			for {
				select {
				case <-step.Done():
					return
				case <-poll.C:
					requested, err := q.RunEvaluationStopped(step, job.ID)
					if err != nil || requested.CancelRequested || requested.DeleteRequested {
						cancel()
						return
					}
				}
			}
		}()
		err = s.advanceEvaluation(step, job, &result)
		cancel()
		<-done
		if ctx.Err() != nil {
			return
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			slog.ErrorContext(ctx, "advance workflow evaluation", "id", job.ID, "error", err)
			result.Message = new("Could not reach the agent. Retrying…")
		}
		result.UpdatedAt = time.Now().UTC()
		body, err := json.Marshal(result)
		if err != nil {
			slog.ErrorContext(ctx, "encode workflow evaluation", "error", err)
			continue
		}
		_, err = q.RunEvaluationSave(ctx, workflowdb.RunEvaluationSaveParams{
			ID:         job.ID,
			LeaseToken: job.LeaseToken,
			Result:     body,
			State:      string(result.State),
			Release:    true,
		})
		if err != nil {
			slog.ErrorContext(ctx, "save workflow evaluation", "error", err)
		}
	}
}

func (s *Service) advanceEvaluation(ctx context.Context, job workflowdb.WorkflowRunEvaluation, result *gatewayapi.WorkflowEvaluation) error {
	result.State = gatewayapi.WorkflowEvaluationStateRunning
	result.Message = nil
	if job.CancelRequested {
		return s.cancelEvaluation(ctx, job, result)
	}
	access := resourceAccess{
		claims: gatewayClaims{
			UserID:         job.OwnerID,
			OrganizationID: job.OrganizationID,
			WorkspaceID:    job.WorkspaceID,
		},
		workspaceID: job.WorkspaceID,
		operation:   authorization.OperationUseSharedAgent,
	}
	effective, err := authorization.New(s.queries).Resolve(ctx, authorization.Subject{
		UserID:         job.OwnerID,
		OrganizationID: job.OrganizationID,
	})
	if err != nil {
		return err
	}
	access.effective = effective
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
	ctx, cancel := context.WithCancel(ctx)
	var judges sync.WaitGroup
	defer func() {
		cancel()
		judges.Wait()
	}()
	// Only this coordinator changes the evaluation. Judges own execution copies
	// and return them after their sessions have been stopped and deleted.
	finished := make(chan evaluationJudgeResult, result.Request.Concurrency)
	active := make(map[int]bool)
	evaluation := gatewayapi.WorkflowEvaluation{
		Id:       result.Id,
		Workflow: result.Workflow,
		Request:  result.Request,
	}
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	q := workflowdb.New(s.db)
	// Keep completed judgments durable before admitting another workflow. The
	// same checkpoint publishes live progress without releasing the lease.
	checkpoint := func() error {
		result.UpdatedAt = time.Now().UTC()
		body, err := json.Marshal(result)
		if err != nil {
			return err
		}
		saved, err := q.RunEvaluationSave(ctx, workflowdb.RunEvaluationSaveParams{
			ID:         job.ID,
			LeaseToken: job.LeaseToken,
			Result:     body,
			State:      string(result.State),
			Release:    false,
		})
		if err != nil {
			return err
		}
		if saved == 0 {
			return errors.New("evaluation lease was lost")
		}
		return nil
	}
	for {
		if err := s.advanceEvaluationRuns(ctx, job, result); err != nil {
			return err
		}
		// Judgments can finish before the cohort; scores wait for all run metrics.
		scoreEvaluation(result)
		var pending, ready bool
		for _, execution := range result.Executions {
			switch execution.State {
			case gatewayapi.EvaluationExecutionStateQueued, gatewayapi.EvaluationExecutionStateRunning:
				pending = true
			case gatewayapi.EvaluationExecutionStateJudging:
				pending, ready = true, true
			}
		}
		if !pending {
			result.State = gatewayapi.WorkflowEvaluationStateCompleted
			return nil
		}
		if !ready {
			return nil
		}
		if err := checkpoint(); err != nil {
			return err
		}
		for i, execution := range result.Executions {
			if execution.State != gatewayapi.EvaluationExecutionStateJudging || active[i] {
				continue
			}
			if len(active) >= result.Request.Concurrency {
				break
			}
			active[i] = true
			judges.Go(func() {
				step, cancel := context.WithTimeout(ctx, 2*time.Minute)
				defer cancel()
				err := s.judgeEvaluation(step, job.TenantNamespace, &evaluation, &execution)
				finished <- evaluationJudgeResult{index: i, execution: execution, err: err}
			})
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
		case judgment := <-finished:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			delete(active, judgment.index)
			execution := judgment.execution
			execution.State = gatewayapi.EvaluationExecutionStateCompleted
			if judgment.err != nil {
				slog.WarnContext(
					ctx,
					"judge workflow execution",
					"run", execution.RunName,
					"error", judgment.err,
				)
				execution.State = gatewayapi.EvaluationExecutionStateError
				execution.Message = new("Judging failed. Retry with a judge that supports the full transcript.")
			}
			result.Executions[judgment.index] = execution
			scoreEvaluation(result)
			if err := checkpoint(); err != nil {
				return err
			}
		}
	}
}

type evaluationJudgeResult struct {
	index     int
	execution gatewayapi.EvaluationExecution
	err       error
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
		runKey := client.ObjectKey{
			Namespace: job.TenantNamespace,
			Name:      execution.RunName,
		}
		err := s.k8sClient.Get(ctx, runKey, &run)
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
			run = agentzv1alpha1.WorkflowRun{
				ObjectMeta: metav1.ObjectMeta{
					Name:      execution.RunName,
					Namespace: job.TenantNamespace,
					Labels:    map[string]string{agentzv1alpha1.WorkflowRunLabelEvaluation: result.Id.String()},
				},
				Spec: agentzv1alpha1.WorkflowRunSpec{
					AgentName:      job.AgentName,
					WorkflowName:   job.WorkflowName,
					Model:          model,
					Definition:     &apiextensionsv1.JSON{Raw: definition},
					Inputs:         apiextensionsv1.JSON{Raw: inputs},
					TimeoutSeconds: result.Request.TimeoutSeconds,
				},
			}
			if err = s.k8sClient.Create(ctx, &run); err != nil && !apierrors.IsAlreadyExists(err) {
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
		execution.RunStatus = new(gatewayapi.WorkflowRunStatus(run.Status.Phase))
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
		err = s.collectEvaluationTranscript(ctx, job.TenantNamespace, job.AgentName, execution)
		if err != nil {
			if ctx.Err() != nil {
				return err
			}
			if run.Status.CompletedAt != nil && time.Since(run.Status.CompletedAt.Time) < 2*time.Minute {
				continue
			}
			slog.WarnContext(ctx, "collect evaluation transcript", "run", run.Name, "error", err)
			execution.State = gatewayapi.EvaluationExecutionStateError
			active--
			execution.Message = new("The complete execution transcript is unavailable.")
			continue
		}
		execution.State = gatewayapi.EvaluationExecutionStateJudging
	}
	return nil
}

// deleteEvaluation runs after the execution worker releases its lease. Keep the
// cleanup record until every owned resource is gone so retries survive crashes.
func (s *Service) deleteEvaluation(ctx context.Context, job workflowdb.WorkflowRunEvaluation) error {
	var runs agentzv1alpha1.WorkflowRunList
	err := s.k8sClient.List(ctx, &runs, client.InNamespace(job.TenantNamespace), client.MatchingLabels{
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
		if err := s.k8sClient.Delete(ctx, run); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	// Finalizers abort run sessions before removing them. Wait for them before
	// sweeping judge sessions, including any left by a crashed worker.
	if len(runs.Items) > 0 {
		return nil
	}
	upstream, err := s.agentClient(ctx, job.TenantNamespace, job.AgentName, s.outboundHTTP)
	if err != nil {
		return err
	}
	params := gatewayapi.V2SessionListParams{
		Limit:  new(float32(100)),
		Search: new("Judge workflow execution"),
	}
	for {
		page, err := upstream.V2SessionListWithResponse(ctx, job.AgentName, &params)
		if err != nil {
			return err
		}
		if page.JSON200 == nil {
			return fmt.Errorf("list evaluation sessions: HTTP %d", page.StatusCode())
		}
		for _, item := range page.JSON200.Data {
			session, err := upstream.SessionGetWithResponse(ctx, job.AgentName, item.Id, nil)
			if err != nil {
				return err
			}
			if session.StatusCode() == http.StatusNotFound {
				continue
			}
			if session.JSON200 == nil {
				return fmt.Errorf("read evaluation session: HTTP %d", session.StatusCode())
			}
			foreignSession := session.JSON200.Metadata == nil ||
				(*session.JSON200.Metadata)["agentz.evaluation_id"] != job.ID.String()
			if foreignSession {
				continue
			}
			stopped, err := upstream.SessionAbortWithResponse(ctx, job.AgentName, item.Id, nil)
			if err != nil {
				return err
			}
			if stopped.StatusCode() != http.StatusOK && stopped.StatusCode() != http.StatusNotFound {
				return fmt.Errorf("abort evaluation session: HTTP %d", stopped.StatusCode())
			}
			deleted, err := upstream.SessionDeleteWithResponse(ctx, job.AgentName, item.Id, nil)
			if err != nil {
				return err
			}
			if deleted.StatusCode() != http.StatusOK && deleted.StatusCode() != http.StatusNotFound {
				return fmt.Errorf("delete evaluation session: HTTP %d", deleted.StatusCode())
			}
		}
		params.Cursor = page.JSON200.Cursor.Next
		if params.Cursor == nil {
			break
		}
	}
	_, err = workflowdb.New(s.db).RunEvaluationDelete(ctx, workflowdb.RunEvaluationDeleteParams{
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
		case gatewayapi.EvaluationExecutionStateCompleted, gatewayapi.EvaluationExecutionStateError, gatewayapi.EvaluationExecutionStateCancelled:
			continue
		case gatewayapi.EvaluationExecutionStateJudging:
			execution.State = gatewayapi.EvaluationExecutionStateCancelled
			continue
		}
		var run agentzv1alpha1.WorkflowRun
		runKey := client.ObjectKey{
			Namespace: job.TenantNamespace,
			Name:      execution.RunName,
		}
		err := s.k8sClient.Get(ctx, runKey, &run)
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
			execution.Message = new("Run identity changed; cancellation skipped.")
			continue
		}
		if err = s.k8sClient.Delete(ctx, &run); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		pending = true
	}
	if !pending {
		result.State = gatewayapi.WorkflowEvaluationStateCancelled
	}
	return nil
}

// evaluationTaskMetadata follows the native task tool's metadata contract.
// The raw metadata is retained separately, including fields not used here.
type evaluationTaskMetadata struct {
	SessionID string `json:"sessionId"`
}

func (s *Service) collectEvaluationTranscript(ctx context.Context, namespace, agent string, execution *gatewayapi.EvaluationExecution) error {
	httpClient := *s.outboundHTTP
	httpClient.Timeout = 30 * time.Second
	upstream, err := s.agentClient(ctx, namespace, agent, &httpClient)
	if err != nil {
		return err
	}
	statuses, err := upstream.SessionStatusWithResponse(ctx, agent, nil)
	if err != nil {
		return err
	}
	if statuses.JSON200 == nil {
		return fmt.Errorf("read session status: HTTP %d", statuses.StatusCode())
	}
	sessions := []string{*execution.SessionId}
	seen := map[string]bool{*execution.SessionId: true}
	transcript := []gatewayapi.EvaluationTranscriptSession{}
	var tokens float64
	var calls int
	var started, completed int64
	for index := 0; index < len(sessions); index++ {
		id := sessions[index]
		if status, exists := (*statuses.JSON200)[id]; exists {
			kind, err := status.Discriminator()
			if err != nil {
				return err
			}
			if kind != "idle" {
				return fmt.Errorf("session %s is still active", id)
			}
		}
		session, err := upstream.SessionGetWithResponse(ctx, agent, id, nil)
		if err != nil {
			return err
		}
		if session.JSON200 == nil {
			return fmt.Errorf("read session: HTTP %d", session.StatusCode())
		}
		children, err := upstream.SessionChildrenWithResponse(ctx, agent, id, nil)
		if err != nil {
			return err
		}
		if children.JSON200 == nil {
			return fmt.Errorf("read delegated sessions: HTTP %d", children.StatusCode())
		}
		for _, child := range *children.JSON200 {
			if !seen[child.Id] {
				seen[child.Id] = true
				sessions = append(sessions, child.Id)
			}
		}
		// Omitting limit retrieves all pages in the native session service.
		messages, err := upstream.SessionMessagesWithResponse(ctx, agent, id, nil)
		if err != nil {
			return err
		}
		if messages.JSON200 == nil {
			return fmt.Errorf("read transcript: HTTP %d", messages.StatusCode())
		}
		if len(*messages.JSON200) == 0 {
			return fmt.Errorf("session %s has no transcript", id)
		}
		transcript = append(transcript, gatewayapi.EvaluationTranscriptSession{
			SessionId: id,
			Session:   *session.JSON200,
			Messages:  *messages.JSON200,
		})
		answered := false
		for _, message := range *messages.JSON200 {
			role, err := message.Info.Discriminator()
			if err != nil {
				return err
			}
			if role == "user" && index == 0 {
				user, err := message.Info.AsOpencodeUserMessage()
				if err != nil {
					return err
				}
				if started == 0 || user.Time.Created < started {
					started = user.Time.Created
				}
			}
			if role != "assistant" {
				continue
			}
			info, err := message.Info.AsOpencodeAssistantMessage()
			if err != nil {
				return err
			}
			if info.Time.Completed == nil {
				return errors.New("assistant response is incomplete")
			}
			answered = true
			// A resumed task can have earlier history. Keep it as evidence without
			// charging this execution for work completed before its first prompt.
			if int64(info.Time.Created) < started {
				continue
			}
			completed = max(completed, int64(*info.Time.Completed))
			tokens += float64(info.Tokens.Input) + float64(info.Tokens.Output) +
				float64(info.Tokens.Reasoning) + float64(info.Tokens.Cache.Read) +
				float64(info.Tokens.Cache.Write)
			for _, part := range message.Parts {
				kind, err := part.Discriminator()
				if err != nil {
					return err
				}
				if kind != "tool" {
					continue
				}
				tool, err := part.AsOpencodeToolPart()
				if err != nil {
					return err
				}
				state, err := tool.State.Discriminator()
				if err != nil {
					return err
				}
				if state != "completed" && state != "error" {
					return fmt.Errorf("tool %s is incomplete", tool.CallID)
				}
				if tool.Tool != "get_workflow" && tool.Tool != "set_workflowrun_status" {
					calls++
				}
				if tool.Tool != "task" || state != "completed" {
					continue
				}
				task, err := tool.State.AsOpencodeToolStateCompleted()
				if err != nil {
					return err
				}
				raw, err := json.Marshal(task.Metadata)
				if err != nil {
					return err
				}
				var metadata evaluationTaskMetadata
				if err = json.Unmarshal(raw, &metadata); err != nil {
					return err
				}
				if metadata.SessionID != "" && !seen[metadata.SessionID] {
					seen[metadata.SessionID] = true
					sessions = append(sessions, metadata.SessionID)
				}
			}
		}
		if !answered {
			return fmt.Errorf("session %s has no completed response", id)
		}
	}
	if started == 0 || completed < started {
		return errors.New("execution timestamps are unavailable")
	}
	// The native runtime substitutes zero for missing provider usage. Zero
	// tokens cannot establish completeness, so leave that metric unavailable.
	execution.Transcript = &transcript
	execution.ToolCalls = &calls
	execution.DurationSeconds = new(float64(completed-started) / 1000)
	if tokens > 0 {
		execution.Tokens = &tokens
	}
	return nil
}

type evaluationJudgeInput struct {
	Workflow  gatewayapi.Workflow             `json:"workflow"`
	Inputs    *gatewayapi.JSONValue           `json:"inputs"`
	Execution *gatewayapi.EvaluationExecution `json:"execution"`
}

type evaluationJudgePrompt struct {
	Instructions string
	Evidence     string
}

func (s *Service) judgeEvaluation(ctx context.Context, namespace string, evaluation *gatewayapi.WorkflowEvaluation, execution *gatewayapi.EvaluationExecution) error {
	httpClient := *s.outboundHTTP
	httpClient.Timeout = 110 * time.Second
	upstream, err := s.agentClient(ctx, namespace, evaluation.Workflow.AgentName, &httpClient)
	if err != nil {
		return err
	}
	judge := evaluation.Request.Judge
	permissions := gatewayapi.OpencodePermissionRuleset{
		{Permission: "*", Pattern: "*", Action: gatewayapi.OpencodePermissionActionDeny},
		{
			Permission: "StructuredOutput",
			Pattern:    "*",
			Action:     gatewayapi.OpencodePermissionActionAllow,
		},
	}
	session, err := upstream.SessionCreateWithResponse(ctx, evaluation.Workflow.AgentName, nil, gatewayapi.SessionCreateJSONRequestBody{
		Title:    new("Judge workflow execution"),
		Metadata: &map[string]any{"agentz.evaluation_id": evaluation.Id.String()},
		Model: &gatewayapi.OpencodeModelRef{
			ProviderID: judge.ProviderId,
			Id:         judge.ModelId,
		},
		Permission: &permissions,
	})
	if err != nil {
		return err
	}
	if session.JSON200 == nil {
		return fmt.Errorf("create judge session: HTTP %d", session.StatusCode())
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		stopped, err := upstream.SessionAbortWithResponse(cleanup, evaluation.Workflow.AgentName, session.JSON200.Id, nil)
		if err != nil || stopped.StatusCode() != http.StatusOK {
			slog.WarnContext(cleanup, "abort judge session", "error", err)
			return
		}
		deleted, err := upstream.SessionDeleteWithResponse(cleanup, evaluation.Workflow.AgentName, session.JSON200.Id, nil)
		if err != nil || deleted.StatusCode() != http.StatusOK {
			slog.WarnContext(cleanup, "delete judge session", "error", err)
		}
	}()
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
	var outputSchema gatewayapi.OpencodeJSONSchema
	if err = json.Unmarshal(raw, &outputSchema); err != nil {
		return err
	}
	var format gatewayapi.OpencodeOutputFormat
	err = format.FromOpencodeOutputFormatJsonSchema(gatewayapi.OpencodeOutputFormatJsonSchema{
		Type:       gatewayapi.OpencodeOutputFormatJsonSchemaTypeJsonSchema,
		Schema:     outputSchema,
		RetryCount: new(1),
	})
	if err != nil {
		return err
	}
	raw, err = json.Marshal(evaluationJudgeInput{
		Workflow:  evaluation.Workflow,
		Inputs:    evaluation.Request.Inputs,
		Execution: execution,
	})
	if err != nil {
		return err
	}
	var prompt bytes.Buffer
	data := evaluationJudgePrompt{Evidence: string(raw)}
	if evaluation.Request.JudgeInstructions != nil {
		data.Instructions = strings.TrimSpace(*evaluation.Request.JudgeInstructions)
	}
	err = gatewayPrompts.ExecuteTemplate(&prompt, "workflow-evaluation.tmpl", data)
	if err != nil {
		return err
	}

	compacted := false
	for attempt := range 2 {
		var part gatewayapi.OpencodePromptPartInput
		err = part.FromOpencodeTextPartInput(gatewayapi.OpencodeTextPartInput{
			Type: gatewayapi.OpencodeTextPartInputTypeText,
			Text: prompt.String(),
		})
		if err != nil {
			return err
		}
		messageID := fmt.Sprintf(
			"msg_%012x%s", (time.Now().UnixMilli()<<12)&0xffffffffffff, rand.Text()[:14],
		)
		response, err := upstream.SessionPromptWithResponse(
			ctx, evaluation.Workflow.AgentName, session.JSON200.Id, nil,
			gatewayapi.SessionPromptJSONRequestBody{
				MessageID: &messageID,
				Format:    &format,
				Parts:     []gatewayapi.OpencodePromptPartInput{part},
				Variant:   judge.Variant,
				Model: &gatewayapi.OpencodePromptModel{
					ProviderID: judge.ProviderId,
					ModelID:    judge.ModelId,
				},
			},
		)
		if err != nil {
			return err
		}
		if response.JSON200 == nil || response.JSON200.Info.Error != nil {
			return errors.New("judge returned no valid response")
		}
		// Native compaction creates a new user message before replay or continuation.
		// Retain this context detail without changing the judgment or its score.
		compacted = compacted || response.JSON200.Info.ParentID != messageID
		execution.JudgeContextCompacted = &compacted
		if compacted && response.JSON200.Info.Structured == nil && attempt == 0 {
			// Native continuation drops the structured-output format. Restore it in
			// the same session so the judge can finish using its compacted context.
			prompt.Reset()
			err = gatewayPrompts.ExecuteTemplate(&prompt, "workflow-evaluation-resume", data)
			if err != nil {
				return err
			}
			continue
		}
		if err = schema.VisitJSON(response.JSON200.Info.Structured); err != nil {
			return fmt.Errorf("validate judgment: %w", err)
		}
		raw, err = json.Marshal(response.JSON200.Info.Structured)
		if err != nil {
			return err
		}
		var judgment gatewayapi.EvaluationJudgment
		if err = json.Unmarshal(raw, &judgment); err != nil {
			return err
		}
		execution.Judgment = &judgment
		return nil
	}
	return errors.New("judge did not return a judgment")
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
			evaluation.References = &gatewayapi.EvaluationReferences{
				Tokens:    medians[0],
				ToolCalls: medians[1],
			}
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
		failed := *execution.RunStatus != gatewayapi.WorkflowRunStatusSucceeded ||
			execution.Judgment.Correctness < 3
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
