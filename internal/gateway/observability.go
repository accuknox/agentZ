package gateway

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
)

const mcpGraphAgentNodePrefix = "agent:"

func (s *Service) authorizeObservability(ctx context.Context, agentName string, sessionID *string) (resourceAccess, *apiutil.APIError) {
	if _, apiErr := validAgentName(agentName, "agentName"); apiErr != nil {
		return resourceAccess{}, apiErr
	}
	access, apiErr := s.resolveAgentAccess(ctx, agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return resourceAccess{}, apiErr
	}

	if !access.allows(authorization.OperationReadObservability) {
		return resourceAccess{}, resourceForbidden(errors.New("effective Observability permission is missing"))
	}
	if sessionID == nil {
		return access, nil
	}
	_, _, err := s.authorizeChat(ctx, access, agentName, strings.TrimSpace(*sessionID))
	if err != nil {
		return resourceAccess{}, mapGatewayStoreError("get conversation", err)
	}
	if access.workspaceType != gatewaydb.WorkspaceTypeCoding {
		return access, nil
	}
	session := strings.TrimSpace(*sessionID)
	if session == "" {
		return resourceAccess{}, resourceForbidden(errors.New("a coding conversation is required for observability"))
	}
	_, err = s.resolveCodingSession(ctx, access, agentName, session)
	if err != nil {
		return resourceAccess{}, mapGatewayStoreError("get conversation", err)
	}
	return access, nil
}

type playbackAgent struct {
	uid       string
	createdAt time.Time
}

func (s *Service) contentOwner(ctx context.Context, access resourceAccess, name string) (playbackAgent, *apiutil.APIError) {
	row, apiErr := s.activeAgent(ctx, access, name, access.installationID != "")
	if apiErr != nil {
		return playbackAgent{}, apiErr
	}
	return playbackAgent{uid: row.KubernetesUid, createdAt: row.CreatedAt}, nil
}

func (s *Service) stillObserves(agentName, sessionID string, before playbackAgent) func(context.Context) *apiutil.APIError {
	return func(ctx context.Context) *apiutil.APIError {
		access, apiErr := s.authorizeObservability(ctx, agentName, &sessionID)
		if apiErr != nil {
			return apiErr
		}
		after, apiErr := s.contentOwner(ctx, access, agentName)
		if apiErr != nil {
			return apiErr
		}
		// Older Hosted agents acquire a UID on the first edit. Their creation time stays fixed.
		if !before.createdAt.Equal(after.createdAt) || (before.uid != "" && before.uid != after.uid) {
			return agentNotFound(agentName)
		}
		return nil
	}
}

// fullError replaces an error message that was shortened to synchronize it.
func fullError(message *string) func([]byte) {
	return func(data []byte) {
		if len(data) > 0 {
			*message = string(data)
		}
	}
}

// ListTraceSessions handles GET /api/lens/{agentName}/{sessionID}/trace.
func (s *Service) ListTraceSessions(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, sessionID string, params gatewayapi.ListTraceSessionsParams) {
	access, apiErr := s.authorizeObservability(r.Context(), agentName, &sessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)
	cursor, cursorSet, apiErr := decodeCursorPageToken[traceSessionPageCursor](params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	cursorTraceID, apiErr := decodeOptionalTraceCursor(cursor.TraceID, cursorSet)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	startedAfter := time.Unix(0, 0).UTC()
	startedBefore := time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	if params.StartedAfter != nil {
		startedAfter = params.StartedAfter.UTC()
	}
	if params.StartedBefore != nil {
		startedBefore = params.StartedBefore.UTC()
	}
	if startedAfter.After(startedBefore) {
		apiutil.WriteError(w, r, apiutil.BadRequest("started_after must be before or equal to started_before", errBadRequest))
		return
	}

	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{Field: "sessionID", Message: "required"}))
		return
	}

	rows, err := s.db.queries.GatewayListTraceSessions(r.Context(), gatewaydb.GatewayListTraceSessionsParams{
		TenantNamespace: access.namespace,
		AgentName:       agentName,
		SessionID:       sessionID,
		StartedAfter:    startedAfter,
		StartedBefore:   startedBefore,
		CursorSet:       cursorSet,
		CursorStartedAt: cursor.StartedAt,
		CursorTraceID:   cursorTraceID,
		PageSize:        int32(limit + 1),
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	nextCursor := func(row gatewaydb.GatewayListTraceSessionsRow) traceSessionPageCursor {
		return traceSessionPageCursor{
			StartedAt: row.SessionStartedAt,
			TraceID:   hex.EncodeToString(row.TraceID),
		}
	}
	items, next := cursorPage(rows, limit, traceSession, nextCursor)
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListTraceSessionsResponse{
		TraceSessions: items,
		NextPageToken: next,
	})
}

