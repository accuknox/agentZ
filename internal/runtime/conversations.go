package runtime

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/workflow"
	api "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type conversations struct {
	pb.UnimplementedConversationsServer
	local  agentexec.Local
	reader client.Reader
}

// target names the conversation in ref and verifies that it belongs here.
func (s *conversations) target(ctx context.Context, ref *pb.ConversationRef) (agentexec.Target, *api.Agent, error) {
	id := ref.GetSessionId()
	if !strings.HasPrefix(id, "ses_") || strings.ContainsAny(id, "/\\\x00") || ref.Generation < 0 {
		return agentexec.Target{}, nil, status.Error(codes.InvalidArgument, "invalid conversation")
	}
	agent, err := BoundAgent(ctx, s.reader, ref.Agent)
	if err != nil {
		return agentexec.Target{}, nil, err
	}
	return unverifiedTarget(ref), agent, nil
}

// unverifiedTarget is what target returns once ref is verified.
func unverifiedTarget(ref *pb.ConversationRef) agentexec.Target {
	workspace := ref.GetAgent().GetScope().GetWorkspace().GetWorkspaceId()
	return agentexec.Target{
		Namespace:   api.ScopeNamespace(api.ResourceScopeWorkspace, workspace),
		WorkspaceID: workspace,
		Agent:       ref.GetAgent().GetName(),
		AgentUID:    ref.GetAgent().GetUid(),
		Session:     ref.GetSessionId(),
		Generation:  ref.GetGeneration(),
	}
}

func conversationError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, agentexec.ErrConflict):
		return status.Error(codes.FailedPrecondition, "The conversation changed")
	case errors.Is(err, agentexec.ErrAsleep):
		return status.Error(codes.FailedPrecondition, "Agent is not ready")
	case errors.Is(err, agentexec.ErrUncertain):
		return status.Error(codes.Aborted, "Waiting for evidence of delivery")
	default:
		return status.Error(codes.Unavailable, "The agent could not confirm this operation")
	}
}

// Inspect reports how far a conversation is closed and whether its steps run.
func (s *conversations) Inspect(ctx context.Context, ref *pb.ConversationRef) (*pb.ConversationState, error) {
	t, agent, err := s.target(ctx, ref)
	if err != nil {
		return nil, err
	}
	closed, _, err := s.local.Disposition(ctx, t)
	if err != nil {
		return nil, conversationError(err)
	}
	run, err := boundConversationStepRun(ctx, s.reader, agent, ref)
	if err != nil {
		return nil, conversationError(err)
	}
	return &pb.ConversationState{
		ClosedThrough: closed,
		StepsActive:   run != nil && run.Status.Active,
	}, nil
}

// Ready wakes the agent and reports whether the conversation accepts input.
func (s *conversations) Ready(ctx context.Context, req *pb.ConversationReady) (*pb.ConversationReadiness, error) {
	t, _, err := s.target(ctx, req.GetConversation())
	if err != nil {
		return nil, err
	}
	closed, _, err := s.local.Disposition(ctx, t)
	if err != nil {
		return nil, conversationError(err)
	}
	if err := s.local.Wake(ctx, t.Namespace, t.Agent, false); err != nil {
		return nil, conversationError(err)
	}
	ready, err := s.local.Ready(ctx, t, req.Queue, true)
	out := &pb.ConversationReadiness{Ready: ready, ClosedThrough: closed}
	switch {
	case errors.Is(err, agentexec.ErrPreviousRun):
		out.PreviousRunFailed = true
	case errors.Is(err, workflow.ErrSessionNotFound):
		out.SessionMissing = true
	case err != nil:
		return nil, conversationError(err)
	}
	return out, nil
}

// Admit dispatches one input once its target is verified.
func (s *conversations) Admit(stream pb.Conversations_AdmitServer) error {
	ctx := stream.Context()
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	checked := make(chan error, 1)
	go func() {
		_, _, err := s.target(ctx, first.Conversation)
		checked <- err
	}()
	input := agentexec.Input{
		Target:           unverifiedTarget(first.Conversation),
		MessageID:        first.MessageId,
		DispatchID:       first.DispatchId,
		SessionCreatedAt: first.SessionCreatedAt,
		StepIDs:          first.StepIds,
		UnprocessedSteps: first.UnprocessedSteps,
		Synthetic:        first.Synthetic,
		Delivery:         gatewayapi.OpencodeSessionInboxDeliveryQueue,
	}
	if first.Steer {
		input.Delivery = gatewayapi.OpencodeSessionInboxDeliverySteer
	}
	input.ID, err = uuid.Parse(first.Id)
	if err == nil {
		err = json.Unmarshal(first.ActorJson, &input.Actor)
	}
	actor := first.Conversation.GetAgent().GetScope().GetActorId()
	if err != nil || !first.Synthetic && !first.Hold && input.Actor.Id != actor {
		return cmp.Or(<-checked, status.Error(codes.InvalidArgument, "invalid input identity"))
	}
	body := first.ContentJson
	for {
		chunk, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		tooLarge := len(body)+len(chunk.ContentJson) > 16<<20
		if chunk.Conversation != nil || len(chunk.ContentJson) == 0 || tooLarge {
			return cmp.Or(<-checked, status.Error(codes.InvalidArgument, "invalid conversation input"))
		}
		body = append(body, chunk.ContentJson...)
	}
	if err := json.Unmarshal(body, &input.Content); err != nil {
		return cmp.Or(<-checked, status.Error(codes.InvalidArgument, "invalid content"))
	}
	verified := sync.OnceValue(func() error {
		if err := <-checked; err != nil {
			return err
		}
		return conversationError(s.local.Wake(ctx, input.Namespace, input.Agent, false))
	})
	code, err := s.local.Dispatch(ctx, input, first.Hold, verified)
	if refused := verified(); refused != nil {
		return refused
	}
	if errors.Is(err, agentexec.ErrHeld) {
		return stream.SendAndClose(&pb.Admission{Held: true})
	}
	if err != nil {
		return conversationError(err)
	}
	if code == http.StatusOK && input.Synthetic && len(input.StepIDs) > 0 {
		if err := s.confirmStepAdmission(ctx, first.Conversation, input.StepIDs); err != nil {
			return conversationError(err)
		}
	}
	return stream.SendAndClose(&pb.Admission{Status: int32(code)})
}

