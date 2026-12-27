package gateway

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

// guardrailEventReader caches parameter types while planning each filter combination.
// A generic plan can scan the full retained history for a single source.
type guardrailEventReader struct {
	gatewaydb.DBTX
}

// Query uses parameter descriptions without reusing a generic filter plan.
func (reader guardrailEventReader) Query(ctx context.Context, query string, args ...any) (pgx.Rows, error) {
	args = append([]any{pgx.QueryExecModeCacheDescribe}, args...)
	return reader.DBTX.Query(ctx, query, args...)
}

type guardrailEventPageCursor struct {
	Filters gatewaydb.GatewayListGuardrailEventsParams `json:"filters"`
	At      time.Time                                  `json:"at"`
	ID      string                                     `json:"id"`
}

func (c guardrailEventPageCursor) valid() bool { return !c.At.IsZero() && c.ID != "" }

func (s *Service) guardrailEventAccess(r *http.Request, operation authorization.Operation) (resourceAccess, *apiutil.APIError) {
	return s.resolveResourceAccess(r.Context(), resourceAccessRequest{
		configuration: true,
		resource:      "Guardrail Event",
		workspaceID:   r.Header.Get("X-AgentZ-Workspace-ID"),
		operation:     operation,
	})
}

// ListGuardrailEventSources lists available sources in the authorized scope.
func (s *Service) ListGuardrailEventSources(w http.ResponseWriter, r *http.Request, _ gatewayapi.ListGuardrailEventSourcesParams) {
	access, apiErr := s.guardrailEventAccess(r, authorization.OperationListGuardrailEvents)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	params := gatewaydb.GatewayListGuardrailEventSourcesParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	rows, err := s.db.queries.GatewayListGuardrailEventSources(r.Context(), params)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("list guardrail event sources", err))
		return
	}
	result := gatewayapi.GuardrailEventSources{
		Agents: []gatewayapi.GuardrailAgentSource{},
		Apps:   []gatewayapi.LensApp{},
	}
	for _, row := range rows {
		if row.AgentName != "" {
			result.Agents = append(result.Agents, gatewayapi.GuardrailAgentSource{
				WorkspaceId: row.WorkspaceID,
				Name:        row.AgentName,
			})
			continue
		}
		app := gatewayapi.LensApp{ClientId: row.ClientID, Name: row.SourceName}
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
		result.Apps = append(result.Apps, app)
	}
	apiutil.WriteJSON(w, http.StatusOK, result)
}

// ListGuardrailEvents returns retained interventions within the caller's authorized scope.
func (s *Service) ListGuardrailEvents(w http.ResponseWriter, r *http.Request, params gatewayapi.ListGuardrailEventsParams) {
	s.serveGuardrailEvents(w, r, params, false)
}

// GetGuardrailEventChart counts interventions over the complete selected range.
func (s *Service) GetGuardrailEventChart(w http.ResponseWriter, r *http.Request, params gatewayapi.GetGuardrailEventChartParams) {
	filters := gatewayapi.ListGuardrailEventsParams{
		WorkspaceId: params.WorkspaceId,
		AgentName:   params.AgentName,
		ClientId:    params.ClientId,
		From:        params.From,
		To:          params.To,
		TraceId:     params.TraceId,
		SessionId:   params.SessionId,
	}
	if params.Action != nil {
		filters.Action = new(gatewayapi.ListGuardrailEventsParamsAction(*params.Action))
	}
	if params.Phase != nil {
		filters.Phase = new(gatewayapi.ListGuardrailEventsParamsPhase(*params.Phase))
	}
	s.serveGuardrailEvents(w, r, filters, true)
}

