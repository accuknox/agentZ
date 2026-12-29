package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/gateway/workflow"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/steps"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// LocalEvaluations executes one candidate at a time on behalf of the coordinator.
type LocalEvaluations struct {
	pb.UnimplementedEvaluationsServer
	runs *workflows
}

// HostedEvaluations binds evaluation runs to a Hosted namespace.
func HostedEvaluations(target configuration.Target, namespace string, local agentexec.Local) *LocalEvaluations {
	return &LocalEvaluations{
		runs: &workflows{
			scopedTarget: hostedTarget(target, namespace, metav1.OwnerReference{}),
			local:        local,
		},
	}
}

func (s *LocalEvaluations) open(ctx context.Context, agt *api.Agent) (gatewayapi.ClientWithResponsesInterface, error) {
	return s.runs.local.Open(ctx, agentexec.Target{
		Namespace: agt.Namespace,
		Agent:     agt.Name,
		AgentUID:  string(agt.UID),
	})
}

// Check refuses models, variants or a workflow revision the agent cannot use.
func (s *LocalEvaluations) Check(ctx context.Context, req *pb.EvaluationCheck) (*emptypb.Empty, error) {
	agt, err := s.runs.boundAgent(ctx, req.GetAgent())
	if err != nil {
		return nil, err
	}
	sandbox, err := s.runs.sandbox(ctx, agt)
	if err != nil {
		return nil, err
	}
	if req.WorkflowName != "" {
		active, err := inputworkflow.ActiveDefinition(ctx, s.runs.Reader, agt.Namespace, agt.Name, req.WorkflowName)
		if err != nil {
			return nil, workflowError(err)
		}
		if active.Spec.Revision != req.Revision || !metav1.IsControlledBy(active, agt) {
			return nil, status.Error(codes.Aborted, "Wait for the workflow to finish publishing and try again")
		}
		if s.runs.objects != nil {
			graph, err := s.runs.objects.Get(ctx, inputworkflow.CurrentRevision(active))
			if err != nil {
				return nil, err
			}
			if err := s.runs.checkSkills(ctx, agt, graph); err != nil {
				return nil, err
			}
		}
	}
	sandboxModels, err := AgentModelCatalog(ctx, s.runs.Reader, sandbox)
	if err != nil {
		return nil, workflowError(err)
	}
	err = s.runs.local.Wake(ctx, agt.Namespace, agt.Name, true)
	if err != nil && !errors.Is(err, agentexec.ErrAsleep) {
		return nil, err
	}
	configs := make([]gatewayapi.EvaluationModel, len(req.ModelsJson)+1)
	for i, raw := range append(req.ModelsJson, req.JudgeJson) {
		if err := json.Unmarshal(raw, &configs[i]); err != nil {
			return nil, err
		}
	}
	var catalog []gatewayapi.OpencodeModelInfo
	variants := slices.ContainsFunc(configs, func(model gatewayapi.EvaluationModel) bool {
		return ptr.Deref(model.Variant, "") != ""
	})
	if variants {
		const unavailable = "Could not load the agent's model variants. Try again"
		upstream, err := s.open(ctx, agt)
		if err != nil {
			return nil, status.Error(codes.Unavailable, unavailable)
		}
		response, err := upstream.ModelListWithResponse(ctx, agt.Name, nil)
		if err != nil || response.JSON200 == nil {
			return nil, status.Error(codes.Unavailable, unavailable)
		}
		catalog = response.JSON200.Data
	}
	var fields []gatewayapi.FieldError
	for i, model := range configs {
		field := "models"
		if i == len(req.ModelsJson) {
			field = "judge"
		}
		available := slices.ContainsFunc(sandboxModels, func(candidate gatewayapi.AgentModelCatalogEntry) bool {
			return candidate.ProviderId == model.ProviderId && candidate.ModelId == model.ModelId
		})
		if !available {
			fields = append(fields, gatewayapi.FieldError{
				Field:   field,
				Message: model.Label + " is not available to this agent",
			})
			continue
		}
		variant := ptr.Deref(model.Variant, "")
		if variant == "" {
			continue
		}
		offered := false
		for _, candidate := range catalog {
			if candidate.ProviderID != model.ProviderId || candidate.Id != model.ModelId {
				continue
			}
			offered = slices.ContainsFunc(candidate.Variants, func(offer gatewayapi.OpencodeModelVariant) bool {
				return offer.Id == variant
			})
			if offered {
				break
			}
		}
		if !offered {
			fields = append(fields, gatewayapi.FieldError{
				Field:   field,
				Message: model.Label + " does not offer variant " + variant,
			})
		}
	}
	if len(fields) > 0 {
		return nil, invalidWorkflow("Review the highlighted fields", fields)
	}
	return &emptypb.Empty{}, nil
}

