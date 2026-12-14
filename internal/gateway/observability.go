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
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
)

const mcpGraphAgentNodePrefix = "agent:"

func (s *Service) authorizeObservability(ctx context.Context, agentName string, sessionID *string) (string, *apiutil.APIError) {
	if _, apiErr := validAgentName(agentName, "agentName"); apiErr != nil {
		return "", apiErr
	}
	access, apiErr := s.resolveAgentAccess(ctx, agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return "", apiErr
	}

	scope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	if !access.effective.Allows(scope, authorization.OperationReadObservability) {
		return "", resourceForbidden(errors.New("effective Observability permission is missing"))
	}
	if sessionID == nil {
		return access.namespace, nil
	}
	_, _, err := s.authorizeChat(ctx, access, agentName, strings.TrimSpace(*sessionID))
	if err != nil {
		return "", mapGatewayStoreError("get conversation", err)
	}
	workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             access.workspaceID,
		OrganizationID: access.organizationID,
	})
	if err != nil {
		return "", apiutil.RequestFailed(err)
	}
	if workspace.Type != gatewaydb.WorkspaceTypeCoding {
		return access.namespace, nil
	}
	session := strings.TrimSpace(*sessionID)
	if session == "" {
		return "", resourceForbidden(errors.New("a coding conversation is required for observability"))
	}
	_, err = s.resolveCodingSession(ctx, access, agentName, session)
	if err != nil {
		return "", mapGatewayStoreError("get conversation", err)
	}
	return access.namespace, nil
}

