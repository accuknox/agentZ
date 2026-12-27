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

	"github.com/accuknox/agentz/internal/agentexec"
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
	// System and API key callers skip the placement lookup in resolveAgentAccess.
	if access.workspaceType == "" {
		workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
			ID:             access.workspaceID,
			OrganizationID: access.organizationID,
		})
		if err != nil {
			return access, "", "", err
		}
		access.workspaceType = workspace.Type
	}
	if access.workspaceType != gatewaydb.WorkspaceTypeCoding {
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

const chatDeliveryTimeout = 20 * time.Second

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
		if result.State == gatewayapi.ChatInputStateSending && result.Error == "" && time.Since(row.UpdatedAt) >= chatDeliveryTimeout {
			result.Error = "Delivery is still unconfirmed. Don’t send this message again."
		}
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
	var stop gatewaydb.ChatInputSession
	if access.installationID != "" {
		// Settlement recovers drafts before clearing Stop. Read the barrier
		// first so a pre-recovery queue can never carry a later confirmation.
		stop, err = s.db.queries.GatewayChatStop(r.Context(), gatewaydb.GatewayChatStopParams{
			WorkspaceID: access.workspaceID,
			AgentName:   agent,
			SessionID:   session,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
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
	err = s.chatState(r.Context(), access, agent, session, stop, &result)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get chat", err))
		return
	}
	if access.installationID == "" {
		result.Stopping, err = s.db.queries.GatewayChatInputsStopping(r.Context(), gatewaydb.GatewayChatInputsStoppingParams{
			WorkspaceID: access.workspaceID,
			AgentName:   agent,
			SessionID:   session,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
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
	uid, routeErr := s.checkChatRoute(r.Context(), access, agent, session)
	if routeErr != nil && uid == "" {
		apiutil.WriteError(w, r, mapGatewayStoreError("submit message", routeErr))
		return
	}
	release, err := s.lockChatInputs(r.Context(), access.workspaceID, agent, session, project)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("submit message", err))
		return
	}
	release = sync.OnceFunc(release)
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
		AuthorName:     requestMessageActor(auth).Name,
		Directory:      directory,
		Content:        raw,
		Delivery:       string(input.Delivery),
		Generation:     root.Generation,
		ExpectedUid:    uid,
		ReplayOnly:     routeErr != nil,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		if routeErr != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("submit message", routeErr))
			return
		}
		pending := gatewaydb.GatewayChatInputsStoppingParams{
			WorkspaceID: access.workspaceID,
			AgentName:   agent,
			SessionID:   session,
		}
		stopping, checkErr := s.db.queries.GatewayChatInputsStopping(r.Context(), pending)
		if checkErr != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(checkErr))
			return
		}
		if stopping {
			refusal := apiutil.NewError(
				http.StatusConflict, "session_stopping",
				"This conversation is stopping. Wait for confirmation before sending.", nil,
			)
			apiutil.WriteError(w, r, refusal)
			return
		}
		conflict := apiutil.NewError(http.StatusConflict, "input_conflict", "This request ID belongs to another message.", err)
		apiutil.WriteError(w, r, conflict)
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	release()
	if row.State == string(gatewayapi.ChatInputStateQueued) {
		if access.installationID == "" {
			s.wakeAgent(r.Context(), access.namespace, agent)
		}
		s.notifyChatInput(r.Context(), row)
	}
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
	remove := input.Action == gatewayapi.ChatInputUpdateActionRemove
	if !remove {
		if _, err := s.checkChatRoute(r.Context(), access, agent, session); err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("update message", err))
			return
		}
	}
	release, err := s.lockChatInputs(r.Context(), access.workspaceID, agent, session, project)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("update message", err))
		return
	}
	release = sync.OnceFunc(release)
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
	if access.installationID != "" && !remove {
		stopping, err := s.db.queries.GatewayChatInputsStopping(r.Context(), gatewaydb.GatewayChatInputsStoppingParams{
			WorkspaceID: access.workspaceID,
			AgentName:   agent,
			SessionID:   session,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		editable = !stopping
	}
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
	release()
	if row.State == string(gatewayapi.ChatInputStateQueued) {
		if access.installationID == "" {
			s.wakeAgent(r.Context(), access.namespace, agent)
		}
	}
	result, err := chatInputView(row)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, result)
}

