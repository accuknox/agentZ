package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/agentexec"
	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/native"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type workflowSessionBinding struct {
	Name string `json:"agentz.dev/workflow-run"`
	UID  string `json:"agentz.dev/workflow-uid"`
}

// authorizeChat rejects deleted threads and descendants of deleting threads.
func (s *Service) authorizeChat(ctx context.Context, access resourceAccess, agent, session string) (gatewaydb.ChatSession, bool, error) {
	row, err := s.db.queries.GatewayGetChatSession(ctx, gatewaydb.GatewayGetChatSessionParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return row, false, nil
	}
	if err != nil {
		return row, false, err
	}
	if row.Deleting {
		return row, false, pgx.ErrNoRows
	}
	if row.ParentSessionID.Valid {
		root, err := s.db.queries.GatewayChatRoot(ctx, gatewaydb.GatewayChatRootParams{
			WorkspaceID: access.workspaceID,
			AgentName:   agent,
			SessionID:   session,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return row, false, err
		}
		if root.Deleting {
			return row, false, pgx.ErrNoRows
		}
	}
	return row, row.Kind == gatewaydb.ChatSessionKindChat && !row.ParentSessionID.Valid, nil
}

// ListChatBackground lists the background inputs of a chat session, such as
// workflow notifications, with their outcomes.
func (s *Service) ListChatBackground(w http.ResponseWriter, r *http.Request, agent, session string) {
	access, _, _, err := s.chatAccess(r.Context(), agent, session)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get conversation", err))
		return
	}
	rows, err := s.db.queries.GatewayListChatBackground(r.Context(), gatewaydb.GatewayListChatBackgroundParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	result := make([]gatewayapi.ChatBackground, len(rows))
	for i, row := range rows {
		result[i] = gatewayapi.ChatBackground{
			MessageId:  row.MessageID,
			Completed:  row.CompletedAt.Valid,
			Error:      row.Error,
			StepResult: new(row.Origin == gatewaydb.ChatInputOriginStepResult),
		}
		if row.Outcome.Valid {
			result[i].Outcome = new(gatewayapi.ChatBackgroundOutcome(row.Outcome.ChatBackgroundOutcome))
		}
		if row.WorkflowName.Valid && row.WorkflowRunName.Valid {
			result[i].WorkflowRun = &gatewayapi.ChatBackgroundWorkflowRun{
				WorkflowName: row.WorkflowName.String,
				Name:         row.WorkflowRunName.String,
			}
		}
	}
	apiutil.WriteJSON(w, http.StatusOK, result)
}

func (s *Service) guardChat(r *http.Request, access resourceAccess, route *native.Match, agent string) (release func(), err error) {
	if session := route.Params["sessionID"]; session != "" {
		_, _, err := s.authorizeChat(r.Context(), access, agent, session)
		return nil, err
	}
	if route.ID != "session.create" {
		return nil, nil
	}
	var body gatewayapi.SessionCreateJSONBody
	if err := apiutil.DecodeJSONBody(r, &body, true); err != nil {
		return nil, err
	}
	if body.ParentID == nil {
		return nil, replaceOpenCodeRequest(r, body)
	}
	release, err = s.lockChatInputs(r.Context(), access.workspaceID, agent, *body.ParentID, "")
	if err != nil {
		return release, err
	}
	root, eligible, err := s.authorizeChat(r.Context(), access, agent, *body.ParentID)
	if err != nil {
		return release, err
	}
	auth, _ := requestAuthState(r.Context())
	if !eligible || auth.actorType != requestActorSystem {
		return release, replaceOpenCodeRequest(r, body)
	}
	var binding workflowSessionBinding
	raw, err := json.Marshal(body.Metadata)
	if err != nil {
		return release, err
	}
	if err := json.Unmarshal(raw, &binding); err != nil {
		return release, err
	}
	run := &agentzv1alpha1.WorkflowRun{}
	key := ctrlclient.ObjectKey{Namespace: access.namespace, Name: binding.Name}
	err = s.kube.client.Get(r.Context(), key, run)
	if err != nil {
		return release, err
	}
	bound := run.Spec.Delivery != nil && run.Spec.Delivery.SessionID == root.SessionID
	current := !run.Status.Phase.Terminal() && run.DeletionTimestamp.IsZero()
	if string(run.UID) != binding.UID || run.Spec.AgentName != agent || !bound || !current {
		return release, pgx.ErrNoRows
	}
	err = s.authorizeWorkflowDelivery(r.Context(), access, agent, run.Spec.Delivery)
	if err != nil {
		return release, err
	}
	return release, replaceOpenCodeRequest(r, body)
}

const quietWorkflowReply = "Nothing new to report from this run."

func (s *Service) completeBackgroundInput(ctx context.Context, access resourceAccess, row gatewaydb.ChatInput) error {
	if row.State == string(gatewayapi.ChatInputStateFailed) {
		_, err := s.db.queries.GatewayFailBackgroundInput(ctx, gatewaydb.GatewayFailBackgroundInputParams{
			ID:    row.ID,
			Error: row.Error,
		})
		if err == nil {
			s.notifyChatInput(ctx, row)
		}
		return err
	}
	client, err := s.backgroundClient(ctx, access, row)
	if err != nil {
		return err
	}
	active, err := client.SessionActiveWithResponse(ctx, row.AgentName)
	if err != nil {
		return err
	}
	if active.JSON200 == nil {
		return errors.New("cannot confirm background status")
	}
	// A denied permission can end the turn without updating the session's idle time.
	if _, running := active.JSON200.Data[row.SessionID]; running {
		return nil
	}
	history, err := inputworkflow.SessionMessages(ctx, client, row.AgentName, row.SessionID)
	if err != nil {
		return err
	}
	outcome, err := readNotification(history, row.MessageID, row.Origin)
	if err != nil {
		return err
	}
	unconfirmed := outcome == "" || outcome == gatewaydb.ChatBackgroundOutcomeCanceled
	if unconfirmed && time.Since(row.UpdatedAt) < time.Minute {
		return nil
	}
	if outcome == "" || outcome == gatewaydb.ChatBackgroundOutcomeFailed {
		message := "The agent hit an error while reporting these results."
		if outcome == "" {
			message = "The agent stopped before it finished reporting these results, and they will not be sent again."
		}
		message += " Open them from here, or ask the agent to report them again."
		_, err = s.db.queries.GatewayFailBackgroundInput(ctx, gatewaydb.GatewayFailBackgroundInputParams{
			ID:    row.ID,
			Error: message,
		})
		return err
	}
	_, err = s.db.queries.GatewayCompleteBackgroundInput(ctx, gatewaydb.GatewayCompleteBackgroundInputParams{
		ID:      row.ID,
		Outcome: gatewaydb.NullChatBackgroundOutcome{ChatBackgroundOutcome: outcome, Valid: true},
	})
	if err == nil && outcome != gatewaydb.ChatBackgroundOutcomeCanceled {
		s.notifyChatInput(ctx, row)
	}
	return err
}

// backgroundClient opens the Agent incarnation that row was sent to.
func (s *Service) backgroundClient(ctx context.Context, access resourceAccess, row gatewaydb.ChatInput) (gatewayapi.ClientWithResponsesInterface, error) {
	if access.installationID == "" {
		return s.openChatAgent(ctx, chatTarget(access.namespace, row))
	}
	remote, err := s.nativeEndpoint(ctx, access, row.AgentName)
	if err != nil {
		return nil, err
	}
	if remote.ref.Uid != row.AgentUid {
		return nil, agentexec.ErrConflict
	}
	return remote.client(row.AgentName)
}

// readNotification returns the outcome of one background turn. An empty outcome
// means OpenCode has not confirmed delivery yet.
func readNotification(history []gatewayapi.OpencodeSessionMessageInfo, id string, origin gatewaydb.ChatInputOrigin) (gatewaydb.ChatBackgroundOutcome, error) {
	var outcome gatewaydb.ChatBackgroundOutcome
	var text strings.Builder
	var started, superseded bool
	for _, message := range history {
		if superseded {
			break
		}
		kind, err := message.Discriminator()
		if err != nil {
			return "", err
		}
		switch {
		case kind == "synthetic":
			synthetic, err := message.AsOpencodeSessionMessageSynthetic()
			if err != nil {
				return "", err
			}
			if !started {
				started = synthetic.Id == id
				continue
			}
			// OpenCode's own synthetic messages, such as sub-agent results, continue the turn.
			superseded = synthetic.Metadata != nil && (*synthetic.Metadata)[agentexec.InputKey] != nil
		case !started:
			continue
		case kind == "user":
			superseded = true
		case kind == "idle":
			idle, err := message.AsOpencodeSessionMessageIdle()
			if err != nil {
				return "", err
			}
			// Replaying an admitted input can append a successful idle event without a new reply.
			if idle.Outcome != gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded {
				return gatewaydb.ChatBackgroundOutcomeFailed, nil
			}
		case kind == "assistant":
			assistant, err := message.AsOpencodeSessionMessageAssistant()
			if err != nil {
				return "", err
			}
			finish := assistant.Finish
			if assistant.Time.Completed == nil || finish == nil {
				continue
			}
			switch *finish {
			case gatewayapi.OpencodeSessionMessageAssistantFinishToolCalls,
				gatewayapi.OpencodeSessionMessageAssistantFinishUnknown,
				gatewayapi.OpencodeSessionMessageAssistantFinishError:
				// An interrupted assistant step can be resumed after a restart.
				// Without an idle outcome it does not confirm delivery.
				continue
			}
			outcome = gatewaydb.ChatBackgroundOutcomeUpdate
			for _, item := range assistant.Content {
				kind, err := item.Discriminator()
				if err != nil {
					return "", err
				}
				if kind != "text" {
					continue
				}
				value, err := item.AsOpencodeSessionMessageAssistantText()
				if err != nil {
					return "", err
				}
				text.WriteString(value.Text)
			}
		}
	}
	if outcome == "" && superseded {
		return gatewaydb.ChatBackgroundOutcomeCanceled, nil
	}
	if origin == gatewaydb.ChatInputOriginWorkflowResult {
		switch strings.TrimSpace(text.String()) {
		case quietWorkflowReply, "NO_UPDATE": // Older prompts may still be in flight.
			return gatewaydb.ChatBackgroundOutcomeQuiet, nil
		}
	}
	return outcome, nil
}

// authorizeWorkflowDelivery returns pgx.ErrNoRows for confirmed denial. Other failures remain retryable.
func (s *Service) authorizeWorkflowDelivery(ctx context.Context, access resourceAccess, agent string, delivery *agentzv1alpha1.WorkflowDelivery) error {
	if access.installationID != "" {
		target, err := s.placedWorkflowDelivery(ctx, access, agent, delivery.SessionID)
		if err != nil {
			return err
		}
		replaced := target.WorkspaceUID != delivery.WorkspaceUID || target.AgentUID != delivery.AgentUID ||
			target.SessionCreatedAt != delivery.SessionCreatedAt || target.Generation != delivery.Generation
		if replaced {
			return pgx.ErrNoRows
		}
		return nil
	}
	root, err := s.db.queries.GatewayGetChatSession(ctx, gatewaydb.GatewayGetChatSessionParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   delivery.SessionID,
	})
	if err != nil {
		return err
	}
	current := root.Kind == gatewaydb.ChatSessionKindChat && !root.ParentSessionID.Valid && !root.Deleting &&
		root.Generation == delivery.Generation
	if !current {
		return pgx.ErrNoRows
	}
	return nil
}

