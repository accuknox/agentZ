package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type chatSessionCursor struct {
	UpdatedAt time.Time `json:"updated_at"`
	AgentName string    `json:"agent_name"`
	SessionID string    `json:"session_id"`
}

type chatSessionGroupKey struct {
	GroupBy gatewayapi.ChatSessionGroupBy
	Value   string
}

type chatSessionEvents struct {
	mu       sync.Mutex
	watchers map[string]map[chan uint64]uint64
}

// ListChatSessions handles GET /api/chat-session.
func (s *Service) ListChatSessions(w http.ResponseWriter, r *http.Request, params gatewayapi.ListChatSessionsParams) {
	access, apiErr := s.resolveAgentAccess(r.Context(), "", authorization.OperationListAgents)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	capabilities, err := s.agentCapabilityProjections(r.Context(), access, "")
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	accessibleAgentNames := usableAgentNames(nil, capabilities)
	slices.Sort(accessibleAgentNames)
	agentNames := accessibleAgentNames
	if params.AgentName != nil {
		agentNames = []string{}
		capability, ok := capabilities[*params.AgentName]
		if ok && capability.Use {
			agentNames = []string{*params.AgentName}
		}
	}
	limit := int32(10)
	if params.Limit != nil {
		limit = *params.Limit
	}
	if limit < 1 || limit > 50 {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"limit must be between 1 and 50",
			errBadRequest,
		))
		return
	}
	auth, _ := requestAuthState(r.Context())
	var ownerID pgtype.Text
	if auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding {
		ownerID = pgtype.Text{String: access.claims.UserID, Valid: true}
	}
	shelf := gatewayapi.ChatSessionShelfActive
	if params.Shelf != nil {
		shelf = *params.Shelf
	}
	groupBy := gatewayapi.ChatSessionGroupByNone
	if params.GroupBy != nil {
		groupBy = *params.GroupBy
	}
	if shelf == gatewayapi.ChatSessionShelfPinned {
		groupBy = gatewayapi.ChatSessionGroupByNone
	}
	search := ""
	if params.Search != nil {
		search = strings.TrimSpace(*params.Search)
		length := utf8.RuneCountInString(search)
		if search != "" && (length < 3 || length > 200) {
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusBadRequest,
				"invalid_request",
				"search must contain between 3 and 200 characters",
				errBadRequest,
			))
			return
		}
	}
	if (params.ActiveAgentName == nil) != (params.ActiveSessionId == nil) {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"active_agent_name and active_session_id must be provided together",
			errBadRequest,
		))
		return
	}

	location := time.UTC
	if groupBy == gatewayapi.ChatSessionGroupByDate {
		if params.TimeZone == nil {
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusBadRequest,
				"invalid_request",
				"time_zone is required when grouping by date",
				errBadRequest,
			))
			return
		}
		location, err = time.LoadLocation(*params.TimeZone)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusBadRequest,
				"invalid_request",
				"time_zone is invalid",
				err,
			))
			return
		}
	}
	now := time.Now().In(location)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, location)
	yesterday := today.AddDate(0, 0, -1)
	previousWeek := today.AddDate(0, 0, -6)

	activeGroup := ""
	if params.ActiveAgentName != nil && slices.Contains(agentNames, *params.ActiveAgentName) {
		switch groupBy {
		case gatewayapi.ChatSessionGroupByAgent:
			activeGroup = *params.ActiveAgentName
		case gatewayapi.ChatSessionGroupByStatus,
			gatewayapi.ChatSessionGroupByDate,
			gatewayapi.ChatSessionGroupByProject:
			row, getErr := s.queries.GatewayGetChatSessionGroup(
				r.Context(),
				gatewaydb.GatewayGetChatSessionGroupParams{
					WorkspaceID: access.workspaceID,
					AgentName:   *params.ActiveAgentName,
					SessionID:   *params.ActiveSessionId,
					OwnerID:     ownerID,
				},
			)
			if errors.Is(getErr, pgx.ErrNoRows) {
				break
			}
			if getErr != nil {
				apiutil.WriteInternalError(w, r, fmt.Errorf("get active chat session group: %w", getErr))
				return
			}
			switch groupBy {
			case gatewayapi.ChatSessionGroupByProject:
				activeGroup = row.ProjectID.String
			case gatewayapi.ChatSessionGroupByStatus:
				activeGroup = string(row.Status)
			case gatewayapi.ChatSessionGroupByDate:
				activeGroup = chatSessionDateGroup(
					row.SourceUpdatedAt.Time,
					today,
					yesterday,
					previousWeek,
				)
			}
		}
	}

	var projectID pgtype.Text
	if params.ProjectId != nil {
		projectID = pgtype.Text{String: *params.ProjectId, Valid: true}
	}
	var groupAgent pgtype.Text
	var groupStatus gatewaydb.NullChatSessionStatus
	var groupSince, groupBefore pgtype.Timestamptz
	groupValue := ""
	if params.GroupKey != nil {
		if groupBy == gatewayapi.ChatSessionGroupByNone {
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusBadRequest,
				"invalid_request",
				"group_key requires grouped results",
				errBadRequest,
			))
			return
		}
		key, decodeErr := decodeChatSessionGroupKey(*params.GroupKey)
		if decodeErr != nil || key.GroupBy != groupBy {
			if decodeErr == nil {
				decodeErr = errBadRequest
			}
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusBadRequest,
				"invalid_request",
				"group_key is invalid",
				decodeErr,
			))
			return
		}
		groupValue = key.Value
		switch groupBy {
		case gatewayapi.ChatSessionGroupByProject:
			projectID = pgtype.Text{String: groupValue, Valid: true}
		case gatewayapi.ChatSessionGroupByAgent:
			if !slices.Contains(accessibleAgentNames, groupValue) {
				apiutil.WriteError(w, r, apiutil.NewError(
					http.StatusBadRequest,
					"invalid_request",
					"group_key is invalid",
					errBadRequest,
				))
				return
			}
			groupAgent = pgtype.Text{String: groupValue, Valid: true}
		case gatewayapi.ChatSessionGroupByStatus:
			status := gatewaydb.ChatSessionStatus(groupValue)
			switch status {
			case gatewaydb.ChatSessionStatusBusy, gatewaydb.ChatSessionStatusRetry, gatewaydb.ChatSessionStatusIdle:
			default:
				apiutil.WriteError(w, r, apiutil.NewError(
					http.StatusBadRequest,
					"invalid_request",
					"group_key is invalid",
					errBadRequest,
				))
				return
			}
			groupStatus = gatewaydb.NullChatSessionStatus{
				ChatSessionStatus: status,
				Valid:             true,
			}
		case gatewayapi.ChatSessionGroupByDate:
			switch gatewayapi.ChatSessionDateBucket(groupValue) {
			case gatewayapi.ChatSessionDateBucketToday:
				groupSince = pgtype.Timestamptz{Time: today, Valid: true}
			case gatewayapi.ChatSessionDateBucketYesterday:
				groupSince = pgtype.Timestamptz{Time: yesterday, Valid: true}
				groupBefore = pgtype.Timestamptz{Time: today, Valid: true}
			case gatewayapi.ChatSessionDateBucketPrevious7Days:
				groupSince = pgtype.Timestamptz{Time: previousWeek, Valid: true}
				groupBefore = pgtype.Timestamptz{Time: yesterday, Valid: true}
			case gatewayapi.ChatSessionDateBucketOlder:
				groupBefore = pgtype.Timestamptz{Time: previousWeek, Valid: true}
			default:
				apiutil.WriteError(w, r, apiutil.NewError(
					http.StatusBadRequest,
					"invalid_request",
					"group_key is invalid",
					errBadRequest,
				))
				return
			}
		}
	}

	cursor, err := decodeChatSessionCursor(params.PageToken)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"page_token is invalid",
			err,
		))
		return
	}

	var agentName pgtype.Text
	if params.AgentName != nil {
		agentName = pgtype.Text{String: *params.AgentName, Valid: true}
	}
	participantIDs := []string{}
	if params.ParticipantUserId != nil {
		participantIDs = *params.ParticipantUserId
	}
	includeWorkflowRuns := auth.workspaceType != agentzv1alpha1.WorkspaceTypeCoding &&
		params.IncludeWorkflowRuns != nil && *params.IncludeWorkflowRuns
	response := gatewayapi.ListChatSessionsResponse{
		Groups:             []gatewayapi.ChatSessionGroup{},
		HasNextPage:        false,
		NextPageToken:      "",
		ParticipantFilters: []gatewayapi.ChatSessionParticipant{},
		Sessions:           []gatewayapi.ChatSession{},
	}

	includeFilterOptions := params.IncludeFilterOptions == nil || *params.IncludeFilterOptions
	if includeFilterOptions && shelf == gatewayapi.ChatSessionShelfActive && len(agentNames) > 0 {
		query := gatewaydb.GatewayCountChatSessionShelvesParams{
			ViewerID:            access.userID,
			WorkspaceID:         access.workspaceID,
			AgentNames:          agentNames,
			OwnerID:             ownerID,
			IncludeWorkflowRuns: includeWorkflowRuns,
			SearchSet:           search != "",
			Search:              search,
			ParticipantUserIds:  participantIDs,
		}
		counts, countErr := s.queries.GatewayCountChatSessionShelves(r.Context(), query)
		if countErr != nil {
			apiutil.WriteInternalError(w, r, fmt.Errorf("count chat session shelves: %w", countErr))
			return
		}
		response.ArchivedCount = counts.Archived
		response.SnoozedCount = counts.Snoozed
	}
	if includeFilterOptions && len(agentNames) > 0 {
		filterRows, filterErr := s.queries.GatewayListChatSessionFilterUsers(
			r.Context(),
			gatewaydb.GatewayListChatSessionFilterUsersParams{
				OwnerID:             ownerID,
				AgentNames:          agentNames,
				WorkspaceID:         access.workspaceID,
				IncludeWorkflowRuns: includeWorkflowRuns,
			},
		)
		if filterErr != nil {
			apiutil.WriteInternalError(w, r, fmt.Errorf("list chat session participant filters: %w", filterErr))
			return
		}
		response.ParticipantFilters = make([]gatewayapi.ChatSessionParticipant, 0, len(filterRows))
		for _, row := range filterRows {
			var image *string
			if row.Image.Valid {
				image = &row.Image.String
			}
			response.ParticipantFilters = append(response.ParticipantFilters, gatewayapi.ChatSessionParticipant{
				Id:    row.ID,
				Name:  row.Name,
				Email: openapi_types.Email(row.Email),
				Image: image,
			})
		}
	}

	if groupBy == gatewayapi.ChatSessionGroupByProject {
		if !ownerID.Valid {
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusBadRequest,
				"invalid_request",
				"Project groups require a coding workspace",
				errBadRequest,
			))
			return
		}
		projects, err := s.queries.GatewayListCodingProjects(
			r.Context(),
			gatewaydb.GatewayListCodingProjectsParams{
				WorkspaceID: access.workspaceID,
				OwnerID:     ownerID.String,
			},
		)
		if err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
		for _, project := range projects {
			if projectID.Valid && project.ID != projectID.String {
				continue
			}
			group := chatSessionGroup(groupBy, project.ID, activeGroup)
			group.Label = project.Name
			group.Project = &gatewayapi.CodingProject{
				Id:            project.ID,
				Name:          project.Name,
				Repository:    project.Repository,
				RepositoryId:  project.RepositoryID,
				DefaultBranch: project.DefaultBranch,
				CreatedAt:     project.CreatedAt.Time,
			}
			if project.LastAgentName.Valid {
				group.Project.LastAgentName = &project.LastAgentName.String
			}
			response.Groups = append(response.Groups, group)
		}
		if params.GroupKey == nil {
			apiutil.WriteJSON(w, http.StatusOK, response)
			return
		}
		if len(response.Groups) != 1 {
			apiutil.WriteError(w, r, mapGatewayStoreError("get project", pgx.ErrNoRows))
			return
		}
	}
	hasAgents := len(agentNames) > 0
	grouped := groupBy != gatewayapi.ChatSessionGroupByNone
	groupSelected := params.GroupKey != nil
	switch {
	case hasAgents && grouped && search != "" && !groupSelected:
		groups, searchErr := s.searchChatSessionGroups(
			r.Context(),
			gatewaydb.GatewaySearchGroupedChatSessionsParams{
				ViewerID:            access.userID,
				Shelf:               string(shelf),
				OwnerID:             ownerID,
				PageSize:            limit + 1,
				GroupBy:             string(groupBy),
				TodayStart:          today,
				YesterdayStart:      yesterday,
				PreviousWeekStart:   previousWeek,
				WorkspaceID:         access.workspaceID,
				AgentNames:          agentNames,
				IncludeWorkflowRuns: includeWorkflowRuns,
				AgentName:           agentName,
				Search:              search,
				ParticipantUserIds:  participantIDs,
			},
			activeGroup,
		)
		if searchErr != nil {
			apiutil.WriteInternalError(w, r, searchErr)
			return
		}
		response.Groups = groups
	case grouped && !groupSelected && search == "":
		values := agentNames
		switch groupBy {
		case gatewayapi.ChatSessionGroupByStatus:
			values = []string{"busy", "retry", "idle"}
		case gatewayapi.ChatSessionGroupByDate:
			if !hasAgents {
				break
			}
			values, err = s.queries.GatewayListChatSessionDateGroups(
				r.Context(),
				gatewaydb.GatewayListChatSessionDateGroupsParams{
					ViewerID:            access.userID,
					Shelf:               string(shelf),
					OwnerID:             ownerID,
					TodayStart:          today,
					YesterdayStart:      yesterday,
					PreviousWeekStart:   previousWeek,
					WorkspaceID:         access.workspaceID,
					AgentNames:          agentNames,
					IncludeWorkflowRuns: includeWorkflowRuns,
					ParticipantUserIds:  participantIDs,
				},
			)
			if err != nil {
				apiutil.WriteInternalError(w, r, fmt.Errorf("list chat session date groups: %w", err))
				return
			}
		}
		for _, value := range values {
			response.Groups = append(response.Groups, chatSessionGroup(groupBy, value, activeGroup))
		}
	case hasAgents:
		sessions, next, listErr := s.listChatSessionPage(
			r.Context(),
			gatewaydb.GatewayListChatSessionsParams{
				ViewerID:            access.userID,
				Shelf:               string(shelf),
				ProjectID:           projectID,
				OwnerID:             ownerID,
				AgentNames:          agentNames,
				WorkspaceID:         access.workspaceID,
				IncludeWorkflowRuns: includeWorkflowRuns,
				AgentName:           agentName,
				SearchSet:           search != "",
				Search:              search,
				GroupAgentName:      groupAgent,
				GroupStatus:         groupStatus,
				GroupSince:          groupSince,
				GroupBefore:         groupBefore,
				ParticipantUserIds:  participantIDs,
				CursorSet:           params.PageToken != nil,
				CursorUpdatedAt: pgtype.Timestamptz{
					Time:  cursor.UpdatedAt,
					Valid: params.PageToken != nil,
				},
				CursorAgentName: cursor.AgentName,
				CursorSessionID: cursor.SessionID,
				PageSize:        limit + 1,
			},
		)
		if listErr != nil {
			apiutil.WriteInternalError(w, r, listErr)
			return
		}
		hasNextPage := next != ""
		switch groupBy {
		case gatewayapi.ChatSessionGroupByNone:
			response.Sessions = sessions
			response.HasNextPage = hasNextPage
			response.NextPageToken = next
		case gatewayapi.ChatSessionGroupByProject:
			response.Groups[0].Sessions = sessions
			response.Groups[0].HasNextPage = hasNextPage
			response.Groups[0].NextPageToken = next
		default:
			group := chatSessionGroup(groupBy, groupValue, activeGroup)
			group.Sessions = sessions
			group.HasNextPage = hasNextPage
			group.NextPageToken = next
			response.Groups = append(response.Groups, group)
		}
	case groupSelected && groupBy != gatewayapi.ChatSessionGroupByProject:
		response.Groups = append(response.Groups, chatSessionGroup(groupBy, groupValue, activeGroup))
	}

	// Use the informer cache so a schedule event and its list response agree.
	// Pausing execution keeps the delivery binding and deletion consequence.
	if auth.workspaceType != agentzv1alpha1.WorkspaceTypeCoding {
		schedules, err := s.resolver.schedules.WorkflowSchedules(access.namespace).List(labels.Everything())
		if err != nil {
			apiutil.WriteInternalError(w, r, fmt.Errorf("list thread subscriptions: %w", err))
			return
		}
		bound := make(map[[2]string]bool)
		for _, schedule := range schedules {
			if schedule.Spec.Delivery == nil || !schedule.DeletionTimestamp.IsZero() {
				continue
			}
			key := [2]string{schedule.Spec.AgentName, schedule.Spec.Delivery.SessionID}
			bound[key] = true
		}
		lists := [][]gatewayapi.ChatSession{response.Sessions}
		for _, group := range response.Groups {
			lists = append(lists, group.Sessions)
		}
		for _, sessions := range lists {
			for i := range sessions {
				session := &sessions[i]
				key := [2]string{session.AgentName, session.SessionId}
				session.HasWorkflowScheduleSubscription = bound[key]
			}
		}
	}
	apiutil.WriteJSON(w, http.StatusOK, response)
}