// ListSpans handles GET /api/lens/{agentName}/{sessionID}/trace/{traceID}/span.
func (s *Service) ListSpans(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, sessionID string, traceID gatewayapi.TraceID, params gatewayapi.ListSpansParams) {
	access, apiErr := s.authorizeObservability(r.Context(), agentName, &sessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{Field: "sessionID", Message: "required"}))
		return
	}
	traceIDBytes, apiErr := validTraceID(traceID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)
	cursor, cursorSet, apiErr := decodeCursorPageToken[spanPageCursor](params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	recording := ptr.Deref(params.IncludeRecording, false)
	var owner playbackAgent
	if recording {
		owner, apiErr = s.contentOwner(r.Context(), access, agentName)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
	}
	rows, err := s.db.queries.GatewayListSpans(r.Context(), gatewaydb.GatewayListSpansParams{
		IncludeRecording: recording,
		TenantNamespace:  access.namespace,
		AgentName:        agentName,
		SessionID:        sessionID,
		TraceID:          traceIDBytes,
		CursorSet:        cursorSet,
		CursorStartTime:  cursor.StartTime,
		CursorID:         cursor.ID,
		PageSize:         int32(limit + 1),
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	items := make([]gatewayapi.Span, 0, limit)
	content := make([]gatewayapi.SpanRecording, 0, limit)
	var next string
	for i, row := range rows {
		if i == limit {
			last := rows[limit-1]
			next = encodeCursorPageToken(spanPageCursor{StartTime: last.StartTime, ID: last.ID})
			break
		}
		span := gatewayapi.Span{
			Id:                row.ID,
			AgentName:         row.AgentName,
			SessionId:         row.SessionID,
			TraceId:           hex.EncodeToString(row.TraceID),
			SpanId:            hex.EncodeToString(row.SpanID),
			ParentSpanId:      hex.EncodeToString(row.ParentSpanID),
			StartTime:         row.StartTime,
			EndTime:           row.EndTime,
			DurationNs:        row.DurationNs,
			DurationMs:        float64(row.DurationNs) / float64(time.Millisecond),
			Name:              row.Name,
			SpanClass:         row.SpanClass,
			OperationName:     row.OperationName,
			Kind:              row.Kind,
			StatusCode:        row.StatusCode,
			ErrorType:         row.ErrorType,
			ErrorMessage:      row.ErrorMessage,
			Model:             row.Model,
			ToolName:          row.ToolName,
			InputTokens:       row.InputTokens,
			OutputTokens:      row.OutputTokens,
			CachedInputTokens: row.CachedInputTokens,
			CachedWriteTokens: row.CachedWriteTokens,
			CostUsd:           row.CostUsd,
			LlmFinishReason:   row.LlmFinishReason,
			IngestedAt:        row.IngestedAt,
		}
		items = append(items, span)
		if !recording {
			continue
		}
		content = append(content, gatewayapi.SpanRecording{
			Span: span,
			Payload: gatewayapi.AppPayload{
				InputMessages:  row.InputMessages,
				OutputMessages: row.OutputMessages,
				ToolArguments:  row.ToolArguments,
				ToolResult:     row.ToolResult,
			},
			ToolError: "null",
		})
	}
	var missing contentRequest
	for i := range content {
		row, item := rows[i], &content[i]
		if !row.InstallationID.Valid {
			continue
		}
		from := contentSource{
			kind:    pb.ObservedValue_TRACE,
			owner:   owner.uid,
			traceID: row.TraceID,
			spanID:  row.SpanID,
			start:   row.StartTime,
			expires: row.DetailExpiresAt,
		}
		if row.SpanClass == "tool" {
			missing.field(from, pb.ObservedValue_TOOL_ARGUMENTS, &item.Gap, func(data []byte) { item.Payload.ToolArguments = string(data) })
			missing.field(from, pb.ObservedValue_TOOL_RESULT, &item.Gap, func(data []byte) { item.Payload.ToolResult = string(data) })
			continue
		}
		if row.RecordsPrompt {
			missing.field(from, pb.ObservedValue_INPUT_MESSAGES, &item.Gap, func(data []byte) { item.Payload.InputMessages = string(data) })
		}
		missing.field(from, pb.ObservedValue_OUTPUT_MESSAGES, &item.Gap, func(data []byte) { item.Payload.OutputMessages = string(data) })
	}
	if len(content) > 0 {
		apiErr = s.readContent(r.Context(), access, missing, s.stillObserves(agentName, sessionID, owner))
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
	}

	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListSpansResponse{
		Spans:         items,
		Recording:     content,
		NextPageToken: next,
	})
}

// GetSpanDetail handles GET /api/lens/{agentName}/{sessionID}/trace/{traceID}/span/{spanID}.
func (s *Service) GetSpanDetail(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, sessionID string, traceID gatewayapi.TraceID, spanID gatewayapi.SpanID) {
	access, apiErr := s.authorizeObservability(r.Context(), agentName, &sessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{Field: "sessionID", Message: "required"}))
		return
	}
	traceIDBytes, apiErr := validTraceID(traceID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	spanIDBytes, apiErr := validHexID(spanID, "span_id", 8)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	owner, apiErr := s.contentOwner(r.Context(), access, agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	row, err := s.db.queries.GatewayGetSpanDetail(r.Context(), gatewaydb.GatewayGetSpanDetailParams{
		TenantNamespace: access.namespace,
		AgentName:       agentName,
		SessionID:       sessionID,
		TraceID:         traceIDBytes,
		SpanID:          spanIDBytes,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			apiutil.WriteError(w, r, apiutil.NotFound("span not found", err))
			return
		}
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	var gap *gatewayapi.CapturedContentGap
	var missing contentRequest
	if row.InstallationID.Valid {
		from := contentSource{
			kind:    pb.ObservedValue_TRACE,
			owner:   owner.uid,
			traceID: row.TraceID,
			spanID:  row.SpanID,
			start:   row.StartTime,
			expires: row.DetailExpiresAt,
		}
		if row.SpanClass == "tool" {
			missing.field(from, pb.ObservedValue_TOOL_ARGUMENTS, &gap, func(data []byte) { row.ToolArguments = data })
			missing.field(from, pb.ObservedValue_TOOL_RESULT, &gap, func(data []byte) { row.ToolResult = data })
		} else {
			missing.field(from, pb.ObservedValue_INPUT_MESSAGES, &gap, func(data []byte) { row.InputMessages = data })
			missing.field(from, pb.ObservedValue_OUTPUT_MESSAGES, &gap, func(data []byte) { row.OutputMessages = data })
		}
		if row.ErrorMessage != "" {
			missing.field(from, pb.ObservedValue_ERROR_MESSAGE, &gap, fullError(&row.ErrorMessage))
		}
	}
	apiErr = s.readContent(r.Context(), access, missing, s.stillObserves(agentName, sessionID, owner))
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	payload, apiErr := spanPayload(row)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.SpanDetailResponse{
		Span:    spanDetailFromRow(row),
		Payload: payload,
		Gap:     gap,
	})
}

// GetMCPGraph handles GET /api/lens/{agentName}/mcp/graph.
func (s *Service) GetMCPGraph(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.GetMCPGraphParams) {
	sessionID := ptr.Deref(params.SessionId, "")
	access, apiErr := s.authorizeObservability(r.Context(), agentName, &sessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	exists, err := s.db.queries.GatewayAgentExists(r.Context(), gatewaydb.GatewayAgentExistsParams{
		TenantNamespace: access.namespace,
		AgentName:       agentName,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if !exists {
		apiutil.WriteError(w, r, apiutil.NotFound("agent not found", errAgentNotFound))
		return
	}

	startTime := params.From.UTC()
	endTime := params.To.UTC().Add(24 * time.Hour)
	if !startTime.Before(endTime) {
		apiutil.WriteError(w, r, apiutil.BadRequest("from must be before or equal to to", errBadRequest))
		return
	}

	rows, err := s.db.queries.GatewayGetMCPGraph(r.Context(), gatewaydb.GatewayGetMCPGraphParams{
		TenantNamespace: access.namespace,
		AgentName:       agentName,
		SessionID:       sessionID,
		StartTimeAfter:  startTime,
		StartTimeBefore: endTime,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	agentID := mcpGraphAgentNodePrefix + agentName
	connectionURLs, err := s.mcpConnectionURLsByName(r.Context(), access.namespace, rows)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	connections := make([]gatewayapi.MCPGraphConnection, 0, len(rows))
	tools := make([]gatewayapi.MCPGraphTool, 0, len(rows))
	edges := make([]gatewayapi.MCPGraphEdge, 0, len(rows)*2)
	connectionIDs := make(map[string]string, len(rows))
	toolIDs := make(map[string]string, len(rows))

	for _, row := range rows {
		connectionID, ok := connectionIDs[row.McpConnectionName]
		if !ok {
			connectionID = "connection:" + row.McpConnectionName
			connectionIDs[row.McpConnectionName] = connectionID
			connection := gatewayapi.MCPGraphConnection{Id: connectionID, Name: row.McpConnectionName}
			if serverURL, found := connectionURLs[row.McpConnectionName]; found {
				connection.ServerUrl = &serverURL
			}
			connections = append(connections, connection)
			edges = append(edges, gatewayapi.MCPGraphEdge{
				Source: agentID,
				Target: connectionID,
				Kind:   gatewayapi.AgentConnection,
			})
		}

		toolKey := row.McpConnectionName + "\x00" + row.ToolName
		toolID, ok := toolIDs[toolKey]
		if !ok {
			toolID = fmt.Sprintf("tool:%s:%s", row.McpConnectionName, row.ToolName)
			toolIDs[toolKey] = toolID
			tools = append(tools, gatewayapi.MCPGraphTool{
				Id:           toolID,
				ConnectionId: connectionID,
				Name:         row.ToolName,
			})
		}

		edge := gatewayapi.MCPGraphEdge{
			Source:       connectionID,
			Target:       toolID,
			Kind:         gatewayapi.ConnectionTool,
			AvgLatencyMs: &row.AvgLatencyMs,
			SuccessCount: &row.SuccessCount,
			FailedCount:  &row.FailedCount,
			LastCalledAt: &row.LastCalledAt,
		}
		edges = append(edges, edge)
	}

	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.MCPGraphResponse{
		Agent:       gatewayapi.MCPGraphAgent{Name: agentName},
		Connections: connections,
		Tools:       tools,
		Edges:       edges,
	})
}

// mcpConnectionURLsByName returns MCP connection endpoint URLs keyed by
// resource name, without listing connections for an empty graph.
func (s *Service) mcpConnectionURLsByName(ctx context.Context, namespace string, rows []gatewaydb.GatewayGetMCPGraphRow) (map[string]string, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	conns, err := s.listMCPConnections(ctx, namespace)
	if err != nil {
		return nil, err
	}
	urls := make(map[string]string, len(conns))
	for _, conn := range conns {
		urls[conn.Name] = conn.Spec.Endpoint.URL
	}
	return urls, nil
}

// ListProcessObservability handles raw process events for one Agent.
func (s *Service) ListProcessObservability(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListProcessObservabilityParams) {
	query := observabilityQuery{
		kind:   "process",
		after:  params.EventTimeAfter,
		before: params.EventTimeBefore,
		action: params.Action,
	}
	list := func(ctx context.Context, p eventPage[eventPageCursor]) ([]gatewaydb.GatewayListProcessEventsRow, error) {
		return s.db.queries.GatewayListProcessEvents(ctx, rawEventParams(p))
	}
	cursor := func(row gatewaydb.GatewayListProcessEventsRow) eventPageCursor {
		return eventPageCursor{EventTime: row.EventTime, ID: row.ID}
	}
	items, next, gap, apiErr := listObservabilityEvents(r.Context(), s, agentName, params.Limit, params.PageToken, query,
		list, processEvent, cursor)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListProcessObservabilityResponse{
		Events:        items,
		NextPageToken: next,
		Gap:           gap,
	})
}

// ListProcessObservabilitySummary handles aggregated process events for one Agent.
func (s *Service) ListProcessObservabilitySummary(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListProcessObservabilitySummaryParams) {
	query := observabilityQuery{
		kind:   "process",
		after:  &params.EventTimeAfter,
		before: &params.EventTimeBefore,
		action: params.Action,
	}
	list := func(ctx context.Context, p eventPage[aggregatedEventPageCursor]) ([]gatewaydb.GatewayListProcessEventsAggregatedRow, error) {
		return s.db.queries.GatewayListProcessEventsAggregated(ctx, aggregatedEventParams(p))
	}
	cursor := func(row gatewaydb.GatewayListProcessEventsAggregatedRow) aggregatedEventPageCursor {
		return aggregatedEventPageCursor{LastSeen: row.LastSeen}
	}
	items, next, gap, apiErr := listObservabilityEvents(r.Context(), s, agentName, params.Limit, params.PageToken, query,
		list, processAggregatedEvent, cursor)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListProcessObservabilitySummaryResponse{
		Events:        items,
		NextPageToken: next,
		Gap:           gap,
	})
}

// ListFileObservability handles raw file events for one Agent.
func (s *Service) ListFileObservability(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListFileObservabilityParams) {
	query := observabilityQuery{
		kind:   "file",
		after:  params.EventTimeAfter,
		before: params.EventTimeBefore,
		action: params.Action,
	}
	list := func(ctx context.Context, p eventPage[eventPageCursor]) ([]gatewaydb.GatewayListFileEventsRow, error) {
		return s.db.queries.GatewayListFileEvents(ctx, gatewaydb.GatewayListFileEventsParams(rawEventParams(p)))
	}
	cursor := func(row gatewaydb.GatewayListFileEventsRow) eventPageCursor {
		return eventPageCursor{EventTime: row.EventTime, ID: row.ID}
	}
	items, next, gap, apiErr := listObservabilityEvents(r.Context(), s, agentName, params.Limit, params.PageToken, query,
		list, fileEvent, cursor)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListFileObservabilityResponse{
		Events:        items,
		NextPageToken: next,
		Gap:           gap,
	})
}

// ListFileObservabilitySummary handles aggregated file events for one Agent.
func (s *Service) ListFileObservabilitySummary(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListFileObservabilitySummaryParams) {
	query := observabilityQuery{
		kind:   "file",
		after:  &params.EventTimeAfter,
		before: &params.EventTimeBefore,
		action: params.Action,
	}
	list := func(ctx context.Context, p eventPage[aggregatedEventPageCursor]) ([]gatewaydb.GatewayListFileEventsAggregatedRow, error) {
		params := gatewaydb.GatewayListFileEventsAggregatedParams(aggregatedEventParams(p))
		return s.db.queries.GatewayListFileEventsAggregated(ctx, params)
	}
	cursor := func(row gatewaydb.GatewayListFileEventsAggregatedRow) aggregatedEventPageCursor {
		return aggregatedEventPageCursor{LastSeen: row.LastSeen}
	}
	items, next, gap, apiErr := listObservabilityEvents(r.Context(), s, agentName, params.Limit, params.PageToken, query,
		list, fileAggregatedEvent, cursor)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListFileObservabilitySummaryResponse{
		Events:        items,
		NextPageToken: next,
		Gap:           gap,
	})
}

// ListNetworkObservability handles raw network events for one Agent.
func (s *Service) ListNetworkObservability(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListNetworkObservabilityParams) {
	query := observabilityQuery{
		kind:   "network",
		after:  params.EventTimeAfter,
		before: params.EventTimeBefore,
		action: params.Action,
	}
	list := func(ctx context.Context, p eventPage[eventPageCursor]) ([]gatewaydb.GatewayListNetworkEventsRow, error) {
		return s.db.queries.GatewayListNetworkEvents(ctx, gatewaydb.GatewayListNetworkEventsParams(rawEventParams(p)))
	}
	cursor := func(row gatewaydb.GatewayListNetworkEventsRow) eventPageCursor {
		return eventPageCursor{EventTime: row.EventTime, ID: row.ID}
	}
	items, next, gap, apiErr := listObservabilityEvents(r.Context(), s, agentName, params.Limit, params.PageToken, query,
		list, networkEvent, cursor)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListNetworkObservabilityResponse{
		Events:        items,
		NextPageToken: next,
		Gap:           gap,
	})
}

