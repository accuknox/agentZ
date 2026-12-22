package gateway

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"golang.org/x/sync/errgroup"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/skill"
	inputworkflow "github.com/accuknox/agentz/internal/workflow"
)

// chatAccess authorizes a conversation from stored state alone, so admission
// works whether or not the Agent is reachable. It runs on every admission,
// including worker admissions after the author's browser and bearer token have
// gone away. A Coding conversation also yields its checkout and project.
func (s *Service) chatAccess(ctx context.Context, agent, session string) (access resourceAccess, directory, project string, err error) {
	access, apiErr := s.resolveAgentAccess(ctx, agent, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return access, "", "", apiErr
	}
	if _, _, err := s.authorizeChat(ctx, access, agent, session); err != nil {
		return access, "", "", err
	}
	workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             access.workspaceID,
		OrganizationID: access.organizationID,
	})
	if err != nil {
		return access, "", "", err
	}
	if workspace.Type != gatewaydb.WorkspaceTypeCoding {
		return access, "", "", nil
	}
	row, err := s.resolveCodingSession(ctx, access, agent, session)
	if err != nil {
		return access, "", "", err
	}
	tree := row.CodingWorktree
	if row.CodingProject.Deleting || tree.Deleting || !tree.Ready {
		return access, "", "", errors.New("checkout is unavailable")
	}
	return access, "/home/agentz/" + tree.Directory, row.CodingProject.ID, nil
}

// reachChatAgent is chatAccess for callers that dispatch to the Agent. It
// refuses an Agent that is not ready, whatever the conversation's kind, and
// asks the Agent for a native session's directory.
func (s *Service) reachChatAgent(ctx context.Context, agent, session string) (access resourceAccess, directory, project string, err error) {
	access, directory, project, err = s.chatAccess(ctx, agent, session)
	if err != nil {
		return access, "", "", err
	}
	client, err := s.agentClient(ctx, access.namespace, agent, s.agents.http)
	if err != nil {
		return access, "", "", err
	}
	if directory != "" {
		return access, directory, project, nil
	}
	result, err := client.SessionGetWithResponse(ctx, agent, session)
	if err != nil {
		return access, "", "", err
	}
	if result.JSON200 == nil {
		return access, "", "", pgx.ErrNoRows
	}
	return access, result.JSON200.Data.Location.Directory, "", nil
}

