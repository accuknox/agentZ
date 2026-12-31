package gateway

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/steps"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

//go:embed prompts/step-results.md
var stepResultsInstruction string

// failureGrace lets failures that finish close together share one early
// continuation.
const failureGrace = 10 * time.Second

func (s *Service) activateSteps(ctx context.Context, run *agentzv1alpha1.StepRun) error {
	if run.Status.Active {
		return nil
	}
	patch := ctrlclient.MergeFromWithOptions(run.DeepCopy(), ctrlclient.MergeFromWithOptimisticLock{})
	run.Status.Active = true
	run.Status.IdleSince = nil
	return s.kube.client.Status().Patch(ctx, run, patch)
}

// receiveChatSteps records that a wait or cancel tool call is returning the
// finished steps to the model. Only the call's recorded receipt confirms it.
// It returns the steps a continuation already carried to the conversation.
func (s *Service) receiveChatSteps(ctx context.Context, target stepTarget, finished []string, message, call *string) ([]string, *apiutil.APIError) {
	if message == nil || call == nil || *message == "" || *call == "" {
		return nil, apiutil.BadRequest("message_id and call_id are required to receive chat steps", errBadRequest)
	}
	if len(finished) == 0 {
		return []string{}, nil
	}
	if s.worker != nil {
		return s.receiveLocalSteps(ctx, target, finished, *message, *call)
	}
	// A queued handoff may have released the run before this call took
	// its results back. Keep reconciling until the receipt is durable.
	if err := s.activateSteps(ctx, target.run); err != nil {
		return nil, mapKubeHTTPError("await step receipt", err)
	}
	notified, err := s.db.queries.GatewayReceiveSteps(ctx, gatewaydb.GatewayReceiveStepsParams{
		RunUid:    string(target.run.UID),
		StepIds:   finished,
		InputID:   target.input.ID,
		MessageID: *message,
		CallID:    *call,
	})
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	return notified, nil
}

// runStepDelivery hands finished chat attempts back to their conversation. A
// chat StepRun stays active until its batches settled and every result is
// either queued, returned inline or suppressed by Stop.
func (s *Service) runStepDelivery(ctx context.Context) {
	ticker := time.NewTicker(stepRefresh)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		var runs agentzv1alpha1.StepRunList
		reader := s.kube.cache
		if s.worker != nil {
			reader = s.worker.runs
		}
		err := reader.List(ctx, &runs, ctrlclient.MatchingFields{runtime.ActiveChatIndex: "*"})
		if err != nil {
			slog.ErrorContext(ctx, "list step runs", "error", err)
			continue
		}
		var work errgroup.Group
		// Leave control connections for Stop and chat admission.
		work.SetLimit(4)
		for i := range runs.Items {
			run := &runs.Items[i]
			work.Go(func() error {
				runCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				err := s.deliverSteps(runCtx, run)
				if err != nil && ctx.Err() == nil && !agentNotReady(err) {
					slog.ErrorContext(ctx, "deliver step results", "namespace", run.Namespace, "run", run.Name, "error", err)
				}
				return nil
			})
		}
		_ = work.Wait()
	}
}

