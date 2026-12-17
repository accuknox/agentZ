package gateway

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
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

func (s *Service) guardChat(r *http.Request, access resourceAccess, route *opencodeRouteMatch, agent string) (release func(), err error) {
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

//go:embed prompts/workflow-notification.md
var workflowNotificationInstruction string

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
	client, err := s.agentClient(ctx, access.namespace, row.AgentName, s.agents.http)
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
	result, err := readNotification(history, row.MessageID)
	if err != nil {
		return err
	}
	if result.failed {
		_, err = s.db.queries.GatewayFailBackgroundInput(ctx, gatewaydb.GatewayFailBackgroundInputParams{
			ID:    row.ID,
			Error: "The agent could not process the results.",
		})
		return err
	}
	if !result.terminal {
		if time.Since(row.UpdatedAt) < time.Minute {
			return nil
		}
		if result.superseded {
			_, err = s.db.queries.GatewayCompleteBackgroundInput(ctx, gatewaydb.GatewayCompleteBackgroundInputParams{
				ID: row.ID,
				Outcome: gatewaydb.NullChatBackgroundOutcome{
					ChatBackgroundOutcome: gatewaydb.ChatBackgroundOutcomeCanceled,
					Valid:                 true,
				},
			})
			return err
		}
		_, err = s.db.queries.GatewayFailBackgroundInput(ctx, gatewaydb.GatewayFailBackgroundInputParams{
			ID:    row.ID,
			Error: "The agent did not confirm processing the results. They will not be sent again automatically.",
		})
		return err
	}
	outcome := gatewaydb.ChatBackgroundOutcomeUpdate
	text := strings.TrimSpace(result.text)
	if text == "NO_UPDATE" || strings.HasSuffix(text, "\nNO_UPDATE") {
		outcome = gatewaydb.ChatBackgroundOutcomeQuiet
	}
	_, err = s.db.queries.GatewayCompleteBackgroundInput(ctx, gatewaydb.GatewayCompleteBackgroundInputParams{
		ID:      row.ID,
		Outcome: gatewaydb.NullChatBackgroundOutcome{ChatBackgroundOutcome: outcome, Valid: true},
	})
	if err == nil {
		s.notifyChatInput(ctx, row)
	}
	return err
}

// notification records the outcome of a background turn in the session history.
type notification struct {
	superseded bool
	terminal   bool
	// failed is set by the turn's outcome, not by an interrupted step. The
	// turn of an agent restart continues after it.
	failed bool
	text   string
}

func readNotification(history []gatewayapi.OpencodeSessionMessageInfo, id string) (notification, error) {
	var result notification
	started := false
	var text strings.Builder
	for _, message := range history {
		kind, err := message.Discriminator()
		if err != nil {
			return result, err
		}
		switch {
		case !started:
			if kind == "synthetic" {
				synthetic, err := message.AsOpencodeSessionMessageSynthetic()
				if err != nil {
					return result, err
				}
				started = synthetic.Id == id
			}
		case result.superseded:
		case kind == "user":
			result.superseded = true
		case kind == "synthetic":
			// Other AgentZ inputs supersede the notification. OpenCode's own
			// synthetic messages, such as sub-agent results, continue its run.
			synthetic, err := message.AsOpencodeSessionMessageSynthetic()
			if err != nil {
				return result, err
			}
			result.superseded = synthetic.Metadata != nil && (*synthetic.Metadata)[opencodeInputMetadataKey] != nil
		case kind == "idle":
			idle, err := message.AsOpencodeSessionMessageIdle()
			if err != nil {
				return result, err
			}
			result.failed = idle.Outcome != gatewayapi.OpencodeSessionMessageIdleOutcomeSucceeded
			result.terminal = result.terminal || result.failed
		case kind == "assistant":
			assistant, err := message.AsOpencodeSessionMessageAssistant()
			if err != nil {
				return result, err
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
			result.terminal = true
			for _, item := range assistant.Content {
				kind, err := item.Discriminator()
				if err != nil {
					return result, err
				}
				if kind != "text" {
					continue
				}
				value, err := item.AsOpencodeSessionMessageAssistantText()
				if err != nil {
					return result, err
				}
				text.WriteString(value.Text)
			}
		}
	}
	result.text = text.String()
	return result, nil
}

// authorizeWorkflowDelivery returns pgx.ErrNoRows for confirmed denial. Other failures remain retryable.
func (s *Service) authorizeWorkflowDelivery(ctx context.Context, access resourceAccess, agent string, delivery *agentzv1alpha1.WorkflowDelivery) error {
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
		case <-ticker.C:
		}
	}
}