// lockChatInputs serializes provider admission across replicas. Coding takes
// its project lock first, matching checkout mutations. No transaction spans IO.
func (s *Service) lockChatInputs(ctx context.Context, workspace, agent, session, project string) (release func(), err error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	releases := make([]func(), 0, 3)
	unlock := func() {
		for i := len(releases) - 1; i >= 0; i-- {
			releases[i]()
		}
	}
	defer func() {
		if err != nil {
			unlock()
		}
	}()
	root, err := s.db.queries.GatewayChatRoot(ctx, gatewaydb.GatewayChatRootParams{
		WorkspaceID: workspace,
		AgentName:   agent,
		SessionID:   session,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if project != "" {
		q, release, err := lockGatewayResource(ctx, s.db.locks, project, true)
		if err != nil {
			return nil, err
		}
		releases = append(releases, release)
		ctx = context.WithValue(ctx, gatewayLockKey{}, q)
	}
	if root.SessionID != "" && root.SessionID != session {
		q, release, err := lockGatewayResource(ctx, s.db.control, "session-admission/"+workspace+"/"+agent+"/"+root.SessionID, false)
		if err != nil {
			return nil, err
		}
		releases = append(releases, release)
		ctx = context.WithValue(ctx, gatewayLockKey{}, q)
		root, err = s.db.queries.GatewayGetChatSession(ctx, gatewaydb.GatewayGetChatSessionParams{
			WorkspaceID: workspace,
			AgentName:   agent,
			SessionID:   root.SessionID,
		})
		if err != nil {
			return nil, err
		}
		if root.Deleting {
			return nil, pgx.ErrNoRows
		}
	}
	_, release, err = lockGatewayResource(ctx, s.db.control, "session-admission/"+workspace+"/"+agent+"/"+session, false)
	if err != nil {
		return nil, err
	}
	releases = append(releases, release)
	return unlock, nil
}

func chatInputView(row gatewaydb.ChatInput) (gatewayapi.ChatInput, error) {
	result := gatewayapi.ChatInput{
		Id:        row.ID,
		Author:    gatewayapi.ResourceActor{Id: row.AuthorID, Name: &row.AuthorName},
		Delivery:  gatewayapi.ChatInputDelivery(row.Delivery),
		State:     gatewayapi.ChatInputState(row.State),
		Revision:  row.Revision,
		CreatedAt: row.CreatedAt,
		Error:     row.Error,
	}
	if row.MessageID != "" {
		result.MessageId = &row.MessageID
	}
	err := json.Unmarshal(row.Content, &result.Content)
	return result, err
}

// ListChatInputs returns the shared queue and only the caller's recovered drafts.
func (s *Service) ListChatInputs(w http.ResponseWriter, r *http.Request, agent string, session string) {
	access, _, _, err := s.chatAccess(r.Context(), agent, session)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get chat", err))
		return
	}
	rows, err := s.db.queries.GatewayListChatInputs(r.Context(), gatewaydb.GatewayListChatInputsParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
		AuthorID:    access.userID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	result := gatewayapi.ChatInputs{Items: make([]gatewayapi.ChatInput, 0, len(rows))}
	result.StepsActive, err = s.kube.chatStepsActive(r.Context(), access.namespace, agent, session)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	result.Stopping, err = s.db.queries.GatewayChatInputsStopping(r.Context(), gatewaydb.GatewayChatInputsStoppingParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	for _, row := range rows {
		item, err := chatInputView(row)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		result.Items = append(result.Items, item)
	}
	apiutil.WriteJSON(w, http.StatusOK, result)
}

func validateChatInput(input gatewayapi.ChatInputContent, coding bool) error {
	if strings.TrimSpace(input.Text) == "" && len(input.Attachments) == 0 {
		return errors.New("message cannot be empty")
	}
	if input.Skills != nil {
		for _, id := range *input.Skills {
			if strings.TrimSpace(id) == "" {
				return errors.New("skill IDs must be nonempty and unique")
			}
			if coding && slices.Contains(skill.GeneralOnly(), id) {
				return fmt.Errorf("skill %q is unavailable in coding workspaces", id)
			}
		}
	}
	for _, file := range input.Attachments {
		// Uploaded paths are relative to the agent home, just like the file API.
		escapesHome := file.Path == ".." || strings.HasPrefix(file.Path, "../")
		if path.IsAbs(file.Path) || path.Clean(file.Path) != file.Path || escapesHome {
			return errors.New("attachment path must be relative to the agent home")
		}
	}
	return nil
}

// knownTimeZone drops a sender time zone this gateway cannot resolve, rather
// than block a message from a browser with newer zone data.
func knownTimeZone(name *string) *string {
	if name == nil || *name == "" || inputworkflow.ValidateTimeZone(*name) != nil {
		return nil
	}
	return name
}

// SubmitChatInput durably records intent before acknowledging the composer.
func (s *Service) SubmitChatInput(w http.ResponseWriter, r *http.Request, agent string, session string) {
	var input gatewayapi.ChatInputRequest
	if apiErr := apiutil.DecodeJSONBody(r, &input, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	access, directory, project, err := s.chatAccess(r.Context(), agent, session)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get chat", err))
		return
	}
	if err := validateChatInput(input.Content, project != ""); err != nil {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadRequest, "invalid_input", err.Error(), err))
		return
	}
	s.wakeAgent(r.Context(), access.namespace, agent)
	release, err := s.lockChatInputs(r.Context(), access.workspaceID, agent, session, project)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("submit message", err))
		return
	}
	defer release()
	// Deletion can commit while admission waits for the lock.
	root, _, err := s.authorizeChat(r.Context(), access, agent, session)
	if err == nil && root.SessionID == "" {
		err = pgx.ErrNoRows
	}
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("submit message", err))
		return
	}
	if err := s.guardThread(r.Context(), access, root, false); err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("submit message", err))
		return
	}
	raw, err := json.Marshal(input.Content)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	auth, _ := requestAuthState(r.Context())
	row, err := s.db.queries.GatewayCreateChatInput(r.Context(), gatewaydb.GatewayCreateChatInputParams{
		ID:             input.Id,
		WorkspaceID:    access.workspaceID,
		AgentName:      agent,
		SessionID:      session,
		OrganizationID: access.organizationID,
		AuthorID:       access.userID,
		AuthorName:     auth.actorName,
		Directory:      directory,
		Content:        raw,
		Delivery:       string(input.Delivery),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		conflict := apiutil.NewError(http.StatusConflict, "input_conflict", "This request ID belongs to another message.", err)
		apiutil.WriteError(w, r, conflict)
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	s.notifyChatInput(r.Context(), row)
	result, err := chatInputView(row)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusAccepted, result)
}