func (s *Service) listChatSessionPage(ctx context.Context, q gatewaydb.GatewayListChatSessionsParams) ([]gatewayapi.ChatSession, string, error) {
	rows, err := s.queries.GatewayListChatSessions(ctx, q)
	if err != nil {
		return nil, "", fmt.Errorf("list chat sessions: %w", err)
	}
	limit := int(q.PageSize) - 1
	hasNextPage := len(rows) > limit
	if hasNextPage {
		rows = rows[:limit]
	}
	sessions := make([]gatewayapi.ChatSession, 0, len(rows))
	for _, row := range rows {
		var participants []gatewayapi.ChatSessionParticipant
		decodeErr := json.Unmarshal([]byte(row.ParticipantsJson), &participants)
		if decodeErr != nil {
			return nil, "", fmt.Errorf("decode chat session participants: %w", decodeErr)
		}
		var projectID *string
		if row.ProjectID.Valid {
			projectID = &row.ProjectID.String
		}
		var wokeAt *time.Time
		if row.WokeAt.Valid {
			wokeAt = &row.WokeAt.Time
		}
		var snoozedUntil *time.Time
		if row.SnoozedUntil.Valid {
			snoozedUntil = &row.SnoozedUntil.Time
		}
		sessions = append(sessions, gatewayapi.ChatSession{
			ProjectId: projectID,
			AgentName: row.AgentName,
			SessionId: row.SessionID,
			Title:     row.Title,
			State: gatewayapi.ChatSessionState{
				Pinned:        row.Pinned,
				Locked:        row.Locked,
				Version:       row.StateVersion,
				IsParticipant: row.IsParticipant,
			},
			Archived:     row.ArchivedAt.Valid,
			SnoozedUntil: snoozedUntil,
			WokeAt:       wokeAt,
			Kind:         gatewayapi.ChatSessionKind(row.Kind),
			Status:       gatewayapi.ChatSessionStatus(row.Status),
			CreatedAt:    row.SourceCreatedAt.Time,
			UpdatedAt:    row.SourceUpdatedAt.Time,
			Participants: participants,
		})
	}
	if !hasNextPage {
		return sessions, "", nil
	}
	last := rows[len(rows)-1]
	next, err := encodeChatSessionCursor(chatSessionCursor{
		UpdatedAt: last.SourceUpdatedAt.Time,
		AgentName: last.AgentName,
		SessionID: last.SessionID,
	})
	return sessions, next, err
}