// runChatCleanup keeps slow native cleanup independent of message delivery.
func (s *Service) runChatCleanup(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	wake := s.chat.cleanupWake
	var cursor gatewaydb.GatewayPendingChatCleanupParams
	for {
		workCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		var err error
		cursor, err = s.repairChats(workCtx, cursor)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "repair conversation cleanup", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
			// Allow at most one early page between ticks, even under continuous reads.
			wake = nil
		case <-ticker.C:
			// The pass that follows also serves a wake that waited for it.
			select {
			case <-s.chat.cleanupWake:
			default:
			}
			wake = s.chat.cleanupWake
		}
	}
}

func (s *Service) repairChats(ctx context.Context, cursor gatewaydb.GatewayPendingChatCleanupParams) (gatewaydb.GatewayPendingChatCleanupParams, error) {
	rows, err := s.db.queries.GatewayPendingChatCleanup(ctx, cursor)
	if err != nil {
		return cursor, err
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			return cursor, nil
		}
		root := row.ChatSession
		cursor = gatewaydb.GatewayPendingChatCleanupParams{
			WorkspaceID: root.WorkspaceID,
			AgentName:   root.AgentName,
			SessionID:   root.SessionID,
		}
		if !row.Pending {
			continue
		}
		err := s.repairChat(ctx, row)
		if err != nil && !agentNotReady(err) {
			slog.ErrorContext(ctx, "repair conversation", "session", root.SessionID, "error", err)
		}
	}
	if len(rows) < 128 {
		return gatewaydb.GatewayPendingChatCleanupParams{}, nil
	}
	return cursor, nil
}