// UpdateChatInput changes an unsent message under authorship and revision checks.
func (s *Service) UpdateChatInput(w http.ResponseWriter, r *http.Request, agent string, session string, id string) {
	var input gatewayapi.ChatInputUpdate
	if apiErr := apiutil.DecodeJSONBody(r, &input, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	inputID, err := uuid.Parse(id)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get message", pgx.ErrNoRows))
		return
	}
	access, _, project, err := s.chatAccess(r.Context(), agent, session)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get chat", err))
		return
	}
	s.wakeAgent(r.Context(), access.namespace, agent)
	release, err := s.lockChatInputs(r.Context(), access.workspaceID, agent, session, project)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("update message", err))
		return
	}
	defer release()
	row, err := s.db.queries.GatewayGetChatInput(r.Context(), gatewaydb.GatewayGetChatInputParams{
		ID:          inputID,
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	})
	if err != nil || row.AuthorID != access.userID || row.Origin != gatewaydb.ChatInputOriginUser {
		apiutil.WriteError(w, r, mapGatewayStoreError("get message", pgx.ErrNoRows))
		return
	}
	editable := true
	switch gatewayapi.ChatInputState(row.State) {
	case gatewayapi.ChatInputStateSending, gatewayapi.ChatInputStateDelivered,
		gatewayapi.ChatInputStateRemoved:
		editable = false
	}
	if row.Revision != input.Revision || row.MessageID != "" || !editable {
		changed := apiutil.NewError(http.StatusConflict, "input_changed", "This message changed or is already being sent.", nil)
		apiutil.WriteError(w, r, changed)
		return
	}
	switch input.Action {
	case gatewayapi.ChatInputUpdateActionEdit:
		if input.Content == nil {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadRequest, "invalid_input", "Edited content is required.", nil))
			return
		}
		if err := validateChatInput(*input.Content, project != ""); err != nil {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadRequest, "invalid_input", err.Error(), err))
			return
		}
		var content gatewayapi.ChatInputContent
		if err := json.Unmarshal(row.Content, &content); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		content.Text = input.Content.Text
		content.Attachments = input.Content.Attachments
		content.Skills = input.Content.Skills
		row.Content, err = json.Marshal(content)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	case gatewayapi.ChatInputUpdateActionSteer:
		if row.State != string(gatewayapi.ChatInputStateQueued) {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "input_changed", "This message is no longer queued.", nil))
			return
		}
		row.Delivery = string(gatewayapi.ChatInputDeliverySteer)
	case gatewayapi.ChatInputUpdateActionRetry:
		row.Resume = true
		row.State = string(gatewayapi.ChatInputStateQueued)
	case gatewayapi.ChatInputUpdateActionRemove:
		row.State = string(gatewayapi.ChatInputStateRemoved)
	}
	row.Error = ""
	row, err = s.saveChatInput(r.Context(), row)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("update message", err))
		return
	}
	result, err := chatInputView(row)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, result)
}

// stopOpenCodeSession bars dispatch while cancelling through the native API.
func (s *Service) stopOpenCodeSession(w http.ResponseWriter, r *http.Request, route *opencodeRouteMatch, agent string) {
	session := route.Params["sessionID"]
	access, directory, _, err := s.reachChatAgent(r.Context(), agent, session)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get chat", err))
		return
	}
	ctx, _, closeLocks, err := gatewayLocks(r.Context(), s.db.control)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("stop chat", err))
		return
	}
	defer closeLocks()
	r = r.WithContext(ctx)
	release, err := s.lockChatInputs(r.Context(), access.workspaceID, agent, session, "")
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("stop chat", err))
		return
	}
	defer release()
	if _, _, err := s.authorizeChat(r.Context(), access, agent, session); err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("stop conversation", err))
		return
	}

	interrupted, err := s.settleChatStop(r.Context(), access, agent, session, directory)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("stop conversation", err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.OpencodeSessionInterruptResponse{Interrupted: interrupted})
}