// ListNetworkObservabilitySummary handles aggregated network events for one Agent.
func (s *Service) ListNetworkObservabilitySummary(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListNetworkObservabilitySummaryParams) {
	query := observabilityQuery{
		kind:   "network",
		after:  &params.EventTimeAfter,
		before: &params.EventTimeBefore,
		action: params.Action,
	}
	list := func(ctx context.Context, p eventPage[aggregatedEventPageCursor]) ([]gatewaydb.GatewayListNetworkEventsAggregatedRow, error) {
		params := gatewaydb.GatewayListNetworkEventsAggregatedParams(aggregatedEventParams(p))
		return s.db.queries.GatewayListNetworkEventsAggregated(ctx, params)
	}
	cursor := func(row gatewaydb.GatewayListNetworkEventsAggregatedRow) aggregatedEventPageCursor {
		return aggregatedEventPageCursor{LastSeen: row.LastSeen}
	}
	items, next, gap, apiErr := listObservabilityEvents(r.Context(), s, agentName, params.Limit, params.PageToken, query,
		list, networkAggregatedEvent, cursor)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListNetworkObservabilitySummaryResponse{
		Events:        items,
		NextPageToken: next,
		Gap:           gap,
	})
}

type eventPage[C any] struct {
	agentName string
	namespace string
	limit     int
	observabilityFilter
	cursor    C
	cursorSet bool
}