func (s *Service) searchChatSessionGroups(ctx context.Context, q gatewaydb.GatewaySearchGroupedChatSessionsParams, activeGroup string) ([]gatewayapi.ChatSessionGroup, error) {
	rows, err := s.queries.GatewaySearchGroupedChatSessions(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("search grouped chat sessions: %w", err)
	}
	groups := []gatewayapi.ChatSessionGroup{}
	currentValue := ""
	var group *gatewayapi.ChatSessionGroup
	for _, row := range rows {
		if row.GroupValue != currentValue {
			value := chatSessionGroup(gatewayapi.ChatSessionGroupBy(q.GroupBy), row.GroupValue, activeGroup)
			groups = append(groups, value)
			group = &groups[len(groups)-1]
			currentValue = row.GroupValue
		}
		if group == nil {
			return nil, errors.New("grouped chat query returned an empty group")
		}
		if len(group.Sessions) == int(q.PageSize-1) {
			group.HasNextPage = true
			continue
		}
		var participants []gatewayapi.ChatSessionParticipant
		decodeErr := json.Unmarshal([]byte(row.ParticipantsJson), &participants)
		if decodeErr != nil {
			return nil, fmt.Errorf("decode chat session participants: %w", decodeErr)
		}
		var wokeAt *time.Time
		if row.WokeAt.Valid {
			wokeAt = &row.WokeAt.Time
		}
		var snoozedUntil *time.Time
		if row.SnoozedUntil.Valid {
			snoozedUntil = &row.SnoozedUntil.Time
		}
		group.Sessions = append(group.Sessions, gatewayapi.ChatSession{
			AgentName: row.AgentName,
			SessionId: row.SessionID,
			Title:     row.Title,
			State: gatewayapi.ChatSessionState{
				Pinned:        row.Pinned,
				Locked:        row.Locked,
				Version:       row.StateVersion,
				IsParticipant: row.IsParticipant,
			},
			Archived:     row.ArchivedAt.Valid,
			SnoozedUntil: snoozedUntil,
			WokeAt:       wokeAt,
			Kind:         gatewayapi.ChatSessionKind(row.Kind),
			Status:       gatewayapi.ChatSessionStatus(row.Status),
			CreatedAt:    row.SourceCreatedAt.Time,
			UpdatedAt:    row.SourceUpdatedAt.Time,
			Participants: participants,
		})
	}
	for i := range groups {
		group := &groups[i]
		if !group.HasNextPage {
			continue
		}
		last := group.Sessions[len(group.Sessions)-1]
		group.NextPageToken, err = encodeChatSessionCursor(chatSessionCursor{
			UpdatedAt: last.UpdatedAt,
			AgentName: last.AgentName,
			SessionID: last.SessionId,
		})
		if err != nil {
			return nil, err
		}
	}
	return groups, nil
}