func (s *Service) repairChat(ctx context.Context, row gatewaydb.GatewayPendingChatCleanupRow) error {
	root := row.ChatSession
	access := remoteChatAccess(root.WorkspaceID, row.OrganizationID, row.Namespace, row.AuthorID, row.InstallationID, row.WorkerUid)
	if root.Deleting {
		return s.cleanChat(ctx, access, root)
	}
	executionCtx := context.WithValue(ctx, authContextKey{}, requestAuth{
		claims: &gatewayClaims{
			UserID:         access.userID,
			OrganizationID: access.organizationID,
			WorkspaceID:    access.workspaceID,
		},
		userID:         access.userID,
		actorID:        access.userID,
		actorType:      requestActorUser,
		organizationID: access.organizationID,
		workspaceID:    access.workspaceID,
	})
	if err := s.repairChatStop(executionCtx, access, root); err != nil || !root.PendingTitle.Valid {
		return err
	}
	err := s.syncChatTitle(executionCtx, access, root.AgentName, root.SessionID)
	if err != nil {
		slog.ErrorContext(ctx, "rename conversation on Agent", "session", root.SessionID, "error", err)
	}
	return nil
}

// repairChatStop resumes a Stop that a restart or an unreachable Agent left
// pending.
func (s *Service) repairChatStop(ctx context.Context, access resourceAccess, root gatewaydb.ChatSession) error {
	if access.installationID != "" {
		stop, err := s.db.queries.GatewayChatStop(ctx, gatewaydb.GatewayChatStopParams{
			WorkspaceID: root.WorkspaceID,
			AgentName:   root.AgentName,
			SessionID:   root.SessionID,
		})
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !stop.Stopping {
			return nil
		}
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, stopRepairWait)
		defer cancel()
		if _, err := s.settleRemoteStop(ctx, access, stop); err != nil {
			return agentNotReadyError()
		}
		return nil
	}
	release, err := s.lockChatInputs(ctx, root.WorkspaceID, root.AgentName, root.SessionID, "")
	if err != nil {
		return err
	}
	defer release()
	stopping, err := s.db.queries.GatewayChatInputsStopping(ctx, gatewaydb.GatewayChatInputsStoppingParams{
		WorkspaceID: root.WorkspaceID,
		AgentName:   root.AgentName,
		SessionID:   root.SessionID,
	})
	if err != nil || !stopping {
		return err
	}
	_, err = s.settleChatStop(ctx, access, root.AgentName, root.SessionID, "", stopRepairWait)
	if apiErr, ok := errors.AsType[*apiutil.APIError](err); ok && apiErr.Code == stopPendingCode {
		return nil
	}
	return err
}