func listObservabilityEvents[C pageCursor, Row, Item any](ctx context.Context, s *Service, agentName string, limit *gatewayapi.LimitQuery, token *gatewayapi.PageTokenQuery, query observabilityQuery, list func(context.Context, eventPage[C]) ([]Row, error), convert func(Row) Item, cursor func(Row) C) ([]Item, string, *gatewayapi.ObservabilityGap, *apiutil.APIError) {
	access, apiErr := s.authorizeObservability(ctx, agentName, nil)
	if apiErr != nil {
		return nil, "", nil, apiErr
	}
	page := eventPage[C]{
		agentName: agentName,
		namespace: access.namespace,
		limit:     pageLimit(limit),
	}
	page.observabilityFilter, apiErr = decodeObservabilityQuery(query)
	if apiErr != nil {
		return nil, "", nil, apiErr
	}
	page.cursor, page.cursorSet, apiErr = decodeCursorPageToken[C](token)
	if apiErr != nil {
		return nil, "", nil, apiErr
	}
	rows, err := list(ctx, page)
	if err != nil {
		return nil, "", nil, apiutil.RequestFailed(err)
	}
	items, next := cursorPage(rows, page.limit, convert, cursor)
	gap, err := s.observabilityGap(ctx, access, agentName, query.kind, page.observabilityFilter)
	if err != nil {
		return nil, "", nil, apiutil.RequestFailed(err)
	}
	return items, next, gap, nil
}