// GetChatSessionPreference handles GET /api/chat-session-preference.
func (s *Service) GetChatSessionPreference(w http.ResponseWriter, r *http.Request) {
	access, apiErr := s.resolveAgentAccess(r.Context(), "", authorization.OperationListAgents)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	row, err := s.queries.GatewayGetWorkspaceChatPreference(
		r.Context(),
		gatewaydb.GatewayGetWorkspaceChatPreferenceParams{
			WorkspaceID: access.workspaceID,
			UserID:      claims.UserID,
		},
	)
	if errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ChatSessionPreference{
			AgentName:           nil,
			GroupBy:             gatewayapi.ChatSessionGroupByNone,
			IncludeWorkflowRuns: false,
			LastAgentName:       nil,
			ParticipantUserIds:  []string{},
		})
		return
	}
	if err != nil {
		apiutil.WriteInternalError(w, r, fmt.Errorf("get chat session preference: %w", err))
		return
	}
	preference := workspaceChatPreference(row)
	auth, _ := requestAuthState(r.Context())
	if auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding {
		preference.IncludeWorkflowRuns = false
	}
	capabilities, err := s.agentCapabilityProjections(r.Context(), access, "")
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	if preference.AgentName != nil && !capabilities[*preference.AgentName].Use {
		preference.AgentName = nil
	}
	if preference.LastAgentName != nil && !capabilities[*preference.LastAgentName].Use {
		preference.LastAgentName = nil
	}
	apiutil.WriteJSON(w, http.StatusOK, preference)
}

