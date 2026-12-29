package gateway

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type appPageScope struct {
	OrganizationID string    `json:"organization_id"`
	WorkspaceID    string    `json:"workspace_id"`
	ClientID       string    `json:"client_id"`
	SessionID      string    `json:"session_id,omitempty"`
	UserID         string    `json:"user_id,omitempty"`
	TraceID        string    `json:"trace_id,omitempty"`
	Kind           string    `json:"kind"`
	After          time.Time `json:"after"`
	Before         time.Time `json:"before"`
}

type appSpanPageCursor struct {
	Scope     appPageScope `json:"scope"`
	StartTime time.Time    `json:"start_time"`
	ID        int64        `json:"id"`
	NonRoot   bool         `json:"non_root"`
}

type appSessionPageCursor struct {
	Scope     appPageScope `json:"scope"`
	LastSeen  time.Time    `json:"last_seen"`
	SessionID string       `json:"session_id"`
}

type appTracePageCursor struct {
	Scope     appPageScope `json:"scope"`
	StartedAt time.Time    `json:"started_at"`
	TraceID   string       `json:"trace_id"`
}

func (c appSpanPageCursor) valid() bool    { return !c.StartTime.IsZero() && c.ID >= 1 }
func (c appSessionPageCursor) valid() bool { return !c.LastSeen.IsZero() && c.SessionID != "" }
func (c appTracePageCursor) valid() bool   { return !c.StartedAt.IsZero() && c.TraceID != "" }

func (s *Service) appObservability(ctx context.Context, clientID string) (resourceAccess, *apiutil.APIError) {
	claims, apiErr := externalWorkspaceClaims(ctx)
	if apiErr != nil {
		return resourceAccess{}, apiErr
	}
	if claims.WorkspaceID == "" {
		return resourceAccess{}, resourceForbidden(errors.New("app telemetry requires a selected Workspace"))
	}
	access, apiErr := s.resolveResourceAccess(ctx, resourceAccessRequest{
		configuration: true,
		resource:      "Observability",
		workspaceID:   claims.WorkspaceID,
		operation:     authorization.OperationReadObservability,
	})
	if apiErr != nil {
		return resourceAccess{}, apiErr
	}
	if clientID == "" {
		return access, nil
	}
	// Data endpoints need availability without aggregating app metadata history.
	exists, err := s.db.queries.GatewayLensAppExists(ctx, gatewaydb.GatewayLensAppExistsParams{
		OrganizationID: claims.OrganizationID,
		WorkspaceID:    claims.WorkspaceID,
		ClientID:       clientID,
	})
	if err != nil {
		return access, mapGatewayStoreError("get app telemetry", err)
	}
	if !exists {
		return access, mapGatewayStoreError("get app telemetry", pgx.ErrNoRows)
	}
	return access, nil
}