// stopOpenCodeSession records Stop before it needs the Agent, so an
// unreachable Agent or a restart leaves it pending instead of losing it.
func (s *Service) stopOpenCodeSession(w http.ResponseWriter, r *http.Request, route *opencodeRouteMatch, agent string) {
	session := route.Params["sessionID"]
	access, directory, _, err := s.chatAccess(r.Context(), agent, session)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get chat", err))
		return
	}
	if access.installationID != "" {
		s.stopRemoteSession(w, r, access, agent, session)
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

	interrupted, err := s.settleChatStop(r.Context(), access, agent, session, directory, stopWait)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("stop conversation", err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.OpencodeSessionInterruptResponse{Interrupted: interrupted})
}

const (
	// stopWait covers the usual cleanup of running steps. It stays below the
	// time others wait for the admission lock.
	stopWait = 15 * time.Second
	// stopRepairWait keeps one unsettled Stop from delaying the repair of
	// other conversations.
	stopRepairWait = 3 * time.Second
	// stopPendingCode reports a saved Stop that has not settled yet.
	stopPendingCode = "stop_pending"
)

// settleChatStop moves a durable Stop toward confirmation while the caller
// holds the admission lock. Every part is safe to repeat after a restart. The
// barrier clears only once steps, admission and native execution have settled.
func (s *Service) settleChatStop(ctx context.Context, access resourceAccess, agent, session, directory string, wait time.Duration) (bool, error) {
	chat := gatewaydb.ChatInput{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	}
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
		StopActor:   access.userID,
	}
	closeSteps := func() (bool, error) { return true, nil }
	if indexed {
		err = s.db.queries.GatewayStopChatInputs(ctx, params)
		if err != nil {
			return false, err
		}
		s.notifyChatInput(ctx, chat)
		last, err := s.db.queries.GatewayLastChatDispatch(ctx, gatewaydb.GatewayLastChatDispatchParams{
			WorkspaceID: access.workspaceID,
			AgentName:   agent,
			SessionID:   session,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return false, err
		}
		if err == nil {
			target := chatTarget(access.namespace, last)
			closeSteps = func() (bool, error) { return s.execution().Close(ctx, target, last.DispatchID) }
		}
	}
	// Steps stop even while the Agent is unreachable.
	stepsSettled, err := closeSteps()
	if err != nil {
		return false, err
	}
	// Only a running OpenCode can show that the turn will not resume.
	if err := s.wakeAgent(ctx, access.namespace, agent); err != nil {
		return false, err
	}
	client, err := s.agentClient(ctx, access.namespace, agent, s.agents.http)
	if err != nil {
		return false, err
	}
	deadline := time.Now().Add(wait)
	poll := time.NewTicker(250 * time.Millisecond)
	defer poll.Stop()
	admitted := !indexed
	settled := false
	stopped := false
	interrupted := false
	for time.Now().Before(deadline) {
		if !admitted {
			admitted, err = s.holdChatInput(ctx, access, agent, session, nil)
			if err != nil {
				return false, err
			}
		}
		if !stepsSettled {
			stepsSettled, err = closeSteps()
			if err != nil {
				return false, err
			}
		}
		running, idle, err := agentexec.Interrupt(ctx, client, agent, session)
		interrupted = interrupted || running
		if err != nil {
			slog.WarnContext(ctx, "interrupt conversation", "session", session, "error", err)
			break
		}
		active, err := s.db.queries.GatewayResourceBusy(ctx, "session-execution/"+access.workspaceID+"/"+agent+"/"+session)
		if err != nil {
			break
		}
		quiet := admitted && stepsSettled && idle && !active
		// Interrupt again after observing admission. An admitted input can
		// start its run just after the first interrupt.
		if quiet && settled {
			stopped = true
			break
		}
		settled = quiet
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-poll.C:
		}
	}
	if !stopped {
		message := "Could not confirm the agent stopped. Retry Stop."
		if indexed {
			message = "The control plane will keep trying to stop the agent. Queued messages are on hold until the agent stops."
		}
		return false, apiutil.NewError(http.StatusBadGateway, stopPendingCode, message, nil)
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
	if directory == "" {
		native, err := client.SessionGetWithResponse(ctx, agent, session)
		if err != nil {
			return false, err
		}
		if native.JSON200 != nil {
			directory = native.JSON200.Data.Location.Directory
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
		s.notifyChatInput(ctx, chat)
	}
	return interrupted, nil
}

// holdChatInput resolves the dispatch Stop found in flight. It reports whether
// none is left.
func (s *Service) holdChatInput(ctx context.Context, access resourceAccess, agent, session string, stop *gatewaydb.ChatInputSession) (bool, error) {
	head, err := s.db.queries.GatewayHeadChatInput(ctx, gatewaydb.GatewayHeadChatInputParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && head.MessageID == "" {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if stop != nil && (head.DispatchID > stop.StopThrough || head.Generation != stop.StopGeneration || head.AgentUid != stop.StopAgentUid) {
		return false, agentexec.ErrConflict
	}
	if _, err := s.admitChatInput(ctx, access, head, true); err != nil {
		slog.WarnContext(ctx, "resolve input for Stop", "input", head.ID, "error", err)
		return false, nil
	}
	return true, nil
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

const chatDeliveriesPerTarget = 8

func (s *Service) runChatInputs(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	shared := make(chan struct{}, 24)
	queues := make(map[pgtype.UUID]chan gatewaydb.GatewayChatInputTargetsRow)
	var running sync.Map
	for {
		var tick bool
		select {
		case <-ctx.Done():
			return
		case <-s.chat.inputWake:
		case <-ticker.C:
			tick = true
		}
		targets, err := s.db.queries.GatewayChatInputTargets(ctx)
		if err != nil {
			slog.ErrorContext(ctx, "read pending chat targets", "error", err)
			continue
		}
		next := make(map[pgtype.UUID]chan gatewaydb.GatewayChatInputTargetsRow, len(targets))
		for _, target := range targets {
			id := target.InstallationID
			queue := queues[id]
			delete(queues, id)
			if queue == nil {
				queue = make(chan gatewaydb.GatewayChatInputTargetsRow, 1)
				pool := shared
				if !id.Valid {
					// Hosted retains its full capacity even if all remote workers stall.
					pool = make(chan struct{}, chatDeliveriesPerTarget-1)
				}
				wg.Go(func() { s.runChatTarget(ctx, queue, pool, &running) })
			}
			next[id] = queue
			if target.Offline && !tick {
				continue
			}
			// Only the latest pending workspace list matters.
			select {
			case <-queue:
			default:
			}
			queue <- target
		}
		for _, queue := range queues {
			close(queue)
		}
		queues = next
	}
}

// Each installation pages independently so one slow worker cannot occupy
// all the delivery slots or block the next installation's first page.
func (s *Service) runChatTarget(ctx context.Context, queue <-chan gatewaydb.GatewayChatInputTargetsRow, shared chan struct{}, running *sync.Map) {
	var wg sync.WaitGroup
	defer wg.Wait()
	slots := make(chan struct{}, chatDeliveriesPerTarget)
	reserved := make(chan struct{}, 1)
	var offline bool
	var cursor gatewaydb.GatewayPendingChatInputsParams
	for {
		if cursor.WorkspaceIds == nil {
			select {
			case <-ctx.Done():
				return
			case target, ok := <-queue:
				if !ok {
					return
				}
				cursor.WorkspaceIds, offline = target.WorkspaceIds, target.Offline
			}
		}
		rows, err := s.db.queries.GatewayPendingChatInputs(ctx, cursor)
		if err != nil {
			slog.ErrorContext(ctx, "read pending chat inputs", "error", err)
			cursor = gatewaydb.GatewayPendingChatInputsParams{}
			continue
		}
		checked := make(map[[3]string]bool)
		for _, row := range rows {
			cursor.AfterWorkspaceID = row.WorkspaceID
			cursor.AfterAgentName = row.AgentName
			cursor.AfterSessionID = row.SessionID
			failed := gatewayapi.ChatInputState(row.State) == gatewayapi.ChatInputStateFailed
			if row.Origin == gatewaydb.ChatInputOriginUser && failed && row.MessageID == "" {
				continue
			}
			input := gatewaydb.ChatInput{
				ID:             row.ID,
				WorkspaceID:    row.WorkspaceID,
				AgentName:      row.AgentName,
				SessionID:      row.SessionID,
				OrganizationID: row.OrganizationID,
				AuthorID:       row.AuthorID,
				AuthorName:     row.AuthorName,
				Directory:      row.Directory,
				Resume:         row.Resume,
				Delivery:       row.Delivery,
				State:          row.State,
				Revision:       row.Revision,
				MessageID:      row.MessageID,
				Origin:         row.Origin,
				Generation:     row.Generation,
				AgentUid:       row.AgentUid,
			}
			// Offline, queued work can only advance on author revocation.
			// Never use a shared check to authorize delivery.
			if offline && (row.Origin == gatewaydb.ChatInputOriginUser || row.State == string(gatewayapi.ChatInputStateQueued)) {
				if row.Origin == gatewaydb.ChatInputOriginWorkflowResult {
					continue
				}
				author := [3]string{row.WorkspaceID, row.AgentName, row.AuthorID}
				if !checked[author] {
					check, cancel := context.WithTimeout(ctx, chatDeliveryTimeout)
					check = placedAgents(context.WithValue(check, authContextKey{}, chatInputAuthor(input)))
					_, err := s.resolveAgentAccess(check, row.AgentName, authorization.OperationUseSharedAgent)
					cancel()
					checked[author] = err == nil
				}
				if checked[author] {
					continue
				}
			}
			key := [3]string{row.WorkspaceID, row.AgentName, row.SessionID}
			if _, busy := running.LoadOrStore(key, struct{}{}); busy {
				continue
			}
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			// Reserve one delivery per installation even when all shared slots are busy.
			var slot chan struct{}
			select {
			case reserved <- struct{}{}:
				slot = reserved
			case shared <- struct{}{}:
				slot = shared
			case <-ctx.Done():
				return
			}
			wg.Go(func() {
				defer func() { running.Delete(key); <-slot; <-slots }()
				err := s.deliverChatInput(ctx, input)
				if err != nil && ctx.Err() == nil && !agentNotReady(err) {
					slog.ErrorContext(ctx, "deliver chat input", "input", row.ID, "error", err)
				}
			})
		}
		if len(rows) < 64 {
			cursor = gatewaydb.GatewayPendingChatInputsParams{}
		}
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
	ctx, cancel := context.WithTimeout(ctx, chatDeliveryTimeout)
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
	ctx = placedAgents(context.WithValue(ctx, authContextKey{}, chatInputAuthor(row)))
	access, _, project, err := s.chatAccess(ctx, row.AgentName, row.SessionID)
	queued := row.State == string(gatewayapi.ChatInputStateQueued)
	active := queued || row.State == string(gatewayapi.ChatInputStateSending)
	if active && access.installationID == "" && (err == nil || agentNotReady(err)) {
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
			current, err := s.reloadChatInput(ctx, row)
			if err != nil || current.Revision != row.Revision {
				return err
			}
			if current.State == string(gatewayapi.ChatInputStateFailed) && current.Error == authorLostAccess {
				return nil
			}
			current.State = string(gatewayapi.ChatInputStateFailed)
			current.Error = authorLostAccess
			_, saveErr := s.saveChatInput(ctx, current)
			return saveErr
		}
		return err
	}
	var checkErr error
	if queued {
		var ready bool
		if access.installationID != "" {
			stopping, err := s.db.queries.GatewayChatInputsStopping(ctx, gatewaydb.GatewayChatInputsStoppingParams{
				WorkspaceID: row.WorkspaceID,
				AgentName:   row.AgentName,
				SessionID:   row.SessionID,
			})
			if err != nil || stopping {
				return err
			}
		}
		ready, checkErr = s.chatReady(ctx, access, row)
		if errors.Is(checkErr, agentexec.ErrPreviousRun) && (row.Resume || row.Origin != gatewaydb.ChatInputOriginUser) {
			checkErr = nil
		}
		if checkErr != nil && !errors.Is(checkErr, agentexec.ErrPreviousRun) && !errors.Is(checkErr, inputworkflow.ErrSessionNotFound) {
			return checkErr
		}
		if !ready && checkErr == nil {
			return nil
		}
	}
	if access.installationID != "" && active {
		if err := s.applyScheduleRestrictions(ctx, access, row.AgentName); err != nil {
			return err
		}
		fresh, _, _, err := s.chatAccess(ctx, row.AgentName, row.SessionID)
		if err != nil {
			return err
		}
		if fresh.installationID != access.installationID || fresh.owner.UID != access.owner.UID || fresh.workspaceID != row.WorkspaceID {
			return agentexec.ErrConflict
		}
		access = fresh
	}
	row, err = s.reserveChatInput(ctx, access, row, project, checkErr)
	if err != nil || row.MessageID == "" {
		return err
	}
	if row.State == string(gatewayapi.ChatInputStateDelivered) {
		return s.completeBackgroundInput(ctx, access, row)
	}
	row, err = s.admitChatInput(ctx, access, row, false)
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

func (s *Service) reloadChatInput(ctx context.Context, row gatewaydb.ChatInput) (gatewaydb.ChatInput, error) {
	return s.db.queries.GatewayGetChatInput(ctx, gatewaydb.GatewayGetChatInputParams{
		ID:          row.ID,
		WorkspaceID: row.WorkspaceID,
		AgentName:   row.AgentName,
		SessionID:   row.SessionID,
	})
}

// reserveChatInput checks that the observed revision is still the head and
// freezes its delivery under the admission lock. Native IO happens outside it.
func (s *Service) reserveChatInput(ctx context.Context, access resourceAccess, candidate gatewaydb.ChatInput, project string, checkErr error) (gatewaydb.ChatInput, error) {
	var none gatewaydb.ChatInput
	release, err := s.lockChatInputs(ctx, candidate.WorkspaceID, candidate.AgentName, candidate.SessionID, project)
	if err != nil {
		return none, err
	}
	defer release()
	var row gatewaydb.ChatInput
	if candidate.State == string(gatewayapi.ChatInputStateQueued) {
		row, err = s.db.queries.GatewayHeadChatInput(ctx, gatewaydb.GatewayHeadChatInputParams{
			WorkspaceID: candidate.WorkspaceID,
			AgentName:   candidate.AgentName,
			SessionID:   candidate.SessionID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return none, nil
		}
	} else {
		row, err = s.reloadChatInput(ctx, candidate)
	}
	if err != nil || row.ID != candidate.ID || row.Revision != candidate.Revision || row.CompletedAt.Valid {
		return none, err
	}
	root, eligible, err := s.authorizeChat(ctx, access, row.AgentName, row.SessionID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return none, err
	}
	background := row.Origin != gatewaydb.ChatInputOriginUser
	if root.SessionID == "" || err != nil || root.Generation != row.Generation || background && !eligible {
		if !background {
			return none, pgx.ErrNoRows
		}
		_, err := s.db.queries.GatewayFailBackgroundInput(ctx, gatewaydb.GatewayFailBackgroundInputParams{
			ID:    row.ID,
			Error: "The destination is no longer available",
		})
		return none, err
	}
	stopping, err := s.db.queries.GatewayChatInputsStopping(ctx, gatewaydb.GatewayChatInputsStoppingParams{
		WorkspaceID: row.WorkspaceID,
		AgentName:   row.AgentName,
		SessionID:   row.SessionID,
	})
	if err != nil || stopping {
		return none, err
	}
	state := gatewayapi.ChatInputState(row.State)
	if background && state == gatewayapi.ChatInputStateDelivered {
		return row, nil
	}
	if background && state == gatewayapi.ChatInputStateFailed && row.MessageID == "" {
		return none, s.completeBackgroundInput(ctx, access, row)
	}
	if row.MessageID != "" && (state == gatewayapi.ChatInputStateSending || state == gatewayapi.ChatInputStateFailed) {
		return row, nil
	}
	if state != gatewayapi.ChatInputStateQueued {
		return none, nil
	}
	if checkErr != nil {
		if background {
			return none, checkErr
		}
		row.State = string(gatewayapi.ChatInputStateFailed)
		row.Error = authorLostAccess
		if errors.Is(checkErr, agentexec.ErrPreviousRun) {
			row.Error = "The previous run stopped with an error. Remove or retry this message to continue."
		}
		_, err := s.saveChatInput(ctx, row)
		return none, err
	}
	if row.Origin == gatewaydb.ChatInputOriginStepResult && access.installationID == "" {
		content, err := s.stepResults(ctx, access.namespace, row.ID)
		if err != nil {
			return none, err
		}
		if content == nil {
			_, err := s.db.queries.GatewayCompleteBackgroundInput(ctx, gatewaydb.GatewayCompleteBackgroundInputParams{
				ID: row.ID,
				Outcome: gatewaydb.NullChatBackgroundOutcome{
					ChatBackgroundOutcome: gatewaydb.ChatBackgroundOutcomeQuiet,
					Valid:                 true,
				},
			})
			return none, err
		}
		row.Content = content
	}
	if !background {
		steps, err := s.db.queries.GatewayUnprocessedSteps(ctx, row.ID)
		if err != nil {
			return none, err
		}
		if len(steps) > 0 {
			var content queuedContent
			if err := json.Unmarshal(row.Content, &content); err != nil {
				return none, err
			}
			content.UnprocessedSteps = steps
			row.Content, err = json.Marshal(content)
			if err != nil {
				return none, err
			}
		}
	}
	row.MessageID = inputworkflow.MessageID(time.Now(), rand.Text()[:14])
	row.State = string(gatewayapi.ChatInputStateSending)
	return s.saveChatInput(ctx, row)
}

type queuedContent struct {
	gatewayapi.ChatInputContent
	StepIDs          []string `json:"step_ids,omitempty"`
	UnprocessedSteps []string `json:"unprocessed_steps,omitempty"`
}

func chatTarget(namespace string, row gatewaydb.ChatInput) agentexec.Target {
	return agentexec.Target{
		Namespace:   namespace,
		WorkspaceID: row.WorkspaceID,
		Agent:       row.AgentName,
		AgentUID:    row.AgentUid,
		Session:     row.SessionID,
		Generation:  row.Generation,
	}
}

func (s *Service) admitChatInput(ctx context.Context, access resourceAccess, row gatewaydb.ChatInput, hold bool) (gatewaydb.ChatInput, error) {
	var content queuedContent
	if err := json.Unmarshal(row.Content, &content); err != nil {
		return row, err
	}
	actor := requestMessageActor(chatInputAuthor(row))
	if row.Origin == gatewaydb.ChatInputOriginWorkflowResult {
		actor = requestMessageActor(requestAuth{
			actorType: requestActorSystem,
			actorID:   string(row.Origin),
			actorName: "AgentZ",
		})
	}
	actor.TimeZone = knownTimeZone(content.TimeZone)
	input := agentexec.Input{
		Target:           chatTarget(access.namespace, row),
		ID:               row.ID,
		DispatchID:       row.DispatchID,
		MessageID:        row.MessageID,
		Actor:            actor,
		Delivery:         gatewayapi.OpencodeSessionInboxDelivery(row.Delivery),
		Content:          content.ChatInputContent,
		StepIDs:          content.StepIDs,
		UnprocessedSteps: content.UnprocessedSteps,
		Synthetic:        row.Origin != gatewaydb.ChatInputOriginUser,
	}
	status, err := s.dispatchChat(ctx, access, input, hold)
	switch {
	case errors.Is(err, agentexec.ErrHeld) && hold:
		row.State = string(gatewayapi.ChatInputStateRecovered)
		row.MessageID = ""
		row.Error = ""
	case err != nil:
		return row, err
	case status == http.StatusOK:
		row.State = string(gatewayapi.ChatInputStateDelivered)
		row.Error = ""
	default:
		row.State = string(gatewayapi.ChatInputStateFailed)
		row.MessageID = ""
		row.Error = fmt.Sprintf("The agent rejected this message (%d). Remove or retry it.", status)
	}
	saved, err := s.saveChatInput(ctx, row)
	if !errors.Is(err, pgx.ErrNoRows) {
		return saved, err
	}
	// Replicas can resolve the same dispatch outside the admission lock.
	// Only the writer that saved the receipt should record the prompt.
	current, readErr := s.reloadChatInput(ctx, row)
	if readErr != nil {
		return gatewaydb.ChatInput{}, readErr
	}
	superseded := current.Revision > row.Revision && current.DispatchID == row.DispatchID && current.MessageID == row.MessageID &&
		current.State == row.State && current.Error == row.Error
	if superseded {
		return gatewaydb.ChatInput{}, nil
	}
	return gatewaydb.ChatInput{}, err
}