// observabilityGap reports activity a cluster dropped. Hosted keeps no such record.
func (s *Service) observabilityGap(ctx context.Context, access resourceAccess, agentName, kind string, filter observabilityFilter) (*gatewayapi.ObservabilityGap, error) {
	if access.installationID == "" {
		return nil, nil
	}
	rows, err := s.db.queries.GatewayListObserverGaps(ctx, gatewaydb.GatewayListObserverGapsParams{
		TenantNamespace: access.namespace,
		AgentName:       agentName,
		Kind:            kind,
		EventTimeAfter:  filter.after,
		EventTimeBefore: filter.before,
	})
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	gap := &gatewayapi.ObservabilityGap{Dropped: rows[0].Total}
	for _, row := range rows {
		gap.Intervals = append(gap.Intervals, gatewayapi.ObservabilityGapInterval{
			StartedAt: row.StartedAt,
			EndedAt:   row.EndedAt,
			Dropped:   row.Dropped,
		})
	}
	return gap, nil
}

func rawEventParams(p eventPage[eventPageCursor]) gatewaydb.GatewayListProcessEventsParams {
	return gatewaydb.GatewayListProcessEventsParams{
		TenantNamespace: p.namespace,
		AgentName:       p.agentName,
		EventTimeAfter:  p.after,
		EventTimeBefore: p.before,
		Action:          p.action,
		CursorEventTime: pgtype.Timestamptz{Time: p.cursor.EventTime, Valid: p.cursorSet},
		CursorID:        p.cursor.ID,
		PageSize:        int32(p.limit + 1),
	}
}

