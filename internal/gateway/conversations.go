package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/types"

	"github.com/accuknox/agentz/internal/agentexec"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/workflow"
)

type remoteChat struct {
	client pb.ConversationsClient
	ref    *pb.ConversationRef
}

func (s *Service) remoteChat(ctx context.Context, a resourceAccess, agent, session string, generation int64) (remoteChat, error) {
	ref, apiErr := s.agentRef(ctx, a, agent)
	if apiErr != nil {
		return remoteChat{}, apiErr
	}
	id, err := uuid.Parse(a.installationID)
	if err != nil {
		return remoteChat{}, err
	}
	chat := remoteChat{
		ref: &pb.ConversationRef{Agent: ref, SessionId: session, Generation: generation},
	}
	if s.clusters != nil {
		chat.client = pb.NewConversationsClient(s.clusters.Conn(id))
	}
	return chat, nil
}

func (c remoteChat) inspect(ctx context.Context) (*pb.ConversationState, error) {
	if c.client == nil {
		return nil, status.Error(codes.Unavailable, "Cluster unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return c.client.Inspect(ctx, c.ref)
}

func (s *Service) checkChatRoute(ctx context.Context, a resourceAccess, agent, session string) (string, error) {
	if a.installationID == "" {
		return "", nil
	}
	row, _, err := s.authorizeChat(ctx, a, agent, session)
	if err != nil {
		return "", err
	}
	if row.SessionID == "" {
		return "", pgx.ErrNoRows
	}
	chat, err := s.remoteChat(ctx, a, agent, session, row.Generation)
	if err != nil {
		return "", err
	}
	state, contactErr := chat.inspect(ctx)
	if _, _, _, err := s.chatAccess(ctx, agent, session); err != nil {
		return "", err
	}
	if contactErr != nil {
		return chat.ref.Agent.Uid, clusterCallError(contactErr)
	}
	if state.ClosedThrough > 0 {
		if err := s.observeLocalStop(ctx, a, chat.ref, state.ClosedThrough); err != nil {
			return "", err
		}
	}
	return chat.ref.Agent.Uid, nil
}

func (s *Service) chatState(ctx context.Context, a resourceAccess, agent, session string, stop gatewaydb.ChatInputSession, result *gatewayapi.ChatInputs) error {
	if a.installationID == "" {
		var err error
		result.StepsActive, err = s.kube.chatStepsActive(ctx, a.namespace, agent, session)
		return err
	}
	row, _, err := s.authorizeChat(ctx, a, agent, session)
	if err != nil {
		return err
	}
	if row.SessionID == "" {
		return pgx.ErrNoRows
	}
	chat, err := s.remoteChat(ctx, a, agent, session, row.Generation)
	if err != nil {
		return err
	}
	state, contactErr := chat.inspect(ctx)
	if _, _, _, err := s.chatAccess(ctx, agent, session); err != nil {
		return err
	}
	remote := &gatewayapi.RemoteChatState{
		Connected:   contactErr == nil,
		Active:      row.Status != gatewaydb.ChatSessionStatusIdle,
		LastUpdated: &row.SourceUpdatedAt.Time,
	}
	result.Remote = remote
	result.Stopping = stop.Stopping
	if contactErr == nil {
		result.StepsActive = state.StepsActive
		if state.ClosedThrough > stop.StopThrough {
			if err := s.observeLocalStop(ctx, a, chat.ref, state.ClosedThrough); err != nil {
				return err
			}
			result.Stopping = true
		}
		if stop.Stopping {
			s.stepsObserved(stop.StopThrough, state.StepsActive)
		}
	} else {
		rows, err := s.db.queries.GatewayRecentChatInputs(ctx, gatewaydb.GatewayRecentChatInputsParams{
			WorkspaceID: a.workspaceID,
			AgentName:   agent,
			SessionID:   session,
		})
		if err != nil {
			return err
		}
		inputs := make([]gatewayapi.RecentChatInput, len(rows))
		for i, input := range rows {
			inputs[i] = gatewayapi.RecentChatInput{
				Author:    input.AuthorName,
				Prompt:    input.Prompt,
				CreatedAt: input.CreatedAt,
			}
		}
		remote.RecentInputs = &inputs
	}
	if !result.Stopping && stop.StoppedAt.Valid && stop.StopAgentUid == chat.ref.Agent.Uid && !remote.Active && !result.StepsActive {
		last, err := s.db.queries.GatewayLastChatDispatch(ctx, gatewaydb.GatewayLastChatDispatchParams{
			WorkspaceID: a.workspaceID,
			AgentName:   agent,
			SessionID:   session,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if last.DispatchID <= stop.StopThrough && row.Generation == stop.StopGeneration {
			remote.StoppedAt = &stop.StoppedAt.Time
		}
	}
	return nil
}

// stepsObserved wakes repair when a read first sees the steps of a pending Stop
// end. Each Stop has its own number, so it wakes repair once however many reads
// follow or arrive late. A lost hint leaves the Stop to the next tick.
func (s *Service) stepsObserved(stop int64, active bool) {
	if active {
		s.chat.stops.ContainsOrAdd(stop, &sync.Once{})
	} else if once, ok := s.chat.stops.Peek(stop); ok {
		once.Do(func() { nudge(s.chat.cleanupWake) })
	}
}

func (s *Service) chatReady(ctx context.Context, a resourceAccess, row gatewaydb.ChatInput) (bool, error) {
	if a.installationID == "" {
		return s.execution().Ready(ctx, chatTarget(a.namespace, row), row.Delivery == "queue", row.Directory == "")
	}
	chat, err := s.remoteChat(ctx, a, row.AgentName, row.SessionID, row.Generation)
	if err != nil {
		return false, err
	}
	if chat.ref.Agent.Uid != row.AgentUid {
		return false, agentexec.ErrConflict
	}
	if chat.client == nil {
		return false, agentNotReadyError()
	}
	result, err := chat.client.Ready(ctx, &pb.ConversationReady{Conversation: chat.ref, Queue: row.Delivery == "queue"})
	if err != nil {
		return false, agentNotReadyError()
	}
	if err := s.observeLocalStop(ctx, a, chat.ref, result.ClosedThrough); err != nil {
		return false, err
	}
	switch {
	case result.SessionMissing:
		return false, workflow.ErrSessionNotFound
	case result.PreviousRunFailed:
		return result.Ready, agentexec.ErrPreviousRun
	default:
		return result.Ready, nil
	}
}

func (s *Service) dispatchChat(ctx context.Context, a resourceAccess, in agentexec.Input, hold bool) (int, error) {
	if a.installationID == "" {
		if hold {
			return s.execution().Hold(ctx, in)
		}
		return s.execution().Admit(ctx, in)
	}
	chat, err := s.remoteChat(ctx, a, in.Agent, in.Session, in.Generation)
	if err != nil {
		return 0, err
	}
	if chat.ref.Agent.Uid != in.AgentUID {
		return 0, agentexec.ErrConflict
	}
	if chat.client == nil {
		return 0, agentNotReadyError()
	}
	session, err := s.db.queries.GatewayGetChatSession(ctx, gatewaydb.GatewayGetChatSessionParams{
		WorkspaceID: a.workspaceID,
		AgentName:   in.Agent,
		SessionID:   in.Session,
	})
	if err != nil {
		return 0, err
	}
	held := hold && session.Deleting && session.Generation == in.Generation+1
	if !session.CreatedAt.Valid || session.Generation != in.Generation && !held {
		return 0, agentexec.ErrConflict
	}
	actor, err := json.Marshal(in.Actor)
	if err != nil {
		return 0, err
	}
	content, err := json.Marshal(in.Content)
	if err != nil {
		return 0, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := chat.client.Admit(ctx)
	if err != nil {
		return 0, err
	}
	frame := &pb.ConversationInput{
		Conversation:     chat.ref,
		Id:               in.ID.String(),
		DispatchId:       in.DispatchID,
		MessageId:        in.MessageID,
		ActorJson:        actor,
		Steer:            in.Delivery == gatewayapi.OpencodeSessionInboxDeliverySteer,
		Synthetic:        in.Synthetic,
		StepIds:          in.StepIDs,
		UnprocessedSteps: in.UnprocessedSteps,
		Hold:             hold,
		SessionCreatedAt: session.CreatedAt.Time.UnixMicro(),
	}
	for len(content) > 0 {
		n := min(len(content), 64<<10)
		frame.ContentJson = content[:n]
		if err := stream.Send(frame); err != nil {
			return 0, err
		}
		content = content[n:]
		frame = &pb.ConversationInput{}
	}
	receipt, err := stream.CloseAndRecv()
	if err != nil {
		return 0, err
	}
	if receipt.Held {
		return 0, agentexec.ErrHeld
	}
	if receipt.Status != http.StatusOK && (receipt.Status < 400 || receipt.Status >= 500) {
		return 0, agentexec.ErrUncertain
	}
	return int(receipt.Status), nil
}

func remoteChatAccess(workspace, organization, namespace, user string, installation pgtype.UUID, uid pgtype.Text) resourceAccess {
	a := resourceAccess{
		workspaceID:    workspace,
		organizationID: organization,
		namespace:      namespace,
		userID:         user,
	}
	if installation.Valid {
		a.installationID = uuid.UUID(installation.Bytes).String()
		a.owner.UID = types.UID(uid.String)
	}
	return a
}

func (s *Service) confirmRemoteStatuses(ctx context.Context, a resourceAccess, agent string) error {
	endpoint, err := s.nativeEndpoint(ctx, a, agent)
	if err != nil {
		return err
	}
	// Stop must not wait behind the readers that agentLocks limits.
	ctx, _, release, err := gatewayLocks(ctx, s.db.control)
	if err != nil {
		return err
	}
	defer release()
	return s.refreshNativeStatus(ctx, endpoint, a.workspaceID, agent)
}