func (s *Service) deliverSteps(ctx context.Context, run *agentzv1alpha1.StepRun) error {
	if s.worker != nil {
		return s.deliverLocalSteps(ctx, run)
	}
	batches, pods, err := steps.List(ctx, s.kube.cache, run)
	if err != nil {
		return err
	}
	workspace, err := s.db.queries.GatewayStepDestination(ctx, gatewaydb.GatewayStepDestinationParams{
		Namespace:  run.Namespace,
		AgentName:  run.Spec.AgentName,
		SessionID:  run.Spec.SessionID,
		Generation: run.Spec.Generation,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return s.settleSteps(ctx, run, batches)
	}
	if err != nil {
		return err
	}
	status, err := steps.Status(batches, pods, nil)
	if err != nil {
		return err
	}
	claims, err := s.db.queries.GatewayStepDeliveries(ctx, string(run.UID))
	if err != nil {
		return err
	}
	if !owesHandOff(status.Steps, claims) && !allSettled(batches) {
		return nil
	}
	release, err := s.lockChatInputs(ctx, workspace, run.Spec.AgentName, run.Spec.SessionID, "")
	if err != nil {
		return err
	}
	defer release()
	claimsByStep, err := s.confirmReceipts(ctx, run)
	if err != nil {
		return err
	}
	params := gatewaydb.GatewayStepSubmittersParams{
		WorkspaceID: workspace,
		AgentName:   run.Spec.AgentName,
		SessionID:   run.Spec.SessionID,
	}
	for i := range batches {
		wf := &batches[i]
		input, err := uuid.Parse(wf.Annotations[steps.InputAnnotation])
		if err == nil {
			params.BatchIds = append(params.BatchIds, wf.Name)
			params.InputIds = append(params.InputIds, input)
		}
	}
	submitters, err := s.db.queries.GatewayStepSubmitters(ctx, params)
	if err != nil {
		return err
	}
	plan := planHandOff(status.Steps, submitters, claimsByStep)
	for input, ids := range plan.suppressed {
		err := s.db.queries.GatewaySuppressSteps(ctx, gatewaydb.GatewaySuppressStepsParams{
			RunUid:  string(run.UID),
			InputID: input,
			StepIds: ids,
		})
		if err != nil {
			return err
		}
	}
	queued := false
	for _, results := range plan.continued {
		claimed, err := s.db.queries.GatewayEnqueueStepResults(ctx, gatewaydb.GatewayEnqueueStepResultsParams{
			RunUid:         string(run.UID),
			WorkspaceID:    workspace,
			AgentName:      run.Spec.AgentName,
			SessionID:      run.Spec.SessionID,
			Generation:     run.Spec.Generation,
			StepIds:        results.steps,
			AuthorID:       results.author.AuthorID,
			AuthorName:     results.author.AuthorName,
			OrganizationID: results.author.OrganizationID,
			ID:             uuid.New(),
		})
		if err != nil {
			return err
		}
		queued = queued || len(claimed) > 0
	}
	if queued {
		s.notifyChatInput(ctx, gatewaydb.ChatInput{
			WorkspaceID: workspace,
			AgentName:   run.Spec.AgentName,
			SessionID:   run.Spec.SessionID,
		})
	}
	if plan.waiting {
		return nil
	}
	return s.settleSteps(ctx, run, batches)
}

// handOff is what a StepRun owes its conversation now.
type handOff struct {
	// suppressed holds finished attempts of stopped inputs by input.
	suppressed map[uuid.UUID][]string
	continued  []*continuation
	// waiting reports an inline delivery still awaiting its receipt.
	waiting bool
}

type continuation struct {
	author  gatewaydb.GatewayStepSubmittersRow
	steps   []string
	running bool
	urgent  bool
}

// Hold a participant's results while their other work runs, unless a
// failure has waited long enough for related failures to arrive.
func planHandOff(attempts []gatewayapi.RunStep, submitters []gatewaydb.GatewayStepSubmittersRow, claims map[string]gatewaydb.ChatStepDeliveryState) handOff {
	byBatch := make(map[string]gatewaydb.GatewayStepSubmittersRow, len(submitters))
	for _, row := range submitters {
		byBatch[row.BatchID] = row
	}
	plan := handOff{suppressed: map[uuid.UUID][]string{}}
	byAuthor := map[string]*continuation{}
	for _, step := range attempts {
		input, ok := byBatch[step.BatchId]
		if !ok {
			continue
		}
		if claim, ok := claims[step.Id]; ok {
			if claim == gatewaydb.ChatStepDeliveryStateReceiving {
				plan.waiting = true
			}
			continue
		}
		if input.Stopped {
			if steps.Finished(step.Status) {
				plan.suppressed[input.ID] = append(plan.suppressed[input.ID], step.Id)
			}
			continue
		}
		result := byAuthor[input.AuthorID]
		if result == nil {
			result = &continuation{}
			byAuthor[input.AuthorID] = result
		}
		if !steps.Finished(step.Status) {
			result.running = true
			continue
		}
		if len(result.steps) == 0 {
			result.author = input
			plan.continued = append(plan.continued, result)
		}
		result.steps = append(result.steps, step.Id)
		graceOver := step.CompletedAt == nil || time.Since(*step.CompletedAt) > failureGrace
		if step.Status == gatewayapi.StepStatusFailed && graceOver {
			result.urgent = true
		}
	}
	plan.continued = slices.DeleteFunc(plan.continued, func(c *continuation) bool {
		return c.running && !c.urgent
	})
	return plan
}

// owesHandOff reports a receipt to confirm or a finished attempt nobody
// claimed yet.
func owesHandOff(attempts []gatewayapi.RunStep, rows []gatewaydb.GatewayStepDeliveriesRow) bool {
	claimed := make(map[string]bool, len(rows))
	for _, row := range rows {
		if row.State == gatewaydb.ChatStepDeliveryStateReceiving {
			return true
		}
		claimed[row.StepID] = true
	}
	return slices.ContainsFunc(attempts, func(step gatewayapi.RunStep) bool {
		return steps.Finished(step.Status) && !claimed[step.Id]
	})
}

func allSettled(batches []wfv1.Workflow) bool {
	return !slices.ContainsFunc(batches, func(wf wfv1.Workflow) bool { return !steps.Settled(&wf) })
}

// settleSteps clears activity once the batches have settled. The cache may
// not show a batch created moments ago, so a live list confirms it.
func (s *Service) settleSteps(ctx context.Context, run *agentzv1alpha1.StepRun, batches []wfv1.Workflow) error {
	if !allSettled(batches) {
		return nil
	}
	live, err := steps.Batches(ctx, s.kube.live, run)
	if err != nil {
		return err
	}
	// A newly created batch may already be terminal but absent from the
	// snapshot used for delivery. Its results still need a handoff.
	seen := make(map[types.UID]bool, len(batches))
	for i := range batches {
		seen[batches[i].UID] = true
	}
	for i := range live {
		if !seen[live[i].UID] || !steps.Settled(&live[i]) {
			return nil
		}
	}
	patch := ctrlclient.MergeFromWithOptions(run.DeepCopy(), ctrlclient.MergeFromWithOptimisticLock{})
	run.Status.Active = false
	run.Status.IdleSince = new(metav1.Now())
	return s.kube.client.Status().Patch(ctx, run, patch)
}

type toolCall struct {
	message string
	id      string
}

// toolCallReceipt is the completed state a wait or cancel tool records.
type toolCallReceipt struct {
	Metadata toolCallReceiptMetadata `json:"metadata"`
}

type toolCallReceiptMetadata struct {
	ReceivedSteps []string `json:"receivedSteps"`
}

// A receipt can reclaim a queued delivery. Read claims under the admission
// lock and keep that snapshot current as each tool call settles.
func (s *Service) confirmReceipts(ctx context.Context, run *agentzv1alpha1.StepRun) (map[string]gatewaydb.ChatStepDeliveryState, error) {
	rows, err := s.db.queries.GatewayStepDeliveries(ctx, string(run.UID))
	if err != nil {
		return nil, err
	}
	calls := make(map[toolCall][]string)
	claims := make(map[string]gatewaydb.ChatStepDeliveryState, len(rows))
	for _, row := range rows {
		claims[row.StepID] = row.State
		if row.State == gatewaydb.ChatStepDeliveryStateReceiving {
			call := toolCall{row.MessageID, row.CallID}
			calls[call] = append(calls[call], row.StepID)
		}
	}
	if len(calls) == 0 {
		return claims, nil
	}
	agent, session := run.Spec.AgentName, run.Spec.SessionID
	client, err := s.agentClient(ctx, run.Namespace, agent, s.agents.http)
	if err != nil {
		return nil, err
	}
	err = confirmToolReceipts(ctx, client, agent, session, calls, func(call toolCall, ids, received []string) error {
		// SQL ANY(NULL) would leave interrupted calls pending.
		if received == nil {
			received = []string{}
		}
		err := s.db.queries.GatewaySettleReceipt(ctx, gatewaydb.GatewaySettleReceiptParams{
			RunUid:    string(run.UID),
			MessageID: call.message,
			CallID:    call.id,
			Received:  received,
		})
		if err != nil {
			return err
		}
		for _, id := range ids {
			if !slices.Contains(received, id) {
				delete(claims, id)
				continue
			}
			claims[id] = gatewaydb.ChatStepDeliveryStateReceived
		}
		return nil
	})
	return claims, err
}

func confirmToolReceipts(ctx context.Context, client gatewayapi.ClientWithResponsesInterface, agent, session string, calls map[toolCall][]string, settle func(toolCall, []string, []string) error) error {
	settled, err := inputworkflow.SessionSettled(ctx, client, agent, session)
	if errors.Is(err, inputworkflow.ErrSessionNotFound) {
		settled, err = true, nil
	}
	if err != nil {
		return err
	}
	for call, ids := range calls {
		received, done, err := toolReceipt(ctx, client, agent, session, call.message, call.id)
		if err != nil {
			return err
		}
		if !done && !settled {
			continue
		}
		if err := settle(call, ids, received); err != nil {
			return err
		}
	}
	return nil
}

// toolReceipt reads the steps a tool call recorded as returned to the model.
// done reports that the call can record nothing more.
func toolReceipt(ctx context.Context, client gatewayapi.ClientWithResponsesInterface, agent, session, message, call string) (received []string, done bool, err error) {
	resp, err := client.SessionMessageGetWithResponse(ctx, agent, session, message)
	if err != nil {
		return nil, false, err
	}
	if resp.StatusCode() == http.StatusNotFound {
		return nil, false, nil
	}
	if resp.JSON200 == nil {
		return nil, false, fmt.Errorf("read tool call message: %s", resp.Status())
	}
	kind, err := resp.JSON200.Data.Discriminator()
	if err != nil || kind != "assistant" {
		return nil, true, err
	}
	assistant, err := resp.JSON200.Data.AsOpencodeSessionMessageAssistant()
	if err != nil {
		return nil, false, err
	}
	for _, item := range assistant.Content {
		kind, err := item.Discriminator()
		if err != nil {
			return nil, false, err
		}
		if kind != string(gatewayapi.OpencodeSessionMessageAssistantToolTypeTool) {
			continue
		}
		tool, err := item.AsOpencodeSessionMessageAssistantTool()
		if err != nil {
			return nil, false, err
		}
		if tool.Id != call {
			continue
		}
		state, err := tool.State.Discriminator()
		if err != nil {
			return nil, false, err
		}
		switch state {
		case string(gatewayapi.OpencodeSessionMessageToolStateErrorStatusError):
			return nil, true, nil
		case string(gatewayapi.OpencodeSessionMessageToolStateCompletedStatusCompleted):
			raw, err := tool.State.MarshalJSON()
			if err != nil {
				return nil, false, err
			}
			var receipt toolCallReceipt
			err = json.Unmarshal(raw, &receipt)
			return receipt.Metadata.ReceivedSteps, err == nil, err
		}
		return nil, false, nil
	}
	return nil, assistant.Time.Completed != nil, nil
}

// A wait can take back every attempt before admission. In that case the
// queued input has no content and completes quietly.
func (s *Service) stepResults(ctx context.Context, namespace string, input uuid.UUID) ([]byte, error) {
	claim, err := s.db.queries.GatewayContinuedSteps(ctx, input)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	run := &agentzv1alpha1.StepRun{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, UID: types.UID(claim.RunUid)},
	}
	batches, pods, err := steps.List(ctx, s.kube.cache, run)
	if err != nil {
		return nil, err
	}
	status, err := steps.Status(batches, pods, nil)
	if err != nil {
		return nil, err
	}
	summary, _ := steps.Summary(claim.StepIds, status.Steps)
	return stepResultContent(claim.StepIds, summary)
}

func stepResultContent(ids []string, summary string) ([]byte, error) {
	content := queuedContent{StepIDs: ids}
	content.Text = strings.TrimSpace(stepResultsInstruction) + "\n\n" + summary
	return json.Marshal(content)
}