// UpdateChatSessionPreference handles PUT /api/chat-session-preference.
func (s *Service) UpdateChatSessionPreference(w http.ResponseWriter, r *http.Request) {
	access, apiErr := s.resolveAgentAccess(r.Context(), "", authorization.OperationListAgents)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	var body gatewayapi.ChatSessionPreference
	if !decodeJSONBody(w, r, &body, false) {
		return
	}
	auth, _ := requestAuthState(r.Context())
	if auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding && body.IncludeWorkflowRuns {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusForbidden,
			"feature_disabled",
			"workflows are disabled in coding workspaces",
			nil,
		))
		return
	}
	names := []*gatewayapi.AgentName{body.AgentName, body.LastAgentName}
	for _, name := range names {
		if name == nil {
			continue
		}
		_, apiErr = s.resolveAgentAccess(
			r.Context(),
			*name,
			authorization.OperationUseSharedAgent,
		)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
	}
	var agentName, lastAgentName pgtype.Text
	if body.AgentName != nil {
		agentName = pgtype.Text{String: *body.AgentName, Valid: true}
	}
	if body.LastAgentName != nil {
		lastAgentName = pgtype.Text{String: *body.LastAgentName, Valid: true}
	}

	projectGroup := body.GroupBy == gatewayapi.ChatSessionGroupByProject
	if projectGroup && auth.workspaceType != agentzv1alpha1.WorkspaceTypeCoding {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"Project groups require a coding workspace",
			errBadRequest,
		))
		return
	}
	row, err := s.queries.GatewayUpsertWorkspaceChatPreference(
		r.Context(),
		gatewaydb.GatewayUpsertWorkspaceChatPreferenceParams{
			WorkspaceID:         access.workspaceID,
			UserID:              claims.UserID,
			AgentName:           agentName,
			ParticipantUserIds:  body.ParticipantUserIds,
			IncludeWorkflowRuns: body.IncludeWorkflowRuns,
			GroupBy:             gatewaydb.ChatSessionGroupBy(body.GroupBy),
			LastAgentName:       lastAgentName,
		},
	)
	if err != nil {
		apiutil.WriteInternalError(w, r, fmt.Errorf("update chat session preference: %w", err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, workspaceChatPreference(row))
}

// WatchChatSessions handles GET /api/chat-session/watch.
func (s *Service) WatchChatSessions(w http.ResponseWriter, r *http.Request) {
	ctx, cancel, apiErr := s.authorizeStream(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	defer cancel()
	r = r.WithContext(ctx)
	access, apiErr := s.resolveAgentAccess(r.Context(), "", authorization.OperationListAgents)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		apiutil.WriteInternalError(w, r, errors.New("streaming is unavailable"))
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	key := access.workspaceID + "/" + access.userID
	events, cancel := s.chatSessionEvents.subscribe(key)
	defer cancel()
	schedules, stopSchedules := s.resolver.scheduleEvents.subscribe(access.namespace)
	defer stopSchedules()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	var revision uint64
	for {
		select {
		case <-events:
		case <-schedules:
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flusher.Flush()
			continue
		}
		raw, err := json.Marshal(gatewayapi.WatchChatSessionsEvent{
			Revision: strconv.FormatUint(revision, 10),
		})
		if err != nil {
			apiutil.RecordRequestError(w, "internal_error", err)
			return
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
			return
		}
		flusher.Flush()
		revision++
	}
}

func encodeChatSessionCursor(cursor chatSessionCursor) (string, error) {
	raw, err := json.Marshal(cursor)
	if err != nil {
		return "", fmt.Errorf("encode chat session cursor: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeChatSessionCursor(token *gatewayapi.PageTokenQuery) (chatSessionCursor, error) {
	if token == nil {
		return chatSessionCursor{}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(*token)
	if err != nil {
		return chatSessionCursor{}, fmt.Errorf("decode chat session cursor: %w", err)
	}
	var cursor chatSessionCursor
	if err := json.Unmarshal(raw, &cursor); err != nil {
		return chatSessionCursor{}, fmt.Errorf("decode chat session cursor: %w", err)
	}
	if cursor.UpdatedAt.IsZero() || cursor.AgentName == "" || cursor.SessionID == "" {
		return chatSessionCursor{}, errors.New("chat session cursor is incomplete")
	}
	return cursor, nil
}

func decodeChatSessionGroupKey(token gatewayapi.ChatSessionGroupKeyQuery) (chatSessionGroupKey, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return chatSessionGroupKey{}, fmt.Errorf("decode chat session group key: %w", err)
	}
	groupBy, value, ok := strings.Cut(string(raw), "\x00")
	if !ok || groupBy == "" || value == "" {
		return chatSessionGroupKey{}, errors.New("chat session group key is incomplete")
	}
	return chatSessionGroupKey{
		GroupBy: gatewayapi.ChatSessionGroupBy(groupBy),
		Value:   value,
	}, nil
}

func chatSessionGroup(groupBy gatewayapi.ChatSessionGroupBy, value, active string) gatewayapi.ChatSessionGroup {
	group := gatewayapi.ChatSessionGroup{
		ContainsActive: value == active,
		GroupBy:        groupBy,
		HasNextPage:    false,
		Key:            base64.RawURLEncoding.EncodeToString([]byte(string(groupBy) + "\x00" + value)),
		NextPageToken:  "",
		Sessions:       []gatewayapi.ChatSession{},
	}
	switch groupBy {
	case gatewayapi.ChatSessionGroupByAgent:
		name := value
		group.AgentName = &name
		group.Label = value
	case gatewayapi.ChatSessionGroupByStatus:
		status := gatewayapi.ChatSessionStatus(value)
		group.Status = &status
		switch status {
		case gatewayapi.ChatSessionStatusBusy:
			group.Label = "Busy"
		case gatewayapi.ChatSessionStatusRetry:
			group.Label = "Retry"
		case gatewayapi.ChatSessionStatusIdle:
			group.Label = "Idle"
		}
	case gatewayapi.ChatSessionGroupByDate:
		bucket := gatewayapi.ChatSessionDateBucket(value)
		group.DateBucket = &bucket
		switch bucket {
		case gatewayapi.ChatSessionDateBucketToday:
			group.Label = "Today"
		case gatewayapi.ChatSessionDateBucketYesterday:
			group.Label = "Yesterday"
		case gatewayapi.ChatSessionDateBucketPrevious7Days:
			group.Label = "Previous 7 days"
		case gatewayapi.ChatSessionDateBucketOlder:
			group.Label = "Older"
		}
	}
	return group
}

func chatSessionDateGroup(updatedAt, today, yesterday, previousWeek time.Time) string {
	switch {
	case !updatedAt.Before(today):
		return string(gatewayapi.ChatSessionDateBucketToday)
	case !updatedAt.Before(yesterday):
		return string(gatewayapi.ChatSessionDateBucketYesterday)
	case !updatedAt.Before(previousWeek):
		return string(gatewayapi.ChatSessionDateBucketPrevious7Days)
	default:
		return string(gatewayapi.ChatSessionDateBucketOlder)
	}
}

func workspaceChatPreference(row gatewaydb.WorkspaceChatPreference) gatewayapi.ChatSessionPreference {
	var agentName *gatewayapi.AgentName
	if row.AgentName.Valid {
		value := row.AgentName.String
		agentName = &value
	}
	var lastAgentName *gatewayapi.AgentName
	if row.LastAgentName.Valid {
		value := row.LastAgentName.String
		lastAgentName = &value
	}
	return gatewayapi.ChatSessionPreference{
		AgentName:           agentName,
		GroupBy:             gatewayapi.ChatSessionGroupBy(row.GroupBy),
		ParticipantUserIds:  row.ParticipantUserIds,
		IncludeWorkflowRuns: row.IncludeWorkflowRuns,
		LastAgentName:       lastAgentName,
	}
}

func (e *chatSessionEvents) subscribe(workspaceID string) (<-chan uint64, func()) {
	ch := make(chan uint64, 1)
	e.mu.Lock()
	if e.watchers == nil {
		e.watchers = make(map[string]map[chan uint64]uint64)
	}
	watchers := e.watchers[workspaceID]
	if watchers == nil {
		watchers = make(map[chan uint64]uint64)
		e.watchers[workspaceID] = watchers
	}
	watchers[ch] = 0
	ch <- 0
	e.mu.Unlock()

	cancel := func() {
		e.mu.Lock()
		watchers := e.watchers[workspaceID]
		if _, ok := watchers[ch]; ok {
			delete(watchers, ch)
			close(ch)
		}
		if len(watchers) == 0 {
			delete(e.watchers, workspaceID)
		}
		e.mu.Unlock()
	}
	return ch, cancel
}

func (e *chatSessionEvents) publish(scope string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	broadcast := !strings.Contains(scope, "/")
	for key, watchers := range e.watchers {
		matches := key == scope || broadcast && strings.HasPrefix(key, scope+"/")
		if !matches {
			continue
		}
		for ch, revision := range watchers {
			revision++
			watchers[ch] = revision
			select {
			case ch <- revision:
			default:
			}
		}
	}
}

func (s *Service) runChatSessionNotifications(ctx context.Context) {
	for {
		err := s.listenForChatSessionNotifications(ctx)
		if ctx.Err() != nil {
			return
		}
		slog.ErrorContext(ctx, "listen for chat session notifications", slog.Any("err", err))
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func (s *Service) listenForChatSessionNotifications(ctx context.Context) error {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire postgres notification connection: %w", err)
	}
	defer conn.Release()

	queries := gatewaydb.New(conn.Conn())
	if err := queries.GatewayListenChatSessions(ctx); err != nil {
		return fmt.Errorf("listen for postgres chat session notifications: %w", err)
	}
	if err := queries.GatewayListenStreamAuthorization(ctx); err != nil {
		return fmt.Errorf("listen for stream authorization changes: %w", err)
	}
	s.streamsReady.Store(true)
	defer func() {
		// A disconnected listener cannot vouch for any open stream's access.
		s.streamsReady.Store(false)
		s.streamAuthEvents.publish("")
	}()
	for {
		notification, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return fmt.Errorf("wait for postgres chat session notification: %w", err)
		}
		if notification.Channel == "agentz_stream_authorization" {
			s.streamAuthEvents.publish("")
			continue
		}
		if notification.Payload == "" {
			s.chatPoliciesDirty.Store(true)
		}
		select {
		case s.chatExpiryWake <- struct{}{}:
		default:
		}
		s.chatSessionEvents.publish(notification.Payload)
	}
}

// UpdateChatSession persists shelf changes without changing provider history.
func (s *Service) UpdateChatSession(w http.ResponseWriter, r *http.Request, agent string, session string) {
	access, apiErr := s.resolveAgentAccess(r.Context(), agent, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var body gatewayapi.UpdateChatSessionRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"Invalid session update",
			err,
		))
		return
	}
	if body.Title != nil {
		s.renameChatSession(w, r, access, agent, session, body)
		return
	}
	var until pgtype.Timestamptz
	if body.Pinned != nil || body.Locked != nil {
		s.setChatSessionState(w, r, access, agent, session, body)
		return
	}
	if body.Shelf == nil || body.ExpectedVersion != nil {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadRequest, "invalid_request", "Choose a shelf or a pin/lock update", nil))
		return
	}
	switch *body.Shelf {
	case gatewayapi.ChatSessionShelfActive, gatewayapi.ChatSessionShelfArchived:
		if body.SnoozedUntil != nil {
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusBadRequest,
				"invalid_request",
				"Only snoozed sessions can have a wake time",
				errBadRequest,
			))
			return
		}
	case gatewayapi.ChatSessionShelfSnoozed:
		now := time.Now()
		valid := body.SnoozedUntil != nil &&
			body.SnoozedUntil.After(now) &&
			!body.SnoozedUntil.After(now.AddDate(1, 0, 0))
		if !valid {
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusBadRequest,
				"invalid_request",
				"Choose a future wake time within one year",
				errBadRequest,
			))
			return
		}
		until = pgtype.Timestamptz{Time: *body.SnoozedUntil, Valid: true}
	default:
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest,
			"invalid_request",
			"Invalid shelf",
			errBadRequest,
		))
		return
	}
	var owner pgtype.Text
	auth, _ := requestAuthState(r.Context())
	if auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding {
		owner = pgtype.Text{String: access.userID, Valid: true}
	}
	result, err := s.queries.GatewayUpdateChatSession(r.Context(), gatewaydb.GatewayUpdateChatSessionParams{
		WorkspaceID:  access.workspaceID,
		AgentName:    agent,
		SessionID:    session,
		OwnerID:      owner,
		Shelf:        string(*body.Shelf),
		SnoozedUntil: until,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("update chat", err))
		return
	}
	if !result.Allowed {
		message := "Wake or unarchive this chat before snoozing it"
		if result.Protected {
			message = "Pinned or locked chats cannot be archived or snoozed"
		}
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusConflict,
			"invalid_transition",
			message,
			nil,
		))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// runChatSessionExpiry applies agent policies even when no browser is connected.