// settleChatStop reconciles durable cancellation intent while the caller holds the admission lock.
func (s *Service) settleChatStop(ctx context.Context, access resourceAccess, agent, session, directory string) (bool, error) {
	indexed, err := s.db.queries.GatewayChatSessionExists(ctx, gatewaydb.GatewayChatSessionExistsParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	})
	if err != nil {
		return false, err
	}
	params := gatewaydb.GatewayStopChatInputsParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
		Stopping:    true,
	}
	if indexed {
		err = s.db.queries.GatewayStopChatInputs(ctx, params)
		if err != nil {
			return false, err
		}
		// Cancel steps after the fence, so an interrupted call cannot start more.
		if err := s.stopChatSteps(ctx, access, agent, session, false); err != nil {
			return false, err
		}
	}
	client, err := s.agentClient(ctx, access.namespace, agent, s.agents.http)
	if err != nil {
		return false, err
	}
	var rows []gatewaydb.ChatInput
	if indexed {
		rows, err = s.db.queries.GatewayListChatInputs(ctx, gatewaydb.GatewayListChatInputsParams{
			WorkspaceID: access.workspaceID,
			AgentName:   agent,
			SessionID:   session,
			AuthorID:    access.userID,
		})
		if err != nil {
			return false, err
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	poll := time.NewTicker(250 * time.Millisecond)
	defer poll.Stop()
	settled := false
	stopped := false
	interrupted := false
	for time.Now().Before(deadline) {
		admitted := true
		for i, row := range rows {
			if row.MessageID == "" || row.State == string(gatewayapi.ChatInputStateDelivered) {
				continue
			}
			// Park a send whose response was lost. It reaches the agent on its next run.
			row, err = s.admitChatInput(ctx, client, row, false)
			if err != nil {
				admitted = false
				break
			}
			rows[i] = row
		}
		response, err := client.SessionInterruptWithResponse(ctx, agent, session, nil)
		if err != nil || response.JSON200 == nil {
			break
		}
		interrupted = interrupted || response.JSON200.Interrupted
		status, err := client.SessionActiveWithResponse(ctx, agent)
		if err != nil || status.JSON200 == nil {
			break
		}
		_, running := status.JSON200.Data[session]
		active, err := s.db.queries.GatewayResourceBusy(ctx, "session-execution/"+access.workspaceID+"/"+agent+"/"+session)
		if err != nil {
			break
		}
		admitted = admitted && !active
		// Interrupt again after observing admission. An admitted input can
		// start its run just after the first interrupt.
		if admitted && !running && settled {
			stopped = true
			break
		}
		settled = admitted && !running
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-poll.C:
		}
	}
	if !stopped {
		message := "Could not confirm the agent stopped. Retry Stop."
		if indexed {
			message = "Could not confirm the agent stopped. Queued messages are held. Retry Stop."
		}
		return false, apiutil.NewError(http.StatusBadGateway, "stop_failed", message, nil)
	}

	if indexed {
		err = s.db.queries.GatewayRecoverChatInputs(ctx, gatewaydb.GatewayRecoverChatInputsParams{
			WorkspaceID: access.workspaceID,
			AgentName:   agent,
			SessionID:   session,
		})
		if err != nil {
			return false, err
		}
		params.Stopping = false
		err = s.db.queries.GatewayStopChatInputs(ctx, params)
		if err != nil {
			return false, err
		}
	}
	target, err := s.openCodeTarget(ctx, access.namespace, agent)
	if err != nil {
		return false, err
	}
	query := target.Query()
	query.Set(opencodeLocationQuery, directory)
	target.RawQuery = query.Encode()
	err = s.refreshOpenCodeStatus(ctx, target, access.workspaceID, agent)
	if err != nil {
		return false, err
	}
	if indexed {
		s.notifyChatInput(ctx, gatewaydb.ChatInput{
			WorkspaceID: access.workspaceID,
			AgentName:   agent,
			SessionID:   session,
		})
	}
	return interrupted, nil
}

func (s *Service) notifyChatInput(ctx context.Context, row gatewaydb.ChatInput) {
	err := s.db.queries.GatewayNotifyChatInputs(ctx, gatewaydb.GatewayNotifyChatInputsParams{
		WorkspaceID: row.WorkspaceID,
		AgentName:   row.AgentName,
		SessionID:   pgtype.Text{String: row.SessionID, Valid: true},
	})
	if err != nil {
		slog.ErrorContext(ctx, "notify chat input", "error", err)
	}
	nudge(s.chat.inputWake)
}

func (s *Service) saveChatInput(ctx context.Context, row gatewaydb.ChatInput) (gatewaydb.ChatInput, error) {
	saved, err := s.db.queries.GatewayUpdateChatInput(ctx, gatewaydb.GatewayUpdateChatInputParams{
		ID:        row.ID,
		Content:   row.Content,
		Delivery:  row.Delivery,
		Revision:  row.Revision,
		State:     row.State,
		Error:     row.Error,
		MessageID: row.MessageID,
		Resume:    row.Resume,
	})
	if err == nil {
		nudge(s.chat.inputWake)
	}
	return gatewaydb.ChatInput(saved), err
}