// Candidate streams the execution of one candidate in chunks.
func (s *LocalEvaluations) Candidate(req *pb.EvaluationCandidate, stream pb.Evaluations_CandidateServer) error {
	execution, uid, err := s.Advance(stream.Context(), req)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(execution)
	if err != nil {
		return err
	}
	for chunk := range slices.Chunk(raw, interactiveChunk) {
		if err := stream.Send(&pb.CandidateEvidence{Uid: uid, ExecutionJson: chunk}); err != nil {
			return err
		}
	}
	return nil
}

func (s *LocalEvaluations) ownsCandidate(ctx context.Context, run *api.WorkflowRun, agt *api.Agent, id, name, uid string) (bool, error) {
	labeled := id != "" && run.Labels[api.WorkflowRunLabelEvaluation] == id && (uid == "" || string(run.UID) == uid)
	if !labeled || run.Spec.WorkflowName != name {
		return false, nil
	}
	return inputworkflow.BelongsTo(ctx, s.runs.Reader, run, agt)
}

// Advance starts the run of a candidate once and reports its execution. It
// returns the UID of the run it read.
func (s *LocalEvaluations) Advance(ctx context.Context, req *pb.EvaluationCandidate) (*gatewayapi.EvaluationExecution, string, error) {
	agt, err := s.runs.boundAgent(ctx, req.GetAgent())
	if err != nil {
		return nil, "", err
	}
	execution := &gatewayapi.EvaluationExecution{
		RunName: req.Name,
		State:   gatewayapi.EvaluationExecutionStateRunning,
	}
	if err := json.Unmarshal(req.ModelJson, &execution.Model); err != nil {
		return nil, "", err
	}
	model := &api.WorkflowRunModel{
		ProviderID: execution.Model.ProviderId,
		ModelID:    execution.Model.ModelId,
		Variant:    ptr.Deref(execution.Model.Variant, ""),
	}
	run := &api.WorkflowRun{}
	key := client.ObjectKey{Namespace: agt.Namespace, Name: req.Name}
	err = s.runs.Get(ctx, key, run)
	if apierrors.IsNotFound(err) && req.Uid == "" && req.Revision != "" {
		active, errRead := inputworkflow.ActiveDefinition(ctx, s.runs.Reader, agt.Namespace, agt.Name, req.WorkflowName)
		if errRead != nil {
			return nil, "", workflowError(errRead)
		}
		if !metav1.IsControlledBy(active, agt) {
			return nil, "", status.Error(codes.Aborted, "workflow owner changed")
		}
		run = &api.WorkflowRun{
			ObjectMeta: metav1.ObjectMeta{
				Name:            req.Name,
				Namespace:       agt.Namespace,
				Labels:          map[string]string{api.WorkflowRunLabelEvaluation: req.EvaluationId},
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(active, api.SchemeGroupVersion.WithKind("Workflow"))},
			},
			Spec: api.WorkflowRunSpec{
				AgentName:      agt.Name,
				WorkflowName:   req.WorkflowName,
				Model:          model,
				Inputs:         apiextensionsv1.JSON{Raw: req.InputsJson},
				TimeoutSeconds: req.TimeoutSeconds,
				Revision:       req.Revision,
			},
		}
		err = s.runs.Create(ctx, run)
		if apierrors.IsAlreadyExists(err) {
			err = s.runs.Get(ctx, key, run)
		}
	}
	if apierrors.IsNotFound(err) {
		execution.State = gatewayapi.EvaluationExecutionStateError
		execution.Message = new("Workflow run is no longer available. Its outcome is unknown.")
		return execution, req.Uid, nil
	}
	if err != nil {
		return nil, "", workflowError(err)
	}
	sameModel := run.Spec.Model != nil && *run.Spec.Model == *model
	owned, err := s.ownsCandidate(ctx, run, agt, req.EvaluationId, req.WorkflowName, req.Uid)
	if err != nil {
		return nil, "", err
	}
	if !sameModel || !owned {
		execution.State = gatewayapi.EvaluationExecutionStateError
		execution.Message = new("Workflow run does not belong to this evaluation.")
		return execution, req.Uid, nil
	}
	uid := string(run.UID)
	execution.RunStatus = new(workflow.RunStatus(run.Status.Phase))
	if !run.Status.Phase.Terminal() {
		return execution, uid, nil
	}
	detail := workflow.RunDetail(run)
	execution.Run = &detail
	execution.RunReason = new(detail.Message)
	if run.Status.SessionID == "" {
		execution.State = gatewayapi.EvaluationExecutionStateError
		execution.Message = new("The run ended before a transcript was recorded.")
		return execution, uid, nil
	}
	execution.SessionId = &run.Status.SessionID
	runSteps, err := s.finishedSteps(ctx, run)
	if err == nil {
		if err := s.runs.local.Wake(ctx, agt.Namespace, agt.Name, false); err != nil {
			return nil, "", err
		}
		upstream, openErr := s.open(ctx, agt)
		if openErr != nil {
			return nil, "", openErr
		}
		err = CollectEvaluationTranscript(ctx, upstream, agt.Name, execution)
	}
	if err != nil {
		recent := run.Status.CompletedAt != nil && time.Since(run.Status.CompletedAt.Time) < 2*time.Minute
		if recent {
			return execution, uid, nil
		}
		slog.WarnContext(ctx, "collect evaluation execution", "run", run.Name, "error", err)
		execution.State = gatewayapi.EvaluationExecutionStateError
		execution.Message = new("The complete execution record is unavailable.")
		return execution, uid, nil
	}
	CountStepTokens(execution, runSteps)
	execution.State = gatewayapi.EvaluationExecutionStateJudging
	return execution, uid, nil
}