func aggregatedEventParams(p eventPage[aggregatedEventPageCursor]) gatewaydb.GatewayListProcessEventsAggregatedParams {
	return gatewaydb.GatewayListProcessEventsAggregatedParams{
		TenantNamespace: p.namespace,
		AgentName:       p.agentName,
		EventTimeAfter:  p.after,
		EventTimeBefore: p.before,
		Action:          p.action,
		CursorSet:       p.cursorSet,
		CursorEventTime: p.cursor.LastSeen,
		PageSize:        int32(p.limit + 1),
	}
}

func traceSession(row gatewaydb.GatewayListTraceSessionsRow) gatewayapi.TraceSession {
	return gatewayapi.TraceSession{
		TraceId:           hex.EncodeToString(row.TraceID),
		SessionId:         row.SessionID,
		AgentName:         row.AgentName,
		RootSpanId:        hex.EncodeToString(row.RootSpanID),
		StartedAt:         row.StartedAt,
		EndedAt:           row.EndedAt,
		DurationNs:        row.DurationNs,
		DurationMs:        float64(row.DurationNs) / float64(time.Millisecond),
		SpanCount:         row.SpanCount,
		ErrorCount:        row.ErrorCount,
		ToolCount:         row.ToolCount,
		ModelCount:        row.ModelCount,
		InputTokens:       row.InputTokens,
		OutputTokens:      row.OutputTokens,
		CachedInputTokens: row.CachedInputTokens,
		CachedWriteTokens: row.CachedWriteTokens,
		CostUsd:           row.CostUsd,
		StatusCode:        row.StatusCode,
		UpdatedAt:         row.UpdatedAt,
	}
}