func (s *Service) runChatInputs(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var cursor gatewaydb.GatewayPendingChatInputsParams
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, 8)
	var running sync.Map
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.chat.inputWake:
		case <-ticker.C:
		}
		rows, err := s.db.queries.GatewayPendingChatInputs(ctx, cursor)
		if err != nil {
			slog.ErrorContext(ctx, "read pending chat inputs", "error", err)
			continue
		}
		for _, row := range rows {
			cursor = gatewaydb.GatewayPendingChatInputsParams{
				AfterWorkspaceID: row.WorkspaceID,
				AfterAgentName:   row.AgentName,
				AfterSessionID:   row.SessionID,
			}
			failed := gatewayapi.ChatInputState(row.State) == gatewayapi.ChatInputStateFailed
			if row.Origin == gatewaydb.ChatInputOriginUser && failed && row.MessageID == "" {
				continue
			}
			key := cursor
			if _, busy := running.LoadOrStore(key, struct{}{}); busy {
				continue
			}
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			wg.Go(func() {
				defer func() { running.Delete(key); <-slots }()
				err := s.deliverChatInput(ctx, row)
				if err != nil && ctx.Err() == nil && !agentNotReady(err) {
					slog.ErrorContext(ctx, "deliver chat input", "input", row.ID, "error", err)
				}
			})
		}
		if len(rows) < 64 {
			cursor = gatewaydb.GatewayPendingChatInputsParams{}
			continue
		}
		nudge(s.chat.inputWake)
	}
}

const authorLostAccess = "The author no longer has access to this conversation or its agent. Restore access before retrying."

func chatInputAuthor(row gatewaydb.ChatInput) requestAuth {
	claims := gatewayClaims{
		UserID:         row.AuthorID,
		OrganizationID: row.OrganizationID,
		WorkspaceID:    row.WorkspaceID,
	}
	return requestAuth{
		claims:         &claims,
		userID:         row.AuthorID,
		userName:       row.AuthorName,
		actorID:        row.AuthorID,
		actorName:      row.AuthorName,
		actorType:      requestActorUser,
		workspaceID:    row.WorkspaceID,
		organizationID: row.OrganizationID,
	}
}