// Close ends every dispatch through req.Through and reports whether they settled.
func (s *conversations) Close(ctx context.Context, req *pb.ConversationStop) (*pb.ConversationSettlement, error) {
	t, _, err := s.target(ctx, req.GetConversation())
	if err != nil {
		return nil, err
	}
	settled, err := s.local.Close(ctx, t, req.Through)
	return &pb.ConversationSettlement{Settled: settled}, conversationError(err)
}

// Interrupt aborts the turn of a closed dispatch, never a later one.
func (s *conversations) Interrupt(ctx context.Context, req *pb.ConversationStop) (*pb.ConversationSettlement, error) {
	t, _, err := s.target(ctx, req.GetConversation())
	if err != nil {
		return nil, err
	}
	interrupted, settled, err := s.local.InterruptClosed(ctx, t, req.Through)
	return &pb.ConversationSettlement{Interrupted: interrupted, Settled: settled}, conversationError(err)
}

// Retire deletes a conversation with its steps, attachments and the
// schedules and runs that deliver to it.
func (s *conversations) Retire(ctx context.Context, ref *pb.ConversationRef) (*pb.ConversationSettlement, error) {
	t, agent, err := s.target(ctx, ref)
	if err != nil {
		return nil, err
	}
	settled, err := s.local.Close(ctx, t, math.MaxInt64)
	if err != nil {
		return nil, conversationError(err)
	}
	bound := func(name string, d *api.WorkflowDelivery) bool {
		owned := name == t.Agent && d != nil && d.AgentUID == t.AgentUID && d.WorkspaceUID == ref.Agent.Scope.Workspace.Uid
		return owned && d.SessionID == t.Session && d.Generation == t.Generation
	}
	var schedules api.WorkflowScheduleList
	if err := s.reader.List(ctx, &schedules, client.InNamespace(t.Namespace)); err != nil {
		return nil, conversationError(err)
	}
	for i := range schedules.Items {
		item := &schedules.Items[i]
		if bound(item.Spec.AgentName, item.Spec.Delivery) {
			if err := s.remove(ctx, item); err != nil {
				return nil, err
			}
		}
	}
	_, pending, err := s.local.Disposition(ctx, t)
	if err != nil {
		return nil, conversationError(err)
	}
	if !settled || pending {
		return &pb.ConversationSettlement{}, nil
	}
	run, err := boundConversationStepRun(ctx, s.reader, agent, ref)
	if err != nil {
		return nil, conversationError(err)
	}
	if run != nil {
		if err := s.remove(ctx, run); err != nil {
			return nil, err
		}
	}
	if err := s.local.Wake(ctx, t.Namespace, t.Agent, false); err != nil {
		return nil, conversationError(err)
	}
	native, err := s.local.Open(ctx, t)
	if err != nil {
		return nil, conversationError(err)
	}
	if err := agentexec.DeleteSession(ctx, native, t.Agent, t.Session); err != nil {
		return nil, conversationError(err)
	}
	agent, err = BoundAgent(ctx, s.reader, ref.Agent)
	if err != nil {
		return nil, err
	}
	files := LocalFiles{Execution: s.local, Transport: nativeTransport}
	if err := files.DeleteChatAttachments(ctx, agent, t.Session); err != nil {
		return nil, conversationError(err)
	}
	var runs api.WorkflowRunList
	if err := s.reader.List(ctx, &runs, client.InNamespace(t.Namespace)); err != nil {
		return nil, conversationError(err)
	}
	for i := range runs.Items {
		item := &runs.Items[i]
		if bound(item.Spec.AgentName, item.Spec.Delivery) {
			if err := s.remove(ctx, item); err != nil {
				return nil, err
			}
		}
	}
	return &pb.ConversationSettlement{Settled: true}, nil
}

func (s *conversations) remove(ctx context.Context, obj client.Object) error {
	return conversationError(configuration.Delete(ctx, s.local.Resources, obj))
}
