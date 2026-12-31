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
	"github.com/accuknox/agentz/internal/gateway/apiutil"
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

// connectedChat is a chat of the agent with agentUID on a connected cluster.
func (s *Service) connectedChat(ctx context.Context, a resourceAccess, agent, session string, generation int64, agentUID string) (remoteChat, error) {
	chat, err := s.remoteChat(ctx, a, agent, session, generation)
	if err != nil {
		return chat, err
	}
	if chat.ref.Agent.Uid != agentUID {
		return chat, agentexec.ErrConflict
	}
	if chat.client == nil {
		return chat, agentNotReadyError()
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

// inspectedChat is what a cluster reported of a chat. contact holds the
// failure to reach it.
type inspectedChat struct {
	row     gatewaydb.ChatSession
	chat    remoteChat
	state   *pb.ConversationState
	contact error
}

// inspectRemoteChat rechecks access after asking the cluster, since the call
// can outlive it.
func (s *Service) inspectRemoteChat(ctx context.Context, a resourceAccess, agent, session string) (inspectedChat, error) {
	row, _, err := s.authorizeChat(ctx, a, agent, session)
	if err != nil {
		return inspectedChat{}, err
	}
	if row.SessionID == "" {
		return inspectedChat{}, pgx.ErrNoRows
	}
	chat, err := s.remoteChat(ctx, a, agent, session, row.Generation)
	if err != nil {
		return inspectedChat{}, err
	}
	state, contact := chat.inspect(ctx)
	if _, _, _, err := s.chatAccess(ctx, agent, session); err != nil {
		return inspectedChat{}, err
	}
	return inspectedChat{row: row, chat: chat, state: state, contact: contact}, nil
}

func (s *Service) checkChatRoute(ctx context.Context, a resourceAccess, agent, session string) (string, error) {
	if a.installationID == "" {
		return "", nil
	}
	inspected, err := s.inspectRemoteChat(ctx, a, agent, session)
	if err != nil {
		return "", err
	}
	ref := inspected.chat.ref
	if inspected.contact != nil {
		return ref.Agent.Uid, clusterCallError(inspected.contact)
	}
	if err := s.observeLocalStop(ctx, a, ref, inspected.state.ClosedThrough); err != nil {
		return "", err
	}
	return ref.Agent.Uid, nil
}

func (s *Service) chatState(ctx context.Context, a resourceAccess, agent, session string, stop gatewaydb.ChatInputSession, result *gatewayapi.ChatInputs) error {
	if a.installationID == "" {
		var err error
		result.StepsActive, err = s.kube.chatStepsActive(ctx, a.namespace, agent, session)
		return err
	}
	inspected, err := s.inspectRemoteChat(ctx, a, agent, session)
	if err != nil {
		return err
	}
	row, ref, state := inspected.row, inspected.chat.ref, inspected.state
	remote := &gatewayapi.RemoteChatState{
		Connected:   inspected.contact == nil,
		Active:      row.Status != gatewaydb.ChatSessionStatusIdle,
		LastUpdated: &row.SourceUpdatedAt.Time,
	}
	result.Remote = remote
	result.Stopping = stop.Stopping
	switch {
	case inspected.contact != nil:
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
	default:
		result.StepsActive = state.StepsActive
		if state.ClosedThrough > stop.StopThrough {
			if err := s.observeLocalStop(ctx, a, ref, state.ClosedThrough); err != nil {
				return err
			}
			result.Stopping = true
		}
		if stop.Stopping {
			s.stepsObserved(stop.StopThrough, state.StepsActive)
		}
	}
	stopped := stop.StoppedAt.Valid && stop.StopAgentUid == ref.Agent.Uid
	if !result.Stopping && stopped && !remote.Active && !result.StepsActive {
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
		return
	}
	if once, ok := s.chat.stops.Peek(stop); ok {
		once.Do(func() { nudge(s.chat.cleanupWake) })
	}
}

func (s *Service) chatReady(ctx context.Context, a resourceAccess, row gatewaydb.ChatInput) (bool, error) {
	if a.installationID == "" {
		return s.execution().Ready(ctx, chatTarget(a.namespace, row), row.Delivery == "queue", row.Directory == "")
	}
	chat, err := s.connectedChat(ctx, a, row.AgentName, row.SessionID, row.Generation, row.AgentUid)
	if err != nil {
		return false, err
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
	chat, err := s.connectedChat(ctx, a, in.Agent, in.Session, in.Generation, in.AgentUID)
	if err != nil {
		return 0, err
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

func (s *Service) stopRemoteSession(w http.ResponseWriter, r *http.Request, a resourceAccess, agent, session string) {
	ctx := r.Context()
	stop, err := s.recordRemoteStop(ctx, a, agent, session, 0)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("stop chat", err))
		return
	}
	ctx, cancel := context.WithTimeout(ctx, stopRepairWait)
	defer cancel()
	interrupted, err := s.settleRemoteStop(ctx, a, stop)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusServiceUnavailable,
			stopPendingCode,
			"The stop request was saved. Work may continue until the cluster confirms it has stopped.",
			err,
		))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.OpencodeSessionInterruptResponse{Interrupted: interrupted})
}