func (s *Service) deliverChatInput(ctx context.Context, row gatewaydb.ChatInput) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if row.Origin == gatewaydb.ChatInputOriginWorkflowResult {
		owner, err := s.db.queries.GatewayGetAgentOwner(ctx, gatewaydb.GatewayGetAgentOwnerParams{
			OrganizationID: row.OrganizationID,
			WorkspaceID:    row.WorkspaceID,
			AgentName:      row.AgentName,
		})
		if err != nil {
			return err
		}
		row.AuthorID = owner.OwnerUserID
	}
	ctx = context.WithValue(ctx, authContextKey{}, chatInputAuthor(row))
	access, directory, project, err := s.chatAccess(ctx, row.AgentName, row.SessionID)
	queued := row.State == string(gatewayapi.ChatInputStateQueued)
	if queued && (err == nil || agentNotReady(err)) {
		// A waiting prompt is user activity. This retries a wake its admission
		// lost, and keeps the prompt from an Agent that is stopping.
		if wakeErr := s.wakeAgent(ctx, access.namespace, row.AgentName); wakeErr != nil {
			err = wakeErr
		}
	}
	if err != nil {
		if row.Origin == gatewaydb.ChatInputOriginWorkflowResult {
			return err
		}
		denied, ok := errors.AsType[*apiutil.APIError](err)
		forbidden := ok && denied.Status == http.StatusForbidden
		if errors.Is(err, pgx.ErrNoRows) || forbidden {
			release, lockErr := s.lockChatInputs(ctx, row.WorkspaceID, row.AgentName, row.SessionID, "")
			if lockErr != nil {
				return lockErr
			}
			defer release()
			if _, _, err := s.authorizeChat(ctx, access, row.AgentName, row.SessionID); err != nil {
				return err
			}
			if row.Origin == gatewaydb.ChatInputOriginStepResult {
				_, err := s.db.queries.GatewayFailBackgroundInput(ctx, gatewaydb.GatewayFailBackgroundInputParams{
					ID:    row.ID,
					Error: "The participant who started this work no longer has access to this conversation or its agent.",
				})
				return err
			}
			row.State = string(gatewayapi.ChatInputStateFailed)
			row.Error = authorLostAccess
			_, saveErr := s.saveChatInput(ctx, row)
			return saveErr
		}
		return err
	}
	release, err := s.lockChatInputs(ctx, row.WorkspaceID, row.AgentName, row.SessionID, project)
	if err != nil {
		return nil
	}
	defer release()
	row, err = s.db.queries.GatewayGetChatInput(ctx, gatewaydb.GatewayGetChatInputParams{
		ID:          row.ID,
		WorkspaceID: row.WorkspaceID,
		AgentName:   row.AgentName,
		SessionID:   row.SessionID,
	})
	if err != nil {
		return err
	}
	if row.Origin != gatewaydb.ChatInputOriginUser {
		root, eligible, err := s.authorizeChat(ctx, access, row.AgentName, row.SessionID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if err != nil || !eligible || root.Generation != row.Generation || row.CompletedAt.Valid {
			if row.CompletedAt.Valid {
				return nil
			}
			_, saveErr := s.db.queries.GatewayFailBackgroundInput(ctx, gatewaydb.GatewayFailBackgroundInputParams{
				ID:    row.ID,
				Error: "The destination is no longer available",
			})
			return saveErr
		}
	}
	state := gatewayapi.ChatInputState(row.State)
	finished := state == gatewayapi.ChatInputStateDelivered || state == gatewayapi.ChatInputStateFailed && row.MessageID == ""
	if row.Origin != gatewaydb.ChatInputOriginUser && finished {
		return s.completeBackgroundInput(ctx, access, row)
	}
	switch state {
	case gatewayapi.ChatInputStateQueued, gatewayapi.ChatInputStateSending:
	case gatewayapi.ChatInputStateFailed:
		if row.MessageID == "" {
			return nil
		}
	default:
		return nil
	}
	stopping, err := s.db.queries.GatewayChatInputsStopping(ctx, gatewaydb.GatewayChatInputsStoppingParams{
		WorkspaceID: row.WorkspaceID,
		AgentName:   row.AgentName,
		SessionID:   row.SessionID,
	})
	if err != nil {
		return err
	}
	client, err := s.agentClient(ctx, access.namespace, row.AgentName, s.agents.http)
	if err != nil {
		return err
	}
	if stopping {
		if directory == "" {
			session, err := client.SessionGetWithResponse(ctx, row.AgentName, row.SessionID)
			if err != nil {
				return err
			}
			if session.JSON200 == nil {
				return pgx.ErrNoRows
			}
			directory = session.JSON200.Data.Location.Directory
		}
		_, err := s.settleChatStop(ctx, access, row.AgentName, row.SessionID, directory)
		return err
	}
	if row.MessageID != "" {
		_, err = s.admitChatInput(ctx, client, row, true)
		return err
	}

	head, err := s.db.queries.GatewayHeadChatInput(ctx, gatewaydb.GatewayHeadChatInputParams{
		WorkspaceID: row.WorkspaceID,
		AgentName:   row.AgentName,
		SessionID:   row.SessionID,
	})
	if err != nil {
		return err
	}
	if head.ID != row.ID {
		return nil
	}
	ready, err := s.chatInputReady(ctx, client, row)
	if !ready || err != nil {
		return err
	}
	if row.Origin == gatewaydb.ChatInputOriginStepResult {
		content, err := s.stepResults(ctx, access.namespace, row.ID)
		if err != nil {
			return err
		}
		if content == nil {
			_, err := s.db.queries.GatewayCompleteBackgroundInput(ctx, gatewaydb.GatewayCompleteBackgroundInputParams{
				ID: row.ID,
				Outcome: gatewaydb.NullChatBackgroundOutcome{
					ChatBackgroundOutcome: gatewaydb.ChatBackgroundOutcomeQuiet,
					Valid:                 true,
				},
			})
			return err
		}
		row.Content = content
	}
	if row.Origin == gatewaydb.ChatInputOriginUser {
		var content gatewayapi.ChatInputContent
		if err := json.Unmarshal(row.Content, &content); err != nil {
			return err
		}
		// Model and agent belong to the session in v2. Selecting the current
		// ones again is a no-op.
		selection := gatewayapi.SessionSwitchModelJSONRequestBody{
			Model: gatewayapi.OpencodeModelRef{
				Id:         content.Model.ModelID,
				ProviderID: content.Model.ProviderID,
				Variant:    content.Variant,
			},
		}
		model, err := client.SessionSwitchModelWithResponse(ctx, row.AgentName, row.SessionID, selection)
		if err != nil {
			return err
		}
		if model.StatusCode() != http.StatusNoContent {
			return fmt.Errorf("select model: %s", model.Status())
		}
		if content.Agent != nil {
			body := gatewayapi.SessionSwitchAgentJSONRequestBody{Agent: *content.Agent}
			agent, err := client.SessionSwitchAgentWithResponse(ctx, row.AgentName, row.SessionID, body)
			if err != nil {
				return err
			}
			if agent.StatusCode() != http.StatusNoContent {
				return fmt.Errorf("select agent: %s", agent.Status())
			}
		}
	}
	// Match OpenCode's ascending id prefix, but allocate at admission, since a
	// follow-up may have waited while later steers were submitted.
	row.MessageID = inputworkflow.MessageID(time.Now(), rand.Text()[:14])
	row.State = string(gatewayapi.ChatInputStateSending)
	row, err = s.saveChatInput(ctx, row)
	if err != nil {
		return err
	}
	row, err = s.admitChatInput(ctx, client, row, true)
	if err != nil {
		return err
	}
	delivered := row.Origin == gatewaydb.ChatInputOriginUser && row.State == string(gatewayapi.ChatInputStateDelivered)
	if !delivered {
		return nil
	}
	route := &opencodeRouteMatch{
		Method: http.MethodPost,
		ID:     "session.prompt",
		Params: map[string]string{"sessionID": row.SessionID},
	}
	auth, _ := requestAuthState(ctx)
	return s.recordOpenCodePrompt(ctx, route, auth, row.WorkspaceID, row.AgentName)
}