// Remove deletes the runs of an evaluation and reports whether they are gone.
func (s *LocalEvaluations) Remove(ctx context.Context, req *pb.EvaluationCleanup) (*pb.EvaluationRemoval, error) {
	agt, err := s.runs.boundAgent(ctx, req.GetAgent())
	if err != nil {
		return nil, err
	}
	result := &pb.EvaluationRemoval{Complete: true}
	for name, uid := range req.Runs {
		var run api.WorkflowRun
		err := s.runs.Get(ctx, client.ObjectKey{Namespace: agt.Namespace, Name: name}, &run)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		owned, err := s.ownsCandidate(ctx, &run, agt, req.EvaluationId, req.WorkflowName, uid)
		if err != nil {
			return nil, err
		}
		if !owned {
			continue
		}
		result.Complete = false
		if run.DeletionTimestamp.IsZero() {
			foreground := client.PropagationPolicy(metav1.DeletePropagationForeground)
			err = s.runs.Target.Delete(ctx, &run, client.Preconditions{UID: &run.UID}, foreground)
			if client.IgnoreNotFound(err) != nil {
				return nil, err
			}
		}
	}
	return result, nil
}

// finishedSteps returns a run's steps once every one has finished. A canceled
// step can report its tokens after the run ends.
func (s *LocalEvaluations) finishedSteps(ctx context.Context, run *api.WorkflowRun) ([]gatewayapi.RunStep, error) {
	child, err := steps.ForWorkflow(ctx, s.runs.Reader, run)
	if err != nil || child == nil {
		return nil, err
	}
	batches, err := steps.Batches(ctx, s.runs.Reader, child)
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

// CollectEvaluationTranscript reads the finished session after OpenCode stops working on it.
func CollectEvaluationTranscript(ctx context.Context, upstream gatewayapi.ClientWithResponsesInterface, agent string, execution *gatewayapi.EvaluationExecution) error {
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
	var calls int
	partial := false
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
			made, lost, err := toolCalls(info, run.Sessions)
			if err != nil {
				return err
			}
			calls += made
			partial = partial || lost
		}
		if !answered {
			return fmt.Errorf("session %s has no completed response", item.ID)
		}
	}
	if run.Started == 0 || run.Completed < run.Started {
		return errors.New("execution timestamps are unavailable")
	}
	// Neither zero tokens nor a partial total establishes completeness, so leave
	// that metric unavailable.
	execution.Transcript = &transcript
	execution.ToolCalls = &calls
	execution.DurationSeconds = new((run.Completed - run.Started) / 1000)
	if run.Tokens > 0 && !partial {
		execution.Tokens = &run.Tokens
	}
	return nil
}