func spanDetailFromRow(row gatewaydb.GatewayGetSpanDetailRow) gatewayapi.SpanDetail {
	return gatewayapi.SpanDetail{
		AgentName:         row.AgentName,
		CachedInputTokens: row.CachedInputTokens,
		CachedWriteTokens: row.CachedWriteTokens,
		CostUsd:           row.CostUsd,
		DurationMs:        float64(row.DurationNs) / float64(time.Millisecond),
		DurationNs:        row.DurationNs,
		EndTime:           row.EndTime,
		ErrorMessage:      row.ErrorMessage,
		ErrorType:         row.ErrorType,
		Id:                row.ID,
		IngestedAt:        row.IngestedAt,
		InputTokens:       row.InputTokens,
		Kind:              row.Kind,
		LlmFinishReason:   row.LlmFinishReason,
		Model:             row.Model,
		Name:              row.Name,
		OperationName:     row.OperationName,
		OutputTokens:      row.OutputTokens,
		ParentSpanId:      hex.EncodeToString(row.ParentSpanID),
		SessionId:         row.SessionID,
		SpanClass:         row.SpanClass,
		SpanId:            hex.EncodeToString(row.SpanID),
		StartTime:         row.StartTime,
		StatusCode:        row.StatusCode,
		ToolName:          row.ToolName,
		TraceId:           hex.EncodeToString(row.TraceID),
	}
}

func spanPayload(row gatewaydb.GatewayGetSpanDetailRow) (gatewayapi.SpanPayload, *apiutil.APIError) {
	inputMessages, apiErr := jsonValue(row.InputMessages)
	if apiErr != nil {
		return gatewayapi.SpanPayload{}, apiErr
	}
	outputMessages, apiErr := jsonValue(row.OutputMessages)
	if apiErr != nil {
		return gatewayapi.SpanPayload{}, apiErr
	}
	toolArguments, apiErr := jsonValue(row.ToolArguments)
	if apiErr != nil {
		return gatewayapi.SpanPayload{}, apiErr
	}
	toolResult, apiErr := jsonValue(row.ToolResult)
	if apiErr != nil {
		return gatewayapi.SpanPayload{}, apiErr
	}
	return gatewayapi.SpanPayload{
		InputMessages:  &inputMessages,
		OutputMessages: &outputMessages,
		ToolArguments:  &toolArguments,
		ToolResult:     &toolResult,
	}, nil
}