// Freeze the IDs with the summary so a retried send carries the same evidence.
type queuedContent struct {
	gatewayapi.ChatInputContent
	StepIDs []string `json:"step_ids,omitempty"`
}

// admitChatInput sends an input under its message id. OpenCode keeps the
// first admission of an id, so resending after a lost response never adds a
// second message. Without wake, a lost input waits for the session's next run.
func (s *Service) admitChatInput(ctx context.Context, client gatewayapi.ClientWithResponsesInterface, row gatewaydb.ChatInput, wake bool) (gatewaydb.ChatInput, error) {
	var content queuedContent
	if err := json.Unmarshal(row.Content, &content); err != nil {
		return row, err
	}
	var resume *bool
	if !wake {
		resume = new(false)
	}
	delivery := gatewayapi.OpencodeSessionInboxDelivery(row.Delivery)
	author := chatInputAuthor(row)
	var status int
	switch row.Origin {
	case gatewaydb.ChatInputOriginUser:
		var text strings.Builder
		for _, file := range content.Attachments {
			filePath, _ := json.Marshal("/home/agentz/" + file.Path)
			filename, _ := json.Marshal(file.Filename)
			mime, _ := json.Marshal(file.MediaType)
			data := file
			data.Path = string(filePath)
			data.Filename = string(filename)
			data.MediaType = string(mime)
			err := gatewayPrompts.ExecuteTemplate(&text, "attached-file.tmpl", data)
			if err != nil {
				return row, fmt.Errorf("render attached file prompt: %w", err)
			}
			text.WriteString("\n\n")
		}
		text.WriteString(strings.TrimSpace(content.Text))
		metadata := attributeMessage(nil, author, row.ID.String())
		if actor, ok := (*metadata)[opencodeActorMetadataKey].(gatewayapi.MessageActor); ok {
			actor.TimeZone = knownTimeZone(content.TimeZone)
			(*metadata)[opencodeActorMetadataKey] = actor
		}
		unprocessed, err := s.db.queries.GatewayUnprocessedSteps(ctx, row.ID)
		if err != nil {
			return row, err
		}
		if len(unprocessed) > 0 {
			(*metadata)[unprocessedStepsKey] = unprocessed
		}
		if len(content.Attachments) > 0 {
			(*metadata)[opencodeAttachmentsMetadataKey] = content.Attachments
		}
		prompt := gatewayapi.SessionPromptJSONRequestBody{
			Id:       &row.MessageID,
			Text:     text.String(),
			Metadata: metadata,
			Delivery: &delivery,
			Resume:   resume,
		}
		if content.Skills != nil {
			skills := make([]gatewayapi.OpencodePromptInputSkillAttachment, len(*content.Skills))
			for i, id := range *content.Skills {
				skills[i].Id = id
			}
			prompt.Skills = &skills
		}
		response, err := client.SessionPromptWithResponse(ctx, row.AgentName, row.SessionID, prompt)
		if err != nil {
			return row, err
		}
		status = response.StatusCode()
	default:
		synthetic := gatewayapi.SessionSyntheticJSONRequestBody{
			Id:       &row.MessageID,
			Text:     content.Text,
			Delivery: &delivery,
			Resume:   resume,
		}
		switch row.Origin {
		case gatewaydb.ChatInputOriginStepResult:
			// A step continuation speaks for the participant who started the work.
			description := fmt.Sprintf("%d steps finished", len(content.StepIDs))
			if len(content.StepIDs) == 1 {
				description = "1 step finished"
			}
			metadata := map[string]any{"agentz.dev/steps": content.StepIDs}
			synthetic.Description = &description
			synthetic.Metadata = attributeMessage(&metadata, author, row.ID.String())
		default:
			system := requestAuth{
				actorType: requestActorSystem,
				actorID:   string(row.Origin),
				actorName: "AgentZ",
			}
			synthetic.Text = strings.TrimSpace(workflowNotificationInstruction) + "\n\n" + strings.TrimSpace(content.Text)
			synthetic.Metadata = attributeMessage(nil, system, row.ID.String())
		}
		response, err := client.SessionSyntheticWithResponse(ctx, row.AgentName, row.SessionID, synthetic)
		if err != nil {
			return row, err
		}
		status = response.StatusCode()
	}
	switch {
	case status == http.StatusOK:
		row.State = string(gatewayapi.ChatInputStateDelivered)
		row.Error = ""
	case status < http.StatusBadRequest || status >= http.StatusInternalServerError:
		return row, fmt.Errorf("agent admission is uncertain: %d", status)
	default:
		row.State = string(gatewayapi.ChatInputStateFailed)
		row.MessageID = ""
		row.Error = fmt.Sprintf("The agent rejected this message (%d). Remove or retry it.", status)
	}
	return s.saveChatInput(ctx, row)
}