func (s *Service) serveGuardrailEvents(w http.ResponseWriter, r *http.Request, params gatewayapi.ListGuardrailEventsParams, chart bool) {
	access, apiErr := s.guardrailEventAccess(r, authorization.OperationListGuardrailEvents)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := ptr.Deref(params.Limit, 25)
	cursor, set, apiErr := decodeCursorPageToken[guardrailEventPageCursor](params.Cursor)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	before := time.Now().UTC()
	after := before.Add(-24 * time.Hour)
	if set {
		after, before = cursor.Filters.StartedAfter, cursor.Filters.StartedBefore
	}
	if params.From != nil {
		after = params.From.UTC()
	}
	if params.To != nil {
		before = params.To.UTC()
	}
	if !after.Before(before) || before.Sub(after) > 30*24*time.Hour {
		apiutil.WriteError(w, r, apiutil.BadRequest("Select a time range of up to 30 days", errBadRequest))
		return
	}
	filters := gatewaydb.GatewayListGuardrailEventsParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		PageSize:       int32(limit + 1),
		StartedAfter:   after,
		StartedBefore:  before,
	}
	if params.WorkspaceId != nil {
		if access.workspaceID != "" && *params.WorkspaceId != access.workspaceID {
			apiutil.WriteError(w, r, apiutil.BadRequest("Workspace filter must match the request scope", errBadRequest))
			return
		}
		filters.WorkspaceID = *params.WorkspaceId
	}
	if params.AgentName != nil {
		filters.AgentName = *params.AgentName
	}
	if params.ClientId != nil {
		filters.ClientID = *params.ClientId
	}
	if filters.AgentName != "" && filters.ClientID != "" {
		apiutil.WriteError(w, r, apiutil.BadRequest("Select an agent or an external source", errBadRequest))
		return
	}
	if filters.AgentName != "" && filters.WorkspaceID == "" {
		apiutil.WriteError(w, r, apiutil.BadRequest("Select a workspace with the agent", errBadRequest))
		return
	}
	if params.Action != nil {
		filters.Action = string(*params.Action)
	}
	if params.Phase != nil {
		filters.Phase = string(*params.Phase)
	}
	if params.TraceId != nil {
		filters.TraceID = *params.TraceId
	}
	if params.SessionId != nil {
		filters.SessionID = *params.SessionId
	}
	if set && cursor.Filters != filters {
		apiutil.WriteError(w, r, invalidPageToken(errBadRequest))
		return
	}
	if filters.TraceID != "" {
		trace, err := hex.DecodeString(filters.TraceID)
		if err != nil || len(trace) != 16 {
			apiutil.WriteError(w, r, apiutil.BadRequest("Trace ID must contain 32 hexadecimal characters", errBadRequest))
			return
		}
	}
	queries := gatewaydb.New(guardrailEventReader{DBTX: s.db.pool})
	if chart {
		seconds := int32(math.Ceil(before.Sub(after).Seconds() / 60))
		rows, err := queries.GatewayGetGuardrailEventChart(r.Context(), gatewaydb.GatewayGetGuardrailEventChartParams{
			OrganizationID: filters.OrganizationID,
			WorkspaceID:    filters.WorkspaceID,
			AgentName:      filters.AgentName,
			ClientID:       filters.ClientID,
			StartedAfter:   after,
			StartedBefore:  before,
			BucketSeconds:  seconds,
			Action:         filters.Action,
			Phase:          filters.Phase,
			TraceID:        filters.TraceID,
			SessionID:      filters.SessionID,
		})
		if err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("count guardrail events", err))
			return
		}
		result := gatewayapi.GuardrailEventChart{
			Points:        make([]gatewayapi.GuardrailEventChartPoint, 0, len(rows)),
			BucketSeconds: int64(seconds),
		}
		for _, row := range rows {
			result.Points = append(result.Points, gatewayapi.GuardrailEventChartPoint{
				Time:  row.Time,
				Count: row.Count,
			})
			result.Total += row.Count
		}
		apiutil.WriteJSON(w, http.StatusOK, result)
		return
	}
	query := filters
	query.CursorAt = cursor.At
	query.CursorID = cursor.ID
	rows, err := queries.GatewayListGuardrailEvents(r.Context(), query)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("list guardrail events", err))
		return
	}
	result := gatewayapi.ListGuardrailEventsResponse{
		Events: make([]gatewayapi.GuardrailEvent, 0, min(len(rows), limit)),
	}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[len(rows)-1]
		nextCursor := guardrailEventPageCursor{
			Filters: filters,
			At:      last.ObserverGuardrailEvent.OccurredAt,
			ID:      last.ObserverGuardrailEvent.ID,
		}
		result.NextCursor = new(encodeCursorPageToken(nextCursor))
	}
	for _, row := range rows {
		event, err := guardrailEventView(row.ObserverGuardrailEvent, row.SubjectName)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		result.Events = append(result.Events, event)
	}
	apiutil.WriteJSON(w, http.StatusOK, result)
}