func jsonValue(raw []byte) (gatewayapi.JSONValue, *apiutil.APIError) {
	if len(raw) == 0 {
		raw = []byte("null")
	}
	var out gatewayapi.JSONValue
	if err := json.Unmarshal(raw, &out); err != nil {
		return gatewayapi.JSONValue{}, apiutil.RequestFailed(err)
	}
	return out, nil
}

func cursorPage[T any, E any, C any](rows []T, limit int, convert func(T) E, cursor func(T) C) ([]E, string) {
	items := make([]E, 0, min(len(rows), limit))
	var next string
	for i, row := range rows {
		if i == limit {
			next = encodeCursorPageToken(cursor(rows[limit-1]))
			break
		}
		items = append(items, convert(row))
	}
	return items, next
}

func processEvent(row gatewaydb.GatewayListProcessEventsRow) gatewayapi.ProcessObservabilityEvent {
	return gatewayapi.ProcessObservabilityEvent{
		Id:                row.ID,
		AgentName:         row.AgentName,
		EventTime:         row.EventTime,
		IngestedAt:        row.IngestedAt,
		Process:           row.Process,
		ParentProcess:     row.ParentProcess,
		CommandInvocation: row.CommandInvocation,
		Action:            gatewayapi.ObservabilityAction(row.Action),
	}
}

func fileEvent(row gatewaydb.GatewayListFileEventsRow) gatewayapi.FileObservabilityEvent {
	return gatewayapi.FileObservabilityEvent{
		Id:                row.ID,
		AgentName:         row.AgentName,
		EventTime:         row.EventTime,
		IngestedAt:        row.IngestedAt,
		FilePathAccessed:  row.FilePathAccessed,
		Process:           row.Process,
		CommandInvocation: row.CommandInvocation,
		Action:            gatewayapi.ObservabilityAction(row.Action),
	}
}

func networkEvent(row gatewaydb.GatewayListNetworkEventsRow) gatewayapi.NetworkObservabilityEvent {
	return gatewayapi.NetworkObservabilityEvent{
		Id:                row.ID,
		AgentName:         row.AgentName,
		EventTime:         row.EventTime,
		IngestedAt:        row.IngestedAt,
		DestinationDomain: row.DestinationDomain,
		DestinationIp:     row.DestinationIp,
		DestinationPort:   row.DestinationPort,
		Protocol:          row.Protocol,
		Action:            gatewayapi.ObservabilityAction(row.Action),
	}
}

func processAggregatedEvent(row gatewaydb.GatewayListProcessEventsAggregatedRow) gatewayapi.ProcessObservabilityEventAggregated {
	return gatewayapi.ProcessObservabilityEventAggregated{
		AgentName:         row.AgentName,
		LastSeen:          row.LastSeen,
		Process:           row.Process,
		ParentProcess:     row.ParentProcess,
		CommandInvocation: row.CommandInvocation,
		Action:            gatewayapi.ObservabilityAction(row.Action),
		Occurrences:       row.Occurrences,
	}
}

func fileAggregatedEvent(row gatewaydb.GatewayListFileEventsAggregatedRow) gatewayapi.FileObservabilityEventAggregated {
	return gatewayapi.FileObservabilityEventAggregated{
		AgentName:         row.AgentName,
		LastSeen:          row.LastSeen,
		FilePathAccessed:  row.FilePathAccessed,
		Process:           row.Process,
		CommandInvocation: row.CommandInvocation,
		Action:            gatewayapi.ObservabilityAction(row.Action),
		Occurrences:       row.Occurrences,
	}
}

func networkAggregatedEvent(row gatewaydb.GatewayListNetworkEventsAggregatedRow) gatewayapi.NetworkObservabilityEventAggregated {
	return gatewayapi.NetworkObservabilityEventAggregated{
		AgentName:         row.AgentName,
		LastSeen:          row.LastSeen,
		DestinationDomain: row.DestinationDomain,
		DestinationIp:     row.DestinationIp,
		DestinationPort:   row.DestinationPort,
		Protocol:          row.Protocol,
		Action:            gatewayapi.ObservabilityAction(row.Action),
		Occurrences:       row.Occurrences,
	}
}