func (s *Service) chatInputReady(ctx context.Context, client gatewayapi.ClientWithResponsesInterface, row gatewaydb.ChatInput) (bool, error) {
	var pendingPermissions, pendingForms, running bool
	var session *gatewayapi.SessionGetResp
	queue := gatewayapi.ChatInputDelivery(row.Delivery) == gatewayapi.ChatInputDeliveryQueue
	checks, checkCtx := errgroup.WithContext(ctx)
	checks.Go(func() error {
		permissions, err := client.SessionPermissionListWithResponse(checkCtx, row.AgentName, row.SessionID)
		if err != nil {
			return err
		}
		if permissions.JSON200 == nil {
			return errors.New("could not read pending permissions")
		}
		pendingPermissions = len(permissions.JSON200.Data) > 0
		return nil
	})
	checks.Go(func() error {
		forms, err := client.SessionFormListWithResponse(checkCtx, row.AgentName, row.SessionID)
		if err != nil {
			return err
		}
		if forms.JSON200 == nil {
			return errors.New("could not read pending questions")
		}
		pendingForms = len(forms.JSON200.Data) > 0
		return nil
	})
	if queue {
		checks.Go(func() error {
			status, err := client.SessionActiveWithResponse(checkCtx, row.AgentName)
			if err != nil {
				return err
			}
			if status.JSON200 == nil {
				return errors.New("could not read agent status")
			}
			_, running = status.JSON200.Data[row.SessionID]
			return nil
		})
	}
	if queue || row.Directory == "" {
		checks.Go(func() error {
			var err error
			session, err = client.SessionGetWithResponse(checkCtx, row.AgentName, row.SessionID)
			return err
		})
	}
	if err := checks.Wait(); err != nil {
		return false, err
	}
	if session != nil && session.JSON200 == nil {
		if session.JSON404 != nil && row.Origin == gatewaydb.ChatInputOriginUser {
			row.State = string(gatewayapi.ChatInputStateFailed)
			row.Error = authorLostAccess
			_, err := s.saveChatInput(ctx, row)
			return false, err
		}
		return false, errors.New("could not verify the previous turn")
	}
	if pendingPermissions || pendingForms || running {
		return false, nil
	}
	if queue {
		// OpenCode resumes a turn an agent restart cut short.
		if inputworkflow.SessionBusy(session.JSON200.Data) {
			return false, nil
		}
		outcome := session.JSON200.Data.Outcome
		failed := outcome != nil && *outcome == gatewayapi.OpencodeSessionInfoOutcomeFailed
		if failed && !row.Resume && row.Origin == gatewaydb.ChatInputOriginUser {
			row.State = string(gatewayapi.ChatInputStateFailed)
			row.Error = "The previous run stopped with an error. Remove or retry this message to continue."
			_, err := s.saveChatInput(ctx, row)
			return false, err
		}
	}
	return true, nil
}