// GetGuardrailEvent returns one evaluation with captured content gated by Lens access.
func (s *Service) GetGuardrailEvent(w http.ResponseWriter, r *http.Request, eventID string, _ gatewayapi.GetGuardrailEventParams) {
	access, apiErr := s.guardrailEventAccess(r, authorization.OperationGetGuardrailEvent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	row, err := s.db.queries.GatewayGetGuardrailEvent(r.Context(), gatewaydb.GatewayGetGuardrailEventParams{
		ID:             eventID,
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get guardrail event", err))
		return
	}
	event, err := guardrailEventView(row.ObserverGuardrailEvent, row.SubjectName)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	stored := row.ObserverGuardrailEvent
	event.TraceSource, err = s.guardrailTraceSource(r.Context(), access, eventID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	// Request bodies require the same workspace, agent/session, and Lens
	// permissions as the correlated model call. List responses stay metadata-only.
	if event.TraceSource != nil && event.Evaluation.Phase == gatewayapi.GuardrailRuntimeEvaluationPhaseRequest {
		if apiErr := s.readGuardrailRequest(r, access, stored, &event); apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
	}
	apiutil.WriteJSON(w, http.StatusOK, event)
}

// readGuardrailRequest reads the request body from the control plane or from
// the cluster of the event's workspace, which an Organisation viewer has not
// selected. Either read takes time, so the body is withheld unless the caller
// may still read the correlated model call afterwards.
func (s *Service) readGuardrailRequest(r *http.Request, access resourceAccess, row gatewaydb.ObserverGuardrailEvent, event *gatewayapi.GuardrailEvent) *apiutil.APIError {
	stillReadable := func(ctx context.Context) *apiutil.APIError {
		access, apiErr := s.guardrailEventAccess(r.WithContext(ctx), authorization.OperationGetGuardrailEvent)
		if apiErr != nil {
			return apiErr
		}
		source, err := s.guardrailTraceSource(ctx, access, row.ID)
		if err != nil {
			return apiutil.RequestFailed(err)
		}
		if source == nil {
			return resourceForbidden(errors.New("the correlated model call is no longer readable"))
		}
		return nil
	}
	if !row.InstallationID.Valid {
		body, err := s.db.queries.GatewayGetGuardrailRequest(r.Context(), gatewaydb.GatewayGetGuardrailRequestParams{
			ID:             row.ID,
			OrganizationID: access.organizationID,
			WorkspaceID:    access.workspaceID,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return apiutil.RequestFailed(err)
		}
		if len(body) > 0 {
			event.RequestBody = new(string(body))
		}
		return stillReadable(r.Context())
	}
	placed := access
	placed.workspaceID = row.WorkspaceID
	if _, apiErr := s.configurationPlacement(r.Context(), &placed); apiErr != nil {
		return apiErr
	}
	from := contentSource{
		kind:    pb.ObservedValue_GUARDRAIL,
		owner:   row.ClientID,
		traceID: row.TraceID,
		spanID:  row.SpanID,
		start:   row.OccurredAt,
		expires: row.DetailExpiresAt,
	}
	var missing contentRequest
	missing.field(from, pb.ObservedValue_GUARDRAIL_REQUEST, &event.RequestGap, func(data []byte) {
		if string(data) != "null" {
			event.RequestBody = new(string(data))
		}
	})
	return s.readContent(r.Context(), placed, missing, stillReadable)
}

func (s *Service) guardrailTraceSource(ctx context.Context, access resourceAccess, eventID string) (*gatewayapi.GuardrailTraceSource, error) {
	rows, err := s.db.queries.GatewayFindGuardrailTraceSource(ctx, gatewaydb.GatewayFindGuardrailTraceSourceParams{
		EventID:        eventID,
		OrganizationID: access.organizationID,
	})
	if err != nil {
		return nil, fmt.Errorf("find guardrail trace source: %w", err)
	}
	// Independent gateway and SDK traces share a session and time interval.
	// Multiple matching model calls are ambiguous, so never pick a nearby call.
	if len(rows) != 1 {
		return nil, nil
	}
	source := rows[0]
	scope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    source.WorkspaceID,
	}
	if !access.effective.Allows(scope, authorization.OperationReadObservability) {
		return nil, nil
	}
	switch {
	case source.AgentName != "":
		target := access
		target.workspaceID = source.WorkspaceID
		target.namespace = source.Namespace
		allowed, err := s.agentOperationAllowed(ctx, target, source.AgentName, authorization.OperationUseSharedAgent)
		if err != nil {
			return nil, fmt.Errorf("authorize guardrail trace source: %w", err)
		}
		if !allowed {
			return nil, nil
		}
		if source.WorkspaceType == string(agentzv1alpha1.WorkspaceTypeCoding) {
			_, err := s.resolveCodingSession(ctx, target, source.AgentName, source.SessionID)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, nil
			}
			if err != nil {
				return nil, fmt.Errorf("authorize guardrail trace session: %w", err)
			}
		}
	default:
		exists, err := s.db.queries.GatewayLensAppExists(ctx, gatewaydb.GatewayLensAppExistsParams{
			OrganizationID: scope.OrganizationID,
			WorkspaceID:    source.WorkspaceID,
			ClientID:       source.ClientID,
		})
		if err != nil {
			return nil, fmt.Errorf("authorize guardrail app trace: %w", err)
		}
		if !exists {
			return nil, nil
		}
	}
	return &gatewayapi.GuardrailTraceSource{
		WorkspaceId: source.WorkspaceID,
		AgentName:   source.AgentName,
		ClientId:    source.ClientID,
		UserId:      source.UserID,
		SessionId:   source.SessionID,
		TraceId:     hex.EncodeToString(source.TraceID),
		SpanId:      hex.EncodeToString(source.SpanID),
		OperationId: source.OperationID,
		Listed:      source.Listed,
	}, nil
}

func guardrailEventView(row gatewaydb.ObserverGuardrailEvent, subjectName string) (gatewayapi.GuardrailEvent, error) {
	var evaluation gatewayapi.GuardrailRuntimeEvaluation
	if err := json.Unmarshal(row.Evaluation, &evaluation); err != nil {
		return gatewayapi.GuardrailEvent{}, err
	}
	return gatewayapi.GuardrailEvent{
		Id:             row.ID,
		SubjectName:    subjectName,
		OrganizationId: row.OrganizationID,
		WorkspaceId:    row.WorkspaceID,
		OccurredAt:     row.OccurredAt,
		ExpiresAt:      row.ExpiresAt,
		SandboxName:    row.SandboxName,
		AgentName:      row.AgentName,
		ClientId:       row.ClientID,
		SessionId:      row.SessionID,
		Model:          row.Model,
		TraceId:        hex.EncodeToString(row.TraceID),
		SpanId:         hex.EncodeToString(row.SpanID),
		Revision:       row.Revision,
		Evaluation:     evaluation,
	}, nil
}