func (s *Service) cleanChat(ctx context.Context, access resourceAccess, root gatewaydb.ChatSession) error {
	if access.installationID != "" {
		ctx, cancel := context.WithTimeout(ctx, stopRepairWait)
		defer cancel()
		retired, err := s.db.queries.GatewayChatStop(ctx, gatewaydb.GatewayChatStopParams{
			WorkspaceID: root.WorkspaceID,
			AgentName:   root.AgentName,
			SessionID:   root.SessionID,
		})
		if err != nil {
			return err
		}
		if access.userID == "" {
			access.userID = "system"
		}
		chat, err := s.remoteChat(ctx, access, root.AgentName, root.SessionID, retired.StopGeneration)
		if err != nil {
			return err
		}
		if chat.client == nil {
			return agentNotReadyError()
		}
		if chat.ref.Agent.Uid != retired.StopAgentUid {
			return agentexec.ErrConflict
		}
		_, err = chat.client.Close(ctx, &pb.ConversationStop{Conversation: chat.ref, Through: retired.StopThrough})
		if err != nil {
			return agentNotReadyError()
		}
		resolved, err := s.holdChatInput(ctx, access, root.AgentName, root.SessionID, &retired)
		if err != nil {
			return err
		}
		if !resolved {
			return agentNotReadyError()
		}
		receipt, err := chat.client.Retire(ctx, chat.ref)
		if err != nil || !receipt.Settled {
			return agentNotReadyError()
		}
		err = s.db.queries.GatewayDeleteChatSession(ctx, gatewaydb.GatewayDeleteChatSessionParams{
			WorkspaceID:     root.WorkspaceID,
			AgentName:       root.AgentName,
			SessionID:       pgtype.Text{String: root.SessionID, Valid: true},
			TenantNamespace: access.namespace,
		})
		if err != nil {
			return err
		}
		return s.db.queries.GatewayFinishChatCleanup(ctx, gatewaydb.GatewayFinishChatCleanupParams{
			WorkspaceID: root.WorkspaceID,
			AgentName:   root.AgentName,
			SessionID:   root.SessionID,
		})
	}
	release, err := s.lockChatInputs(ctx, root.WorkspaceID, root.AgentName, root.SessionID, "")
	if err != nil {
		return err
	}
	defer release()
	schedules := &agentzv1alpha1.WorkflowScheduleList{}
	err = s.kube.client.List(ctx, schedules, ctrlclient.InNamespace(access.namespace))
	if err != nil {
		return err
	}
	for i := range schedules.Items {
		schedule := &schedules.Items[i]
		bound := schedule.Spec.Delivery != nil && schedule.Spec.Delivery.SessionID == root.SessionID
		if schedule.Spec.AgentName != root.AgentName || !bound {
			continue
		}
		if err := configuration.Delete(ctx, s.kube.client, schedule); err != nil {
			return err
		}
	}
	if err := s.deleteChatSteps(ctx, access, root.AgentName, root.SessionID); err != nil {
		return err
	}
	// Remove future triggers even when the agent cannot yet stop its sessions.
	client, err := s.agentClient(ctx, access.namespace, root.AgentName, s.agents.http)
	if err != nil {
		return err
	}
	if err := agentexec.DeleteSession(ctx, client, root.AgentName, root.SessionID); err != nil {
		return err
	}
	err = s.deleteChatAttachments(ctx, access.namespace, root.AgentName, root.SessionID)
	if err != nil {
		return err
	}
	err = s.db.queries.GatewayDeleteChatSession(ctx, gatewaydb.GatewayDeleteChatSessionParams{
		WorkspaceID:     root.WorkspaceID,
		AgentName:       root.AgentName,
		SessionID:       pgtype.Text{String: root.SessionID, Valid: true},
		TenantNamespace: access.namespace,
	})
	if err != nil {
		return err
	}
	runs := &agentzv1alpha1.WorkflowRunList{}
	if err := s.kube.client.List(ctx, runs, ctrlclient.InNamespace(access.namespace)); err != nil {
		return err
	}
	for i := range runs.Items {
		run := &runs.Items[i]
		bound := run.Spec.Delivery != nil && run.Spec.Delivery.SessionID == root.SessionID
		if run.Spec.AgentName != root.AgentName || !bound {
			continue
		}
		if err := configuration.Delete(ctx, s.kube.client, run); err != nil {
			return err
		}
	}
	return s.db.queries.GatewayFinishChatCleanup(ctx, gatewaydb.GatewayFinishChatCleanupParams{
		WorkspaceID: root.WorkspaceID,
		AgentName:   root.AgentName,
		SessionID:   root.SessionID,
	})
}

// workflowDestinations maps the chat sessions of agent that the caller can
// see to their generations, so lists and watches hide runs delivered elsewhere.
func (s *Service) workflowDestinations(ctx context.Context, agent string) (map[string]int64, error) {
	access, apiErr := s.resolveAgentAccess(ctx, agent, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return nil, apiErr
	}
	rows, err := s.db.queries.GatewayWorkflowDestinations(ctx, gatewaydb.GatewayWorkflowDestinationsParams{
		WorkspaceID: access.workspaceID,
		AgentNames:  []string{agent},
	})
	if err != nil {
		return nil, err
	}
	destinations := make(map[string]int64, len(rows))
	for _, row := range rows {
		destinations[row.SessionID] = row.Generation
	}
	return destinations, nil
}
