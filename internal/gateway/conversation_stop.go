package gateway

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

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
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusServiceUnavailable, stopPendingCode,
			"The stop request was saved. Work may continue until the cluster confirms it has stopped.", err))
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
	chat, err := s.remoteChat(ctx, a, agent, session, stop.StopGeneration)
	if err != nil {
		return false, err
	}
	if chat.ref.Agent.Uid != stop.StopAgentUid {
		return false, agentexec.ErrConflict
	}
	if chat.client == nil {
		return false, agentNotReadyError()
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
	for attempt := 0; attempt < 2; attempt++ {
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
	if err := s.db.queries.GatewayRecoverChatInputs(ctx, gatewaydb.GatewayRecoverChatInputsParams(key)); err != nil {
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