// ListTraceSessions handles GET /api/lens/{agentName}/{sessionID}/trace.
func (s *Service) ListTraceSessions(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, sessionID string, params gatewayapi.ListTraceSessionsParams) {
	ns, apiErr := s.authorizeObservability(r.Context(), agentName, &sessionID)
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
		TenantNamespace: ns,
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
	ns, apiErr := s.authorizeObservability(r.Context(), agentName, &sessionID)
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
	rows, err := s.db.queries.GatewayListSpans(r.Context(), gatewaydb.GatewayListSpansParams{
		IncludeRecording: recording,
		TenantNamespace:  ns,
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

	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListSpansResponse{
		Spans:         items,
		Recording:     content,
		NextPageToken: next,
	})
}

// GetSpanDetail handles GET /api/lens/{agentName}/{sessionID}/trace/{traceID}/span/{spanID}.
func (s *Service) GetSpanDetail(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, sessionID string, traceID gatewayapi.TraceID, spanID gatewayapi.SpanID) {
	ns, apiErr := s.authorizeObservability(r.Context(), agentName, &sessionID)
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

	row, err := s.db.queries.GatewayGetSpanDetail(r.Context(), gatewaydb.GatewayGetSpanDetailParams{
		TenantNamespace: ns,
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

	payload, apiErr := spanPayload(row)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.SpanDetailResponse{Span: spanDetailFromRow(row), Payload: payload})
}

// GetMCPGraph handles GET /api/lens/{agentName}/mcp/graph.
func (s *Service) GetMCPGraph(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.GetMCPGraphParams) {
	sessionID := ptr.Deref(params.SessionId, "")
	ns, apiErr := s.authorizeObservability(r.Context(), agentName, &sessionID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	exists, err := s.db.queries.GatewayAgentExists(r.Context(), gatewaydb.GatewayAgentExistsParams{
		TenantNamespace: ns,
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
		TenantNamespace: ns,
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
	connectionURLs, err := s.mcpConnectionURLsByName(r.Context(), ns, rows)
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
// resource name for the graph rows currently being rendered.
func (s *Service) mcpConnectionURLsByName(ctx context.Context, namespace string, rows []gatewaydb.GatewayGetMCPGraphRow) (map[string]string, error) {
	if len(rows) == 0 {
		return map[string]string{}, nil
	}

	names := make(map[string]struct{}, len(rows))
	for _, row := range rows {
		names[row.McpConnectionName] = struct{}{}
	}

	conns, err := s.listMCPConnections(ctx, namespace)
	if err != nil {
		return nil, err
	}

	urls := make(map[string]string, len(names))
	for _, conn := range conns {
		if _, ok := names[conn.Name]; !ok {
			continue
		}
		urls[conn.Name] = conn.Spec.Endpoint.URL
	}

	return urls, nil
}

// ListProcessObservability handles raw process events for one Agent.
func (s *Service) ListProcessObservability(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListProcessObservabilityParams) {
	query := observabilityQuery{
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
	items, next, apiErr := listObservabilityEvents(r.Context(), s, agentName, params.Limit, params.PageToken, query,
		list, processEvent, cursor)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListProcessObservabilityResponse{
		Events:        items,
		NextPageToken: next,
	})
}

// ListProcessObservabilitySummary handles aggregated process events for one Agent.
func (s *Service) ListProcessObservabilitySummary(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListProcessObservabilitySummaryParams) {
	query := observabilityQuery{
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
	items, next, apiErr := listObservabilityEvents(r.Context(), s, agentName, params.Limit, params.PageToken, query,
		list, processAggregatedEvent, cursor)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListProcessObservabilitySummaryResponse{
		Events:        items,
		NextPageToken: next,
	})
}

// ListFileObservability handles raw file events for one Agent.
func (s *Service) ListFileObservability(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListFileObservabilityParams) {
	query := observabilityQuery{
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
	items, next, apiErr := listObservabilityEvents(r.Context(), s, agentName, params.Limit, params.PageToken, query,
		list, fileEvent, cursor)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListFileObservabilityResponse{
		Events:        items,
		NextPageToken: next,
	})
}

// ListFileObservabilitySummary handles aggregated file events for one Agent.
func (s *Service) ListFileObservabilitySummary(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListFileObservabilitySummaryParams) {
	query := observabilityQuery{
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
	items, next, apiErr := listObservabilityEvents(r.Context(), s, agentName, params.Limit, params.PageToken, query,
		list, fileAggregatedEvent, cursor)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListFileObservabilitySummaryResponse{
		Events:        items,
		NextPageToken: next,
	})
}

// ListNetworkObservability handles raw network events for one Agent.
func (s *Service) ListNetworkObservability(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListNetworkObservabilityParams) {
	query := observabilityQuery{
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
	items, next, apiErr := listObservabilityEvents(r.Context(), s, agentName, params.Limit, params.PageToken, query,
		list, networkEvent, cursor)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListNetworkObservabilityResponse{
		Events:        items,
		NextPageToken: next,
	})
}

// ListNetworkObservabilitySummary handles aggregated network events for one Agent.
func (s *Service) ListNetworkObservabilitySummary(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListNetworkObservabilitySummaryParams) {
	query := observabilityQuery{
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
	items, next, apiErr := listObservabilityEvents(r.Context(), s, agentName, params.Limit, params.PageToken, query,
		list, networkAggregatedEvent, cursor)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListNetworkObservabilitySummaryResponse{
		Events:        items,
		NextPageToken: next,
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

func listObservabilityEvents[C pageCursor, Row, Item any](ctx context.Context, s *Service, agentName string, limit *gatewayapi.LimitQuery, token *gatewayapi.PageTokenQuery, query observabilityQuery, list func(context.Context, eventPage[C]) ([]Row, error), convert func(Row) Item, cursor func(Row) C) ([]Item, string, *apiutil.APIError) {
	namespace, apiErr := s.authorizeObservability(ctx, agentName, nil)
	if apiErr != nil {
		return nil, "", apiErr
	}
	page := eventPage[C]{
		agentName: agentName,
		namespace: namespace,
		limit:     pageLimit(limit),
	}
	page.observabilityFilter, apiErr = decodeObservabilityQuery(query)
	if apiErr != nil {
		return nil, "", apiErr
	}
	page.cursor, page.cursorSet, apiErr = decodeCursorPageToken[C](token)
	if apiErr != nil {
		return nil, "", apiErr
	}
	rows, err := list(ctx, page)
	if err != nil {
		return nil, "", apiutil.RequestFailed(err)
	}
	items, next := cursorPage(rows, page.limit, convert, cursor)
	return items, next, nil
}

func rawEventParams(p eventPage[eventPageCursor]) gatewaydb.GatewayListProcessEventsParams {
	return gatewaydb.GatewayListProcessEventsParams{
		TenantNamespace: p.namespace,
		AgentName:       p.agentName,
		EventTimeAfter:  p.after,
		EventTimeBefore: p.before,
		Action:          p.action,
		CursorSet:       p.cursorSet,
		CursorEventTime: p.cursor.EventTime,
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
		PodNamespace:      row.PodNamespace,
		PodName:           row.PodName,
		Process:           row.Process,
		ParentProcess:     row.ParentProcess,
		CommandInvocation: row.CommandInvocation,
		Action:            gatewayapi.ObservabilityAction(row.Action),
		Source:            row.Source,
	}
}

func fileEvent(row gatewaydb.GatewayListFileEventsRow) gatewayapi.FileObservabilityEvent {
	return gatewayapi.FileObservabilityEvent{
		Id:                row.ID,
		AgentName:         row.AgentName,
		EventTime:         row.EventTime,
		IngestedAt:        row.IngestedAt,
		PodNamespace:      row.PodNamespace,
		PodName:           row.PodName,
		FilePathAccessed:  row.FilePathAccessed,
		Process:           row.Process,
		CommandInvocation: row.CommandInvocation,
		Action:            gatewayapi.ObservabilityAction(row.Action),
		Source:            row.Source,
	}
}

func networkEvent(row gatewaydb.GatewayListNetworkEventsRow) gatewayapi.NetworkObservabilityEvent {
	return gatewayapi.NetworkObservabilityEvent{
		Id:                row.ID,
		AgentName:         row.AgentName,
		EventTime:         row.EventTime,
		IngestedAt:        row.IngestedAt,
		PodNamespace:      row.PodNamespace,
		PodName:           row.PodName,
		DestinationDomain: row.DestinationDomain,
		DestinationIp:     row.DestinationIp,
		DestinationPort:   row.DestinationPort,
		Protocol:          row.Protocol,
		Action:            gatewayapi.ObservabilityAction(row.Action),
		Source:            row.Source,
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
		Source:            row.Source,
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
		Source:            row.Source,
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
		Source:            row.Source,
		Occurrences:       row.Occurrences,
	}
}