func (s *Service) repairChats(ctx context.Context, cursor gatewaydb.GatewayPendingChatCleanupParams) (gatewaydb.GatewayPendingChatCleanupParams, error) {
	rows, err := s.db.queries.GatewayPendingChatCleanup(ctx, cursor)
	if err != nil {
		return cursor, err
	}
	if len(rows) == 0 {
		return gatewaydb.GatewayPendingChatCleanupParams{}, nil
	}
	for _, row := range rows {
		if ctx.Err() != nil {
			break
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
	return cursor, nil
}

func (s *Service) repairChat(ctx context.Context, row gatewaydb.GatewayPendingChatCleanupRow) error {
	root := row.ChatSession
	access := resourceAccess{
		workspaceID:    root.WorkspaceID,
		organizationID: row.OrganizationID,
		namespace:      row.Namespace,
	}
	if root.Deleting {
		return s.cleanChat(ctx, access, root)
	}
	access.userID = row.AuthorID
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
	client, err := s.agentClient(executionCtx, access.namespace, root.AgentName, s.agents.http)
	if err != nil {
		return err
	}
	if root.PendingTitle.Valid {
		err = s.syncChatTitle(executionCtx, access, root.AgentName, root.SessionID)
		if err != nil {
			slog.ErrorContext(ctx, "rename conversation on Agent", "session", root.SessionID, "error", err)
		}
	}
	native, err := client.SessionGetWithResponse(executionCtx, root.AgentName, root.SessionID)
	if err != nil || native.JSON200 == nil {
		return err
	}
	release, err := s.lockChatInputs(executionCtx, root.WorkspaceID, root.AgentName, root.SessionID, "")
	if err != nil {
		return err
	}
	defer release()
	stopping, err := s.db.queries.GatewayChatInputsStopping(executionCtx, gatewaydb.GatewayChatInputsStoppingParams{
		WorkspaceID: root.WorkspaceID,
		AgentName:   root.AgentName,
		SessionID:   root.SessionID,
	})
	if err != nil || !stopping {
		return err
	}
	directory := native.JSON200.Data.Location.Directory
	_, err = s.settleChatStop(executionCtx, access, root.AgentName, root.SessionID, directory)
	return err
}

func (s *Service) cleanChat(ctx context.Context, access resourceAccess, root gatewaydb.ChatSession) error {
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
		preconditions := ctrlclient.Preconditions{
			UID:             &schedule.UID,
			ResourceVersion: &schedule.ResourceVersion,
		}
		err := s.kube.client.Delete(ctx, schedule, preconditions)
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	if err := s.stopChatSteps(ctx, access, root.AgentName, root.SessionID, true); err != nil {
		return err
	}
	// Remove future triggers even when the agent cannot yet stop its sessions.
	client, err := s.agentClient(ctx, access.namespace, root.AgentName, s.agents.http)
	if err != nil {
		return err
	}
	if err := deleteChatSession(ctx, client, root.AgentName, root.SessionID); err != nil {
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
		preconditions := ctrlclient.Preconditions{
			UID:             &run.UID,
			ResourceVersion: &run.ResourceVersion,
		}
		err := s.kube.client.Delete(ctx, run, preconditions)
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return s.db.queries.GatewayFinishChatCleanup(ctx, gatewaydb.GatewayFinishChatCleanupParams{
		WorkspaceID: root.WorkspaceID,
		AgentName:   root.AgentName,
		SessionID:   root.SessionID,
	})
}

// deleteChatSession removes descendants only after their execution has stopped.
// Callers hold the root admission lock, which also excludes descendant admissions.
func deleteChatSession(ctx context.Context, client *gatewayapi.ClientWithResponses, agent, session string) error {
	interrupted, err := client.SessionInterruptWithResponse(ctx, agent, session, nil)
	if err != nil {
		return err
	}
	if interrupted.StatusCode() == http.StatusNotFound {
		return nil
	}
	if interrupted.JSON200 == nil {
		return fmt.Errorf("interrupt conversation: %s", interrupted.Status())
	}
	status, err := client.SessionActiveWithResponse(ctx, agent)
	if err != nil {
		return err
	}
	if status.JSON200 == nil {
		return errors.New("cannot confirm conversation cancellation")
	}
	if _, running := status.JSON200.Data[session]; running {
		return errors.New("session cancellation is still pending")
	}
	children, err := client.SessionListWithResponse(ctx, agent, &gatewayapi.SessionListParams{ParentID: &session})
	if err != nil {
		return err
	}
	if children.JSON200 == nil {
		return errors.New("cannot read conversation descendants")
	}
	for _, child := range children.JSON200.Data {
		if err := deleteChatSession(ctx, client, agent, child.Id); err != nil {
			return fmt.Errorf("delete conversation descendant %s: %w", child.Id, err)
		}
	}
	deleted, err := client.SessionRemoveWithResponse(ctx, agent, session)
	if err != nil {
		return err
	}
	if deleted.StatusCode() != http.StatusNoContent && deleted.StatusCode() != http.StatusNotFound {
		return fmt.Errorf("delete conversation: %s", deleted.Status())
	}
	return nil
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