func (s *Service) runChatSessionExpiry(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	var policies gatewaydb.GatewayExpireChatSessionsParams
	var refreshed time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-s.chatExpiryWake:
		}
		if s.chatPoliciesDirty.Swap(false) || time.Since(refreshed) >= time.Minute {
			var agents agentzv1alpha1.AgentList
			err := s.k8sClient.List(ctx, &agents)
			if err != nil {
				slog.ErrorContext(ctx, "list session expiry policies", "error", err)
				s.chatPoliciesDirty.Store(true)
				timer.Reset(30 * time.Second)
				continue
			}
			policies = gatewaydb.GatewayExpireChatSessionsParams{}
			for _, agent := range agents.Items {
				policies.Namespaces = append(policies.Namespaces, agent.Namespace)
				policies.AgentNames = append(policies.AgentNames, agent.Name)
				policies.Hours = append(policies.Hours, agent.Spec.AutoArchiveHours)
			}
			refreshed = time.Now()
		}
		next, err := s.queries.GatewayExpireChatSessions(ctx, policies)
		delay := 30 * time.Second
		if err != nil {
			slog.ErrorContext(ctx, "expire chat sessions", "error", err)
		}
		if err == nil {
			delay = min(delay, time.Until(next.NextWake))
		}
		timer.Reset(max(time.Millisecond, delay))
	}
}