func (s *Service) observeLocalStop(ctx context.Context, a resourceAccess, ref *pb.ConversationRef, through int64) error {
	if through == 0 {
		return nil
	}
	stop, err := s.db.queries.GatewayChatStop(ctx, gatewaydb.GatewayChatStopParams{
		WorkspaceID: a.workspaceID,
		AgentName:   ref.Agent.Name,
		SessionID:   ref.SessionId,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if stop.StopThrough >= through {
		return nil
	}
	_, err = s.recordRemoteStop(ctx, a, ref.Agent.Name, ref.SessionId, through)
	return err
}

// The high-water mark is allocated in the same statement as the dispatch
// barrier. Repair never invents a new Stop from an old worker observation.
func (s *Service) recordRemoteStop(ctx context.Context, a resourceAccess, agent, session string, observed int64) (gatewaydb.ChatInputSession, error) {
	var none gatewaydb.ChatInputSession
	release, err := s.lockChatInputs(ctx, a.workspaceID, agent, session, "")
	if err != nil {
		return none, err
	}
	defer release()
	row, _, err := s.authorizeChat(ctx, a, agent, session)
	if err != nil {
		return none, err
	}
	if row.SessionID == "" {
		return none, pgx.ErrNoRows
	}
	key := gatewaydb.GatewayChatStopParams{
		WorkspaceID: a.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	}
	if observed > 0 {
		stop, err := s.db.queries.GatewayChatStop(ctx, key)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return none, err
		}
		if stop.StopThrough >= observed {
			return stop, nil
		}
		last, err := s.db.queries.GatewayLastChatDispatch(ctx, gatewaydb.GatewayLastChatDispatchParams(key))
		if err != nil {
			return none, err
		}
		if last.DispatchID != observed || last.Generation != row.Generation {
			return none, agentexec.ErrConflict
		}
		a.userID = "cluster administrator"
	}
	err = s.db.queries.GatewayStopChatInputs(ctx, gatewaydb.GatewayStopChatInputsParams{
		WorkspaceID: a.workspaceID,
		AgentName:   agent,
		SessionID:   session,
		Stopping:    true,
		StopActor:   a.userID,
	})
	if err != nil {
		return none, err
	}
	s.notifyChatInput(ctx, gatewaydb.ChatInput{
		WorkspaceID: a.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	})
	return s.db.queries.GatewayChatStop(ctx, key)
}

func (s *Service) settleRemoteStop(ctx context.Context, a resourceAccess, stop gatewaydb.ChatInputSession) (bool, error) {
	if !stop.Stopping || stop.StopThrough <= 0 || stop.StopAgentUid == "" {
		return false, agentexec.ErrConflict
	}
	a.userID = stop.StopActor
	agent, session := stop.AgentName, stop.SessionID
	chat, err := s.connectedChat(ctx, a, agent, session, stop.StopGeneration, stop.StopAgentUid)
	if err != nil {
		return false, err
	}
	req := &pb.ConversationStop{Conversation: chat.ref, Through: stop.StopThrough}
	steps, err := chat.client.Close(ctx, req)
	if err != nil {
		return false, err
	}
	admitted, err := s.holdChatInput(ctx, a, agent, session, &stop)
	if err != nil {
		return false, err
	}
	interrupted := false
	for attempt := range 2 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
		}
		receipt, err := chat.client.Interrupt(ctx, req)
		if err != nil {
			return false, err
		}
		interrupted = interrupted || receipt.Interrupted
		if !admitted || !steps.Settled || !receipt.Settled {
			return false, agentexec.ErrUncertain
		}
		active, err := s.db.queries.GatewayResourceBusy(ctx, "session-execution/"+a.workspaceID+"/"+agent+"/"+session)
		if err != nil {
			return false, err
		}
		if active {
			return false, agentexec.ErrUncertain
		}
	}
	if err := s.confirmRemoteStatuses(ctx, a, agent); err != nil {
		return false, err
	}
	release, err := s.lockChatInputs(ctx, a.workspaceID, agent, session, "")
	if err != nil {
		return false, err
	}
	defer release()
	key := gatewaydb.GatewayChatStopParams{
		WorkspaceID: a.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	}
	current, err := s.db.queries.GatewayChatStop(ctx, key)
	if err != nil {
		return false, err
	}
	if current.StopThrough != stop.StopThrough || !current.Stopping {
		return interrupted, nil
	}
	row, _, err := s.authorizeChat(ctx, a, agent, session)
	if err != nil {
		return false, err
	}
	if row.Generation != stop.StopGeneration || row.Status != gatewaydb.ChatSessionStatusIdle {
		return false, agentexec.ErrUncertain
	}
	err = s.db.queries.GatewayRecoverChatInputs(ctx, gatewaydb.GatewayRecoverChatInputsParams(key))
	if err != nil {
		return false, err
	}
	err = s.db.queries.GatewayStopChatInputs(ctx, gatewaydb.GatewayStopChatInputsParams{
		WorkspaceID: a.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	})
	if err != nil {
		return false, err
	}
	s.notifyChatInput(ctx, gatewaydb.ChatInput{
		WorkspaceID: a.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	})
	return interrupted, nil
}