// toolCalls counts the finished tool calls of info that the model chose to
// make, and reports whether one left behind a session that was not collected.
func toolCalls(info gatewayapi.OpencodeSessionMessageAssistant, sessions []inputworkflow.ExecutionSession) (int, bool, error) {
	// Workflow bookkeeping is not work the model chose to do.
	bookkeeping := []string{"get_workflow", "set_workflowrun_status", "report_progress"}
	calls, partial := 0, false
	for _, content := range info.Content {
		kind, err := content.Discriminator()
		if err != nil {
			return 0, false, err
		}
		if kind != "tool" {
			continue
		}
		tool, err := content.AsOpencodeSessionMessageAssistantTool()
		if err != nil {
			return 0, false, err
		}
		state, err := tool.State.Discriminator()
		if err != nil {
			return 0, false, err
		}
		if state != "completed" && state != "error" {
			return 0, false, fmt.Errorf("tool %s is incomplete", tool.Id)
		}
		if !slices.Contains(bookkeeping, tool.Name) {
			calls++
		}
		if tool.Name != "subagent" || state != "error" {
			continue
		}
		failed, err := tool.State.AsOpencodeSessionMessageToolStateError()
		if err != nil {
			return 0, false, err
		}
		if failed.Metadata == nil {
			continue
		}
		// An interrupted call can leave behind a child that used tokens.
		child, _ := (*failed.Metadata)["sessionID"].(string)
		collected := slices.ContainsFunc(sessions, func(session inputworkflow.ExecutionSession) bool {
			return session.ID == child
		})
		partial = partial || child != "" && !collected
	}
	return calls, partial, nil
}

// CountStepTokens charges an execution for its steps, which report the tokens
// they used outside the run's sessions.
func CountStepTokens(execution *gatewayapi.EvaluationExecution, runSteps []gatewayapi.RunStep) {
	var used float64
	reported := false
	for _, step := range runSteps {
		if step.Tokens != nil {
			reported = true
			used += float64(*step.Tokens)
			continue
		}
		ran := step.StartedAt != nil || step.Status == gatewayapi.StepStatusSucceeded
		if step.Kind == api.StepKindSubagent && ran {
			// A partial total would give the candidate an undeserved efficiency score.
			execution.Tokens = nil
		}
	}
	if !reported {
		return
	}
	execution.StepTokens = &used
	if execution.Tokens != nil {
		execution.Tokens = new(*execution.Tokens + used)
	}
}