// ListLensApps lists apps with approved selections or telemetry in the active Workspace.
func (s *Service) ListLensApps(w http.ResponseWriter, r *http.Request) {
	access, apiErr := s.appObservability(r.Context(), "")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	rows, err := s.db.queries.GatewayListLensApps(r.Context(), gatewaydb.GatewayListLensAppsParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apps := make([]gatewayapi.LensApp, 0, len(rows))
	for _, row := range rows {
		app := gatewayapi.LensApp{ClientId: row.ClientID, Name: row.Name}
		if row.UserID != "" {
			app.User = &gatewayapi.ResourceActor{
				Id:    row.UserID,
				Name:  &row.UserName,
				Email: new(openapi_types.Email(row.UserEmail)),
			}
			if row.UserImage.Valid {
				app.User.Image = &row.UserImage.String
			}
		}
		if row.AgentKind != "" {
			app.AgentKind = new(gatewayapi.LensAppAgentKind(row.AgentKind))
		}
		apps = append(apps, app)
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListLensAppsResponse{Apps: apps})
}

// ListAppSessions lists native conversation IDs using workspace observability authorization.
func (s *Service) ListAppSessions(w http.ResponseWriter, r *http.Request, clientID string, params gatewayapi.ListAppSessionsParams) {
	access, apiErr := s.appObservability(r.Context(), clientID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)
	sessionID := ptr.Deref(params.SessionId, "")
	cursor, set, apiErr := decodeCursorPageToken[appSessionPageCursor](params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	scope := appPageScope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		ClientID:       clientID,
		Kind:           "sessions",
	}
	if set && (cursor.Scope != scope || sessionID != "") {
		apiutil.WriteError(w, r, invalidPageToken(errBadRequest))
		return
	}
	rows, err := s.db.queries.GatewayListAppSessions(r.Context(), gatewaydb.GatewayListAppSessionsParams{
		OrganizationID:  access.organizationID,
		WorkspaceID:     access.workspaceID,
		ClientID:        clientID,
		SessionID:       sessionID,
		CursorSet:       set,
		CursorLastSeen:  cursor.LastSeen,
		CursorSessionID: cursor.SessionID,
		PageSize:        int32(limit + 1),
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	session := func(row gatewaydb.GatewayListAppSessionsRow) gatewayapi.AppSession {
		return gatewayapi.AppSession{SessionId: row.SessionID, LastSeen: row.LastSeen}
	}
	pageCursor := func(row gatewaydb.GatewayListAppSessionsRow) appSessionPageCursor {
		return appSessionPageCursor{
			Scope:     scope,
			LastSeen:  row.LastSeen,
			SessionID: row.SessionID,
		}
	}
	sessions, next := cursorPage(rows, limit, session, pageCursor)
	result := gatewayapi.ListAppSessionsResponse{
		Sessions:      sessions,
		NextPageToken: next,
		HasNextPage:   next != "",
	}
	apiutil.WriteJSON(w, http.StatusOK, result)
}

// ListAppTraces lists scoped app traces without requiring a runtime session.
func (s *Service) ListAppTraces(w http.ResponseWriter, r *http.Request, clientID string, params gatewayapi.ListAppTracesParams) {
	access, apiErr := s.appObservability(r.Context(), clientID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)
	cursor, set, apiErr := decodeCursorPageToken[appTracePageCursor](params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	traceID, apiErr := decodeOptionalTraceCursor(cursor.TraceID, set)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	after, before, apiErr := startedRange(params.StartedAfter, params.StartedBefore)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	sessionID := ptr.Deref(params.SessionId, "")
	userID := ptr.Deref(params.UserId, "")
	scope := appPageScope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		ClientID:       clientID,
		SessionID:      sessionID,
		UserID:         userID,
		Kind:           "traces",
		After:          after,
		Before:         before,
	}
	if set && cursor.Scope != scope {
		apiutil.WriteError(w, r, invalidPageToken(errBadRequest))
		return
	}
	rows, err := s.db.queries.GatewayListAppTraces(r.Context(), gatewaydb.GatewayListAppTracesParams{
		OrganizationID:  access.organizationID,
		WorkspaceID:     access.workspaceID,
		ClientID:        clientID,
		SessionID:       sessionID,
		UserID:          userID,
		StartedAfter:    after,
		StartedBefore:   before,
		PageSize:        int32(limit + 1),
		CursorSet:       set,
		CursorStartedAt: cursor.StartedAt,
		CursorTraceID:   traceID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	trace := func(row gatewaydb.GatewayListAppTracesRow) gatewayapi.AppTrace {
		item := gatewayapi.AppTrace{
			TraceId:    hex.EncodeToString(row.TraceID),
			RootSpanId: hex.EncodeToString(row.RootSpanID),
			StartedAt:  row.StartedAt,
			EndedAt:    row.EndedAt,
			UpdatedAt:  row.UpdatedAt,
			SpanCount:  row.SpanCount,
			ErrorCount: row.ErrorCount,
			ToolCount:  row.ToolCount,
			ModelCount: row.ModelCount,
			StatusCode: row.StatusCode,
		}
		if row.AgentKind != "microsoft-copilot-studio" {
			item.DurationNs = &row.DurationNs
			item.DurationMs = new(float64(row.DurationNs) / float64(time.Millisecond))
		}
		if row.InputTokensKnown.Bool {
			item.InputTokens = &row.InputTokens
		}
		if row.OutputTokensKnown.Bool {
			item.OutputTokens = &row.OutputTokens
		}
		if row.CachedInputTokensKnown.Bool {
			item.CachedInputTokens = &row.CachedInputTokens
		}
		if row.CachedWriteTokensKnown.Bool {
			item.CachedWriteTokens = &row.CachedWriteTokens
		}
		if row.CostUsdKnown.Bool {
			item.CostUsd = &row.CostUsd
		}
		return item
	}
	pageCursor := func(row gatewaydb.GatewayListAppTracesRow) appTracePageCursor {
		return appTracePageCursor{
			Scope:     scope,
			StartedAt: row.StartedAt,
			TraceID:   hex.EncodeToString(row.TraceID),
		}
	}
	items, next := cursorPage(rows, limit, trace, pageCursor)
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListAppTracesResponse{Traces: items, NextPageToken: next})
}

// GetAppTraceChart aggregates the complete requested range independently of pagination.
func (s *Service) GetAppTraceChart(w http.ResponseWriter, r *http.Request, clientID string, params gatewayapi.GetAppTraceChartParams) {
	access, apiErr := s.appObservability(r.Context(), clientID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	after, before, apiErr := startedRange(params.StartedAfter, params.StartedBefore)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	rows, err := s.db.queries.GatewayGetAppTraceChart(r.Context(), gatewaydb.GatewayGetAppTraceChartParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		ClientID:       clientID,
		SessionID:      ptr.Deref(params.SessionId, ""),
		UserID:         ptr.Deref(params.UserId, ""),
		StartedAfter:   after,
		StartedBefore:  before,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	points := make([]gatewayapi.AppTraceChartPoint, 0, len(rows))
	for _, row := range rows {
		points = append(points, gatewayapi.AppTraceChartPoint{Time: row.Time, Count: row.Count})
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.AppTraceChartResponse{Points: points})
}

// ListAppSpans lists operation metadata within the authenticated app and Workspace.
func (s *Service) ListAppSpans(w http.ResponseWriter, r *http.Request, clientID string, traceID gatewayapi.TraceID, params gatewayapi.ListAppSpansParams) {
	access, apiErr := s.appObservability(r.Context(), clientID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)
	trace, apiErr := validTraceID(traceID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	cursor, set, apiErr := decodeCursorPageToken[appSpanPageCursor](params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	scope := appPageScope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		ClientID:       clientID,
		TraceID:        traceID,
		Kind:           "spans",
	}
	if set && cursor.Scope != scope {
		apiutil.WriteError(w, r, invalidPageToken(errBadRequest))
		return
	}
	rows, err := s.db.queries.GatewayListAppSpans(r.Context(), gatewaydb.GatewayListAppSpansParams{
		OrganizationID:  access.organizationID,
		WorkspaceID:     access.workspaceID,
		ClientID:        clientID,
		TraceID:         trace,
		CursorSet:       set,
		CursorNonRoot:   cursor.NonRoot,
		CursorStartTime: cursor.StartTime,
		CursorID:        cursor.ID,
		PageSize:        int32(limit + 1),
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	span := func(row gatewaydb.GatewayListAppSpansRow) gatewayapi.AppSpan {
		return appSpan(row.ObserverAppSpan)
	}
	pageCursor := func(row gatewaydb.GatewayListAppSpansRow) appSpanPageCursor {
		return appSpanPageCursor{
			Scope:     scope,
			NonRoot:   row.ObserverAppSpan.ResourceKind != "turn",
			StartTime: row.ObserverAppSpan.StartTime,
			ID:        row.ObserverAppSpan.ID,
		}
	}
	spans, next := cursorPage(rows, limit, span, pageCursor)
	result := gatewayapi.ListAppSpansResponse{
		Spans:         spans,
		NextPageToken: next,
		Recording:     []gatewayapi.AppOperationResponse{},
	}
	if ptr.Deref(params.IncludeRecording, false) && len(spans) > 0 {
		ids := make([]int64, len(spans))
		var prompt int64
		for i, span := range spans {
			ids[i] = span.Id
			recordsPrompt := span.ResourceKind == "inference" || span.OperationName == "observe_context"
			if !set && prompt == 0 && recordsPrompt {
				prompt = span.Id
			}
		}
		rows, err := s.db.queries.GatewayGetAppOperations(r.Context(), gatewaydb.GatewayGetAppOperationsParams{
			OrganizationID:    access.organizationID,
			WorkspaceID:       access.workspaceID,
			ClientID:          clientID,
			OperationIds:      ids,
			Recording:         true,
			PromptOperationID: prompt,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if len(rows) != len(ids) {
			apiutil.WriteError(w, r, mapGatewayStoreError("get app operations", pgx.ErrNoRows))
			return
		}
		result.Recording = make([]gatewayapi.AppOperationResponse, len(rows))
		var missing contentRequest
		for i, row := range rows {
			result.Recording[i], err = appOperation(row)
			if err != nil {
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
				return
			}
			missing.appOperation(row, &result.Recording[i], true, row.ObserverAppSpan.ID == prompt)
		}
		observing := s.stillObservesApp(clientID)
		if apiErr := s.readContent(r.Context(), access, missing, observing); apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
	}
	apiutil.WriteJSON(w, http.StatusOK, result)
}

// GetAppOperation retrieves one operation and its payload using the complete viewer scope.
func (s *Service) GetAppOperation(w http.ResponseWriter, r *http.Request, clientID string, operationID int64) {
	access, apiErr := s.appObservability(r.Context(), clientID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	rows, err := s.db.queries.GatewayGetAppOperations(r.Context(), gatewaydb.GatewayGetAppOperationsParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		ClientID:       clientID,
		OperationIds:   []int64{operationID},
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get app operation", err))
		return
	}
	if len(rows) == 0 {
		apiutil.WriteError(w, r, mapGatewayStoreError("get app operation", pgx.ErrNoRows))
		return
	}
	result, err := appOperation(rows[0])
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	var missing contentRequest
	missing.appOperation(rows[0], &result, false, true)
	observing := s.stillObservesApp(clientID)
	if apiErr := s.readContent(r.Context(), access, missing, observing); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, result)
}

// startedRange bounds a trace query, defaulting each open end to all time.
func startedRange(after, before *time.Time) (time.Time, time.Time, *apiutil.APIError) {
	from, to := time.Unix(0, 0).UTC(), time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	if after != nil {
		from = after.UTC()
	}
	if before != nil {
		to = before.UTC()
	}
	if from.After(to) {
		return time.Time{}, time.Time{}, apiutil.BadRequest("started_after must not exceed started_before", errBadRequest)
	}
	return from, to, nil
}

func appOperation(row gatewaydb.GatewayGetAppOperationsRow) (gatewayapi.AppOperationResponse, error) {
	result := gatewayapi.AppOperationResponse{Span: appSpan(row.ObserverAppSpan)}
	payloads := map[*string][]byte{
		&result.Payload.InputMessages:  row.InputMessages,
		&result.Payload.OutputMessages: row.OutputMessages,
		&result.Payload.ToolArguments:  row.ToolArguments,
		&result.Payload.ToolResult:     row.ToolResult,
		&result.ToolError:              row.ToolError,
	}
	var formatted bytes.Buffer
	for target, raw := range payloads {
		formatted.Reset()
		if err := json.Indent(&formatted, raw, "", "  "); err != nil {
			return gatewayapi.AppOperationResponse{}, err
		}
		*target = formatted.String()
	}
	return result, nil
}

func (s *Service) stillObservesApp(clientID string) func(context.Context) *apiutil.APIError {
	return func(ctx context.Context) *apiutil.APIError {
		_, apiErr := s.appObservability(ctx, clientID)
		return apiErr
	}
}

// appOperation asks for the content of op that a cluster holds.
func (r *contentRequest) appOperation(row gatewaydb.GatewayGetAppOperationsRow, op *gatewayapi.AppOperationResponse, recording, prompt bool) {
	set := func(target *string) func([]byte) {
		return func(data []byte) {
			var formatted bytes.Buffer
			// readContent has already checked that data is valid JSON.
			_ = json.Indent(&formatted, data, "", "  ")
			*target = formatted.String()
		}
	}
	span := row.ObserverAppSpan
	from := contentSource{
		kind:    pb.ObservedValue_APP,
		owner:   span.ClientID,
		traceID: row.CapturedTraceID,
		spanID:  row.CapturedSpanID,
		start:   row.CapturedStartTime.Time,
		expires: row.CapturedExpiresAt,
	}
	held := row.CapturedInstallationID.Valid
	if row.Derived {
		switch {
		case held:
			call := &pb.ObservedValue{Part: &pb.ObservedValue_ToolCallId{ToolCallId: span.ToolCallID}}
			r.add(from, call, &op.Gap, set(&op.Payload.ToolArguments))
		case span.InstallationID.Valid:
			op.Gap = missingContent()
		}
		if row.ResultInstallationID.Valid {
			from.traceID, from.spanID = row.ResultTraceID, row.ResultSpanID
			from.start, from.expires = row.ResultStartTime.Time, row.ResultExpiresAt
			position := &pb.ToolResultPosition{
				Protocol: row.ResultProtocol.String,
				Ordinal:  row.ResultOrdinal.Int64,
			}
			r.add(from, &pb.ObservedValue{Part: &pb.ObservedValue_ToolResult{ToolResult: position}}, &op.Gap, set(&op.Payload.ToolResult))
		}
		return
	}
	if !held {
		return
	}
	output := pb.ObservedValue_OUTPUT_MESSAGES
	if recording {
		output = pb.ObservedValue_COMPLETION
	}
	switch {
	case span.SpanClass == "tool":
		r.field(from, pb.ObservedValue_TOOL_ARGUMENTS, &op.Gap, set(&op.Payload.ToolArguments))
		r.field(from, pb.ObservedValue_TOOL_RESULT, &op.Gap, set(&op.Payload.ToolResult))
		r.field(from, pb.ObservedValue_TOOL_ERROR, &op.Gap, set(&op.ToolError))
	case prompt:
		r.field(from, pb.ObservedValue_INPUT_MESSAGES, &op.Gap, set(&op.Payload.InputMessages))
		fallthrough
	default:
		r.field(from, output, &op.Gap, set(&op.Payload.OutputMessages))
	}
	if !recording && span.ErrorMessage != "" {
		r.field(from, pb.ObservedValue_ERROR_MESSAGE, &op.Gap, fullError(&op.Span.ErrorMessage))
	}
}

func appSpan(row gatewaydb.ObserverAppSpan) gatewayapi.AppSpan {
	span := gatewayapi.AppSpan{
		Id:            row.ID,
		TraceId:       hex.EncodeToString(row.TraceID),
		SpanId:        hex.EncodeToString(row.SpanID),
		ParentSpanId:  hex.EncodeToString(row.ParentSpanID),
		StartTime:     row.StartTime,
		EndTime:       row.EndTime,
		IngestedAt:    row.IngestedAt,
		Name:          row.Name,
		SpanClass:     row.SpanClass,
		OperationName: row.OperationName,
		Kind:          "SERVER",
		StatusCode:    row.StatusCode,
		ErrorType:     row.ErrorType,
		ErrorMessage:  row.ErrorMessage,
		Model:         row.Model,
		ToolName:      row.ToolName,
		SessionId:     row.SessionID,
		GrantId:       row.GrantID,
		ApiKeyId:      row.ApiKeyID,
		UserId:        row.UserID,
		ResourceKind:  row.ResourceKind,
		ResourceName:  row.ResourceName,
		TargetId:      row.TargetID,
	}
	if row.ResourceKind != "tool" && row.AgentKind != "microsoft-copilot-studio" {
		span.DurationNs = &row.DurationNs
		span.DurationMs = new(float64(row.DurationNs) / float64(time.Millisecond))
	}
	if row.InputTokens.Valid {
		span.InputTokens = &row.InputTokens.Int64
	}
	if row.OutputTokens.Valid {
		span.OutputTokens = &row.OutputTokens.Int64
	}
	if row.ReasoningTokens.Valid {
		span.ReasoningTokens = &row.ReasoningTokens.Int64
	}
	if row.CachedInputTokens.Valid {
		span.CachedInputTokens = &row.CachedInputTokens.Int64
	}
	if row.CachedWriteTokens.Valid {
		span.CachedWriteTokens = &row.CachedWriteTokens.Int64
	}
	if row.CostUsd.Valid {
		span.CostUsd = &row.CostUsd.Float64
	}
	return span
}

// GetAppMCPGraph counts actual native tool executions within the selected Workspace.
func (s *Service) GetAppMCPGraph(w http.ResponseWriter, r *http.Request, clientID string, params gatewayapi.GetAppMCPGraphParams) {
	// The metadata lookup below also verifies app availability.
	access, apiErr := s.appObservability(r.Context(), "")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	appRow, err := s.db.queries.GatewayGetLensApp(r.Context(), gatewaydb.GatewayGetLensAppParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		ClientID:       clientID,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get app telemetry", err))
		return
	}
	app := gatewayapi.LensApp{ClientId: appRow.ClientID, Name: appRow.Name}
	if appRow.AgentKind != "" {
		app.AgentKind = new(gatewayapi.LensAppAgentKind(appRow.AgentKind))
	}
	after, before := params.From.UTC(), params.To.UTC().Add(24*time.Hour)
	if !after.Before(before) {
		apiutil.WriteError(w, r, apiutil.BadRequest("from must not exceed to", errBadRequest))
		return
	}
	rows, err := s.db.queries.GatewayGetAppMCPGraph(r.Context(), gatewaydb.GatewayGetAppMCPGraphParams{
		OrganizationID:  access.organizationID,
		WorkspaceID:     access.workspaceID,
		ClientID:        clientID,
		SessionID:       ptr.Deref(params.SessionId, ""),
		UserID:          ptr.Deref(params.UserId, ""),
		StartTimeAfter:  after,
		StartTimeBefore: before,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	graph := gatewayapi.AppMCPGraphResponse{
		App:         app,
		Connections: []gatewayapi.MCPGraphConnection{},
		Tools:       []gatewayapi.MCPGraphTool{},
		Edges:       []gatewayapi.MCPGraphEdge{},
	}
	connections := map[string]bool{}
	copilotStudio := appRow.AgentKind == "microsoft-copilot-studio"
	for _, row := range rows {
		connectionID := "connection:" + row.ResourceUid
		if !connections[connectionID] {
			connection := gatewayapi.MCPGraphConnection{Id: connectionID, Name: row.ResourceName}
			switch {
			case !copilotStudio:
				object := &agentzv1alpha1.MCPConnection{}
				key := ctrlclient.ObjectKey{Namespace: row.ResourceNamespace, Name: row.ResourceName}
				err := s.kube.client.Get(r.Context(), key, object)
				if err != nil && !apierrors.IsNotFound(err) {
					apiutil.WriteError(w, r, apiutil.RequestFailed(err))
					return
				}
				if err == nil && string(object.UID) == row.ResourceUid {
					connection.ServerUrl = &object.Spec.Endpoint.URL
				}
			case row.ResourceName == "DynamicServerToolDefinition":
				connection.Name = "MCP tools"
			case row.ResourceName == "PrebuiltToolDefinition":
				connection.Name = "Built-in tools"
			}
			graph.Connections = append(graph.Connections, connection)
			graph.Edges = append(graph.Edges, gatewayapi.MCPGraphEdge{
				Source: "app:" + clientID,
				Target: connectionID,
				Kind:   gatewayapi.AppConnection,
			})
			connections[connectionID] = true
		}
		toolID := connectionID + ":tool:" + row.ToolName
		graph.Tools = append(graph.Tools, gatewayapi.MCPGraphTool{
			Id:           toolID,
			ConnectionId: connectionID,
			Name:         row.ToolName,
		})
		edge := gatewayapi.MCPGraphEdge{
			Source:       connectionID,
			Target:       toolID,
			Kind:         gatewayapi.ConnectionTool,
			AvgLatencyMs: &row.AvgLatencyMs,
			SuccessCount: &row.SuccessCount,
			FailedCount:  &row.FailedCount,
			LastCalledAt: &row.LastCalledAt,
		}
		if copilotStudio {
			edge.AvgLatencyMs = nil
			edge.SuccessCount = nil
			edge.FailedCount = nil
			edge.AllowedCount = &row.AllowedCount
			edge.BlockedCount = &row.BlockedCount
		}
		graph.Edges = append(graph.Edges, edge)
	}
	apiutil.WriteJSON(w, http.StatusOK, graph)
}