// GetChatSessionState reads shared state without relying on sidebar filters.
func (s *Service) GetChatSessionState(w http.ResponseWriter, r *http.Request, agent string, session string) {
	access, apiErr := s.resolveAgentAccess(r.Context(), agent, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	auth, _ := requestAuthState(r.Context())
	if auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding {
		if _, err := s.resolveCodingSession(r.Context(), access, agent, session); err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("get chat", err))
			return
		}
	}
	row, err := s.queries.GatewayGetChatSessionState(r.Context(), gatewaydb.GatewayGetChatSessionStateParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
		ViewerID:    access.userID,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get chat state", err))
		return
	}
	state := gatewayapi.ChatSessionState{
		Title:         row.Title,
		Pinned:        row.Pinned,
		Locked:        row.Locked,
		Version:       row.StateVersion,
		IsParticipant: row.IsParticipant,
	}
	if row.StateChangedAt.Valid {
		state.ChangedAt = &row.StateChangedAt.Time
	}
	if row.StateChangedBy.Valid {
		actors, err := s.resourceActors(r.Context(), row.StateChangedBy.String)
		if err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
		actor := actors[row.StateChangedBy.String]
		state.Actor = &actor
	}
	apiutil.WriteJSON(w, http.StatusOK, state)
}

// renameChatSession shows a new title at once, so a sleeping Agent never holds
// up a rename. The Agent receives it now or, once ready, from the repair pass.
func (s *Service) renameChatSession(w http.ResponseWriter, r *http.Request, access resourceAccess, agent string, session string, body gatewayapi.UpdateChatSessionRequest) {
	title := strings.TrimSpace(*body.Title)
	alone := body.Pinned == nil && body.Locked == nil && body.Shelf == nil &&
		body.SnoozedUntil == nil && body.ExpectedVersion == nil
	if title == "" || !alone {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest, "invalid_request",
			"A rename needs a title and cannot change anything else", errBadRequest,
		))
		return
	}
	auth, _ := requestAuthState(r.Context())
	if auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding {
		if _, err := s.resolveCodingSession(r.Context(), access, agent, session); err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("rename chat", err))
			return
		}
	}
	renamed, err := s.queries.GatewayRenameChatSession(r.Context(), gatewaydb.GatewayRenameChatSessionParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
		Title:       title,
	})
	if err == nil && renamed == 0 {
		err = pgx.ErrNoRows
	}
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("rename chat", err))
		return
	}
	// A busy chat must not hold up the reply; the repair pass retries.
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.syncChatTitle(ctx, access, agent, session); err != nil && !agentNotReady(err) {
		slog.WarnContext(ctx, "rename chat on Agent", "session", session, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

// syncChatTitle gives the Agent the newest rename it has not received. The
// chat lock keeps an older rename from reaching the Agent after a newer one.
func (s *Service) syncChatTitle(ctx context.Context, access resourceAccess, agent, session string) error {
	params := gatewaydb.GatewayGetChatSessionParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	}
	row, err := s.queries.GatewayGetChatSession(ctx, params)
	if err != nil || !row.PendingTitle.Valid {
		return err
	}
	release, err := s.lockChatInputs(ctx, access.workspaceID, agent, session, "")
	if err != nil {
		return err
	}
	defer release()
	row, err = s.queries.GatewayGetChatSession(ctx, params)
	if err != nil || !row.PendingTitle.Valid || row.Deleting {
		return err
	}
	client, err := s.agentClient(ctx, access.namespace, agent, s.agentHTTP)
	if err != nil {
		return err
	}
	updated, err := client.SessionUpdateWithResponse(ctx, agent, session, nil, gatewayapi.SessionUpdateJSONRequestBody{
		Title: &row.PendingTitle.String,
	})
	if err != nil {
		return err
	}
	// An Agent without the session has no title left to receive.
	if updated.StatusCode() != http.StatusOK && updated.StatusCode() != http.StatusNotFound {
		return fmt.Errorf("agent answered rename with %d", updated.StatusCode())
	}
	return s.queries.GatewaySettleChatTitle(ctx, gatewaydb.GatewaySettleChatTitleParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
		Title:       row.PendingTitle,
	})
}

func (s *Service) setChatSessionState(w http.ResponseWriter, r *http.Request, access resourceAccess, agent string, session string, body gatewayapi.UpdateChatSessionRequest) {
	if body.ExpectedVersion == nil || body.Shelf != nil || body.SnoozedUntil != nil {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusBadRequest, "invalid_request",
			"Pin and lock updates require expected_version and cannot change shelves", nil,
		))
		return
	}
	auth, _ := requestAuthState(r.Context())
	if auth.actorType != requestActorUser || auth.claims == nil || auth.claims.BrowserSessionID == "" {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("thread pins and locks can only be changed by a browser user")))
		return
	}
	expiry, err := s.queries.GatewayGetBrowserSessionExpiry(r.Context(), gatewaydb.GatewayGetBrowserSessionExpiryParams{
		ID:     auth.claims.BrowserSessionID,
		UserID: access.userID,
	})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !expiry.After(time.Now()) {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusUnauthorized, "unauthorized", "browser session has expired", nil))
		return
	}
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	if auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding {
		if body.Locked != nil {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusBadRequest, "invalid_request", "Coding threads do not support locking", nil))
			return
		}
		if _, err := s.resolveCodingSession(r.Context(), access, agent, session); err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("update chat", err))
			return
		}
	}
	release, err := s.lockChatInputs(r.Context(), access.workspaceID, agent, session, "")
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("update chat", err))
		return
	}
	defer release()
	row, err := s.queries.GatewayGetChatSession(r.Context(), gatewaydb.GatewayGetChatSessionParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agent,
		SessionID:   session,
	})
	if err != nil || row.Deleting || row.ParentSessionID.Valid {
		if err == nil {
			err = pgx.ErrNoRows
		}
		apiutil.WriteError(w, r, mapGatewayStoreError("update chat", err))
		return
	}
	if body.Locked != nil && !*body.Locked {
		state, err := s.queries.GatewayGetChatSessionState(r.Context(), gatewaydb.GatewayGetChatSessionStateParams{
			WorkspaceID: access.workspaceID,
			AgentName:   agent,
			SessionID:   session,
			ViewerID:    access.userID,
		})
		if err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("get chat state", err))
			return
		}
		if !state.IsParticipant {
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusForbidden, "thread_participant_required",
				"Only participants can unlock this chat", nil,
			))
			return
		}
	}
	if row.StateVersion != *body.ExpectedVersion {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusConflict, "thread_state_conflict",
			"This chat changed. Review its current state and try again.", nil,
		))
		return
	}
	samePin := body.Pinned == nil || *body.Pinned == row.Pinned
	sameLock := body.Locked == nil || *body.Locked == row.Locked
	if samePin && sameLock {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	change := gatewaydb.GatewaySetChatSessionStateParams{
		WorkspaceID:     access.workspaceID,
		AgentName:       agent,
		SessionID:       session,
		ActorID:         pgtype.Text{String: access.userID, Valid: true},
		ExpectedVersion: *body.ExpectedVersion,
	}
	if body.Pinned != nil {
		change.Pinned = pgtype.Bool{Bool: *body.Pinned, Valid: true}
	}
	if body.Locked != nil {
		change.Locked = pgtype.Bool{Bool: *body.Locked, Valid: true}
	}
	_, err = s.queries.GatewaySetChatSessionState(r.Context(), change)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("update chat state", err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// guardThread protects a conversation's membership and deletion at admission.
// The caller supplies the conversation authorized under its admission lock.
// Accepted inputs and internal notifications may finish after locking.
func (s *Service) guardThread(ctx context.Context, access resourceAccess, root gatewaydb.ChatSession, deleting bool) error {
	if root.ParentSessionID.Valid {
		var err error
		root, err = s.queries.GatewayChatRoot(ctx, gatewaydb.GatewayChatRootParams{
			WorkspaceID: root.WorkspaceID,
			AgentName:   root.AgentName,
			SessionID:   root.SessionID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	if !root.Locked {
		return nil
	}
	if deleting {
		return apiutil.NewError(http.StatusConflict, "thread_locked", "Unlock this chat before deleting it", nil)
	}
	auth, _ := requestAuthState(ctx)
	if auth.actorType == requestActorSystem {
		return nil
	}
	state, err := s.queries.GatewayGetChatSessionState(ctx, gatewaydb.GatewayGetChatSessionStateParams{
		WorkspaceID: access.workspaceID,
		AgentName:   root.AgentName,
		SessionID:   root.SessionID,
		ViewerID:    access.userID,
	})
	if err != nil {
		return err
	}
	if !state.IsParticipant {
		return apiutil.NewError(http.StatusForbidden, "thread_locked", "This chat is locked. Only existing participants can send messages.", nil)
	}
	return nil
}
