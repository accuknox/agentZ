package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	dashboarddb "github.com/accuknox/agentz/internal/gateway/dashboard/db"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	dashboardPageSize   = 25
	dashboardRetention  = 30 * 24 * time.Hour
	dashboardFutureSkew = 5 * time.Minute
)

type dashboardPageCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        uuid.UUID `json:"id"`
}

func (c dashboardPageCursor) valid() bool { return !c.CreatedAt.IsZero() && c.ID != uuid.Nil }

type dashboardWidgetInsert struct {
	Position   int                                  `json:"position"`
	Name       string                               `json:"name"`
	Title      string                               `json:"title"`
	Kind       gatewayapi.DashboardWidgetKind       `json:"kind"`
	Mode       gatewayapi.DashboardWidgetMode       `json:"mode"`
	Width      gatewayapi.DashboardWidgetWidth      `json:"width"`
	Definition gatewayapi.DashboardWidgetDefinition `json:"definition"`
}

type dashboardStoredRecord struct {
	RecordedAt *time.Time                     `json:"recorded_at,omitempty"`
	Payload    gatewayapi.DashboardDataRecord `json:"payload"`
	ByteSize   int                            `json:"byte_size"`
}

type dashboardQuotaLimitError struct {
	field      string
	message    string
	attempted  int64
	limit      int64
	retryAfter time.Duration
	cause      error
}

// Error describes the exhausted dashboard quota.
func (e *dashboardQuotaLimitError) Error() string {
	return e.message
}

// Unwrap preserves the database error that rejected the quota reservation.
func (e *dashboardQuotaLimitError) Unwrap() error {
	return e.cause
}

// ListDashboards lists dashboards visible in the selected Workspace.
func (s *Service) ListDashboards(w http.ResponseWriter, r *http.Request, params gatewayapi.ListDashboardsParams) {
	access, apiErr := s.resolveAgentAccess(r.Context(), "", authorization.OperationListAgents)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	capabilities, err := s.agentCapabilityProjections(r.Context(), access, ptr.Deref(params.AgentName, ""))
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	agents := usableAgentNames(nil, capabilities)
	if len(agents) == 0 {
		apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListDashboardsResponse{Dashboards: []gatewayapi.DashboardSummary{}})
		return
	}
	s.listDashboards(w, r, dashboarddb.DashboardListParams{
		TenantNamespace: access.namespace,
		WorkspaceID:     access.workspaceID,
		AgentNames:      agents,
	}, params.PageToken)
}

// ListAgentDashboards lists dashboards owned by one Agent.
func (s *Service) ListAgentDashboards(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListAgentDashboardsParams) {
	auth, ok := requestAuthState(r.Context())
	if !ok || auth.tenantNamespace == "" || auth.workspaceID == "" {
		apiutil.WriteError(w, r, apiutil.Unauthorized("missing dashboard request scope", errBadRequest))
		return
	}
	s.listDashboards(w, r, dashboarddb.DashboardListParams{
		TenantNamespace: auth.tenantNamespace,
		WorkspaceID:     auth.workspaceID,
		AgentNames:      []string{},
		AgentName:       pgtype.Text{String: agentName, Valid: true},
	}, params.PageToken)
}

func (s *Service) listDashboards(w http.ResponseWriter, r *http.Request, args dashboarddb.DashboardListParams, token *gatewayapi.PageTokenQuery) {
	cursor, cursorSet, apiErr := decodeCursorPageToken[dashboardPageCursor](token)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	args.PageSize = dashboardPageSize + 1
	if cursorSet {
		args.CursorCreatedAt = pgtype.Timestamptz{Time: cursor.CreatedAt, Valid: true}
		args.CursorID = pgtype.UUID{Bytes: cursor.ID, Valid: true}
	}

	rows, err := s.db.dashboards.DashboardList(r.Context(), args)
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("list dashboards", err))
		return
	}

	next := ""
	if len(rows) > dashboardPageSize {
		last := rows[dashboardPageSize-1]
		next = encodeCursorPageToken(dashboardPageCursor{CreatedAt: last.CreatedAt, ID: last.ID})
		rows = rows[:dashboardPageSize]
	}
	items := make([]gatewayapi.DashboardSummary, len(rows))
	for i, row := range rows {
		items[i] = gatewayapi.DashboardSummary{
			AgentName:   row.AgentName,
			CreatedAt:   row.CreatedAt,
			Name:        row.Name,
			Title:       row.Title,
			WidgetCount: row.WidgetCount,
		}
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListDashboardsResponse{Dashboards: items, NextPageToken: next})
}

func checkDashboardWrite(ctx context.Context, tx pgx.Tx, agentName string) *apiutil.APIError {
	auth, ok := requestAuthState(ctx)
	if !ok {
		return resourceForbidden(errBadRequest)
	}
	if auth.actorType != requestActorUser {
		return checkAuthoringWrite(ctx, tx)
	}
	q := gatewaydb.New(tx)
	access := resourceAccess{
		organizationID: auth.claims.OrganizationID,
		workspaceID:    auth.workspaceID,
		userID:         auth.claims.UserID,
	}
	effective, err := authorization.New(q).Resolve(ctx, authorization.Subject{
		OrganizationID: access.organizationID,
		UserID:         access.userID,
	})
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	if !effective.HasAccess(access.scope()) {
		return resourceForbidden(errBadRequest)
	}
	access.effective = effective
	allowed, err := resolveAgentUseAccess(ctx, q, access, agentName)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	if !allowed {
		return resourceForbidden(errBadRequest)
	}
	return nil
}

func (s *Service) dashboardDelivery(ctx context.Context, auth requestAuth, agent, name string, revision uuid.UUID) *apiutil.APIError {
	if auth.actorType == requestActorUser {
		access, apiErr := s.resolveAgentAccess(ctx, agent, authorization.OperationUseSharedAgent)
		if apiErr != nil {
			return apiErr
		}
		placement := auth.installationID == access.installationID && auth.workspaceUID == access.owner.UID
		if !placement || auth.tenantNamespace != access.namespace {
			return resourceForbidden(errBadRequest)
		}
	}
	row, err := s.db.dashboards.DashboardGet(ctx, dashboarddb.DashboardGetParams{
		TenantNamespace: auth.tenantNamespace,
		WorkspaceID:     auth.workspaceID,
		AgentName:       agent,
		Name:            name,
	})
	if err != nil {
		return mapDashboardStoreError("check dashboard revision", err)
	}
	if row.ID != revision {
		return staleDashboard()
	}
	return nil
}

// CreateDashboard stores a new dashboard definition.
func (s *Service) CreateDashboard(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.CreateDashboardParams) {
	s.saveDashboard(w, r, agentName, "", uuid.Nil, params.IdempotencyKey)
}

// UpdateDashboard replaces a definition only while its predecessor is current.
func (s *Service) UpdateDashboard(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, name gatewayapi.DashboardNamePath, params gatewayapi.UpdateDashboardParams) {
	s.saveDashboard(w, r, agentName, name, params.Revision, params.IdempotencyKey)
}

func staleDashboard() *apiutil.APIError {
	return apiutil.NewError(
		http.StatusConflict,
		"stale_dashboard_revision",
		"This dashboard changed or was removed. Keep your draft and read the current definition before retrying.",
		errBadRequest,
	)
}

func (s *Service) saveDashboard(w http.ResponseWriter, r *http.Request, agentName, name string, revision uuid.UUID, key string) {
	ctx := r.Context()
	auth, quota, apiErr := dashboardRequestState(ctx)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.CreateDashboardRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if name != "" && (req.Name != name || revision == uuid.Nil) {
		apiutil.WriteError(w, r, apiutil.BadRequest("Supply the same dashboard name and its current revision", errBadRequest))
		return
	}
	err := validateDashboard(req, quota.WidgetsPerDashboard)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.NewFieldError(
			http.StatusUnprocessableEntity,
			"invalid_dashboard",
			"dashboard definition is invalid",
			err,
			"dashboard",
			err.Error(),
		))
		return
	}

	tx, err := s.db.pool.Begin(ctx)
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("create dashboard", err))
		return
	}
	defer tx.Rollback(ctx)
	queries := dashboarddb.New(tx)
	_, err = queries.DashboardLockAgent(ctx, dashboarddb.DashboardLockAgentParams{
		TenantNamespace: auth.tenantNamespace,
		AgentName:       agentName,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("lock agent dashboard quota", err))
		return
	}

	if apiErr := checkDashboardWrite(ctx, tx, agentName); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	raw, err := json.Marshal([]any{auth.actorType, auth.actorID, auth.workspaceID, revision, req})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	digest := sha256.Sum256(raw)
	receipt, err := queries.DashboardDefinitionReceipt(ctx, dashboarddb.DashboardDefinitionReceiptParams{
		TenantNamespace: auth.tenantNamespace,
		AgentName:       agentName,
		IdempotencyKey:  key,
	})
	code := http.StatusCreated
	if name != "" {
		code = http.StatusOK
	}
	if err == nil {
		if !bytes.Equal(receipt.RequestHash, digest[:]) {
			apiutil.WriteError(w, r, apiutil.Conflict(
				"This idempotency key already identifies a different dashboard request",
				errBadRequest,
			))
			return
		}
		if err := tx.Rollback(ctx); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		s.writeDashboardDefinition(w, r, auth, agentName, req.Name, receipt.Revision, code)
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, mapDashboardStoreError("read dashboard receipt", err))
		return
	}
	var previous dashboarddb.Dashboard
	switch {
	case name != "":
		previous, err = queries.DashboardBeginEdit(ctx, dashboarddb.DashboardBeginEditParams{
			TenantNamespace: auth.tenantNamespace,
			WorkspaceID:     auth.workspaceID,
			AgentName:       agentName,
			Name:            name,
			Revision:        revision,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			apiutil.WriteError(w, r, staleDashboard())
			return
		}
		if err != nil {
			apiutil.WriteError(w, r, mapDashboardStoreError("edit dashboard", err))
			return
		}
	default:
		count, err := queries.DashboardCountForAgent(ctx, dashboarddb.DashboardCountForAgentParams{
			TenantNamespace: auth.tenantNamespace,
			WorkspaceID:     auth.workspaceID,
			AgentName:       agentName,
		})
		if err != nil {
			apiutil.WriteError(w, r, mapDashboardStoreError("count dashboards", err))
			return
		}
		if count >= int64(quota.DashboardsPerAgent) {
			apiutil.WriteError(w, r, apiutil.NewFieldError(
				http.StatusTooManyRequests,
				"dashboard_quota_exceeded",
				"agent dashboard limit reached. Delete a dashboard before retrying",
				errBadRequest,
				"name",
				fmt.Sprintf("agent may own at most %d dashboards", quota.DashboardsPerAgent),
			))
			return
		}
	}
	created, err := queries.DashboardCreate(ctx, dashboarddb.DashboardCreateParams{
		TenantNamespace:   auth.tenantNamespace,
		OrganizationID:    auth.organizationID,
		WorkspaceID:       auth.workspaceID,
		AgentName:         agentName,
		Name:              req.Name,
		OriginalCreatedAt: pgtype.Timestamptz{Time: previous.CreatedAt, Valid: name != ""},
		Title:             req.Title,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("create dashboard", err))
		return
	}
	widgets := make([]dashboardWidgetInsert, len(req.Widgets))
	for i, definition := range req.Widgets {
		widgets[i] = dashboardWidgetInsert{
			Position:   i,
			Name:       definition.Name,
			Title:      definition.Title,
			Kind:       definition.Kind,
			Mode:       definition.Mode,
			Width:      definition.Width,
			Definition: definition,
		}
	}
	rawWidgets, err := json.Marshal(widgets)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("encode dashboard widgets: %w", err)))
		return
	}
	if name != "" {
		err = queries.DashboardRetainWidgets(ctx, dashboarddb.DashboardRetainWidgetsParams{
			TenantNamespace: auth.tenantNamespace,
			DashboardID:     created.ID,
			PreviousID:      revision,
			Widgets:         rawWidgets,
		})
		if err == nil {
			_, err = queries.DashboardDelete(ctx, dashboarddb.DashboardDeleteParams{
				TenantNamespace: auth.tenantNamespace,
				WorkspaceID:     auth.workspaceID,
				AgentName:       agentName,
				Name:            previous.Name,
				Revision:        revision,
			})
		}
		if err != nil {
			apiutil.WriteError(w, r, mapDashboardStoreError("replace dashboard widgets", err))
			return
		}
	}
	err = queries.DashboardCreateWidgets(ctx, dashboarddb.DashboardCreateWidgetsParams{
		DashboardID:     created.ID,
		TenantNamespace: auth.tenantNamespace,
		Widgets:         rawWidgets,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("create dashboard widgets", err))
		return
	}
	err = queries.DashboardSaveDefinitionReceipt(ctx, dashboarddb.DashboardSaveDefinitionReceiptParams{
		TenantNamespace: auth.tenantNamespace,
		AgentName:       agentName,
		IdempotencyKey:  key,
		RequestHash:     digest[:],
		Revision:        created.ID,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("save dashboard receipt", err))
		return
	}
	err = tx.Commit(ctx)
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("commit dashboard", err))
		return
	}

	s.writeDashboardDefinition(w, r, auth, agentName, req.Name, created.ID, code)
}

func (s *Service) writeDashboardDefinition(w http.ResponseWriter, r *http.Request, auth requestAuth, agentName, name string, revision uuid.UUID, code int) {
	result, err := s.dashboard(r.Context(), auth, agentName, name)
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("read dashboard", err))
		return
	}
	if revision != uuid.Nil && result.Revision != revision {
		apiutil.WriteError(w, r, staleDashboard())
		return
	}
	apiErr := s.dashboardDelivery(r.Context(), auth, agentName, name, result.Revision)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, code, result)
}

// GetDashboard returns one dashboard definition and its widget revisions.
func (s *Service) GetDashboard(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, dashboardName gatewayapi.DashboardNamePath, _ gatewayapi.GetDashboardParams) {
	auth, _, apiErr := dashboardRequestState(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.writeDashboardDefinition(w, r, auth, agentName, dashboardName, uuid.Nil, http.StatusOK)
}

func (s *Service) dashboard(ctx context.Context, auth requestAuth, agentName, dashboardName string) (gatewayapi.Dashboard, error) {
	stored, err := s.db.dashboards.DashboardGet(ctx, dashboarddb.DashboardGetParams{
		TenantNamespace: auth.tenantNamespace,
		WorkspaceID:     auth.workspaceID,
		AgentName:       agentName,
		Name:            dashboardName,
	})
	if err != nil {
		return gatewayapi.Dashboard{}, err
	}
	rows, err := s.db.dashboards.DashboardListWidgets(ctx, dashboarddb.DashboardListWidgetsParams{
		TenantNamespace: auth.tenantNamespace,
		DashboardID:     stored.ID,
	})
	if err != nil {
		return gatewayapi.Dashboard{}, err
	}
	widgets := make([]gatewayapi.DashboardWidget, len(rows))
	for i, row := range rows {
		var definition gatewayapi.DashboardWidgetDefinition
		if err := json.Unmarshal(row.Definition, &definition); err != nil {
			return gatewayapi.Dashboard{}, fmt.Errorf("decode widget %q definition: %w", row.Name, err)
		}
		widgets[i] = gatewayapi.DashboardWidget{
			Axes:         definition.Axes,
			Columns:      definition.Columns,
			DataRevision: row.Revision,
			Kind:         definition.Kind,
			Maximum:      definition.Maximum,
			Minimum:      definition.Minimum,
			Mode:         definition.Mode,
			Name:         definition.Name,
			Series:       definition.Series,
			Thresholds:   definition.Thresholds,
			Title:        definition.Title,
			Width:        definition.Width,
		}
	}
	return gatewayapi.Dashboard{
		Revision:  stored.ID,
		AgentName: stored.AgentName,
		CreatedAt: stored.CreatedAt,
		Name:      stored.Name,
		Title:     stored.Title,
		Widgets:   widgets,
	}, nil
}

// DeleteDashboard removes a dashboard definition and all stored data.
func (s *Service) DeleteDashboard(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, dashboardName gatewayapi.DashboardNamePath, params gatewayapi.DeleteDashboardParams) {
	auth, _, apiErr := dashboardRequestState(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	tx, err := s.db.pool.Begin(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("begin dashboard removal", err))
		return
	}
	defer tx.Rollback(r.Context())
	if apiErr := checkDashboardWrite(r.Context(), tx, agentName); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	_, err = dashboarddb.New(tx).DashboardDelete(r.Context(), dashboarddb.DashboardDeleteParams{
		Revision:        params.Revision,
		TenantNamespace: auth.tenantNamespace,
		WorkspaceID:     auth.workspaceID,
		AgentName:       agentName,
		Name:            dashboardName,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, staleDashboard())
		return
	}
	if err == nil {
		err = tx.Commit(r.Context())
	}
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("delete dashboard", err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// PublishDashboardData validates and stores one idempotent widget update.
func (s *Service) PublishDashboardData(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, dashboardName gatewayapi.DashboardNamePath, widgetName gatewayapi.DashboardWidgetNamePath, params gatewayapi.PublishDashboardDataParams) {
	auth, quota, apiErr := dashboardRequestState(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	requestLimit := quota.Publish.RequestBytes.Value()
	r.Body = http.MaxBytesReader(w, r.Body, requestLimit)
	var req gatewayapi.PublishDashboardDataRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if len(req.Records) == 0 || len(req.Records) > int(quota.Publish.RecordsPerRequest) {
		apiutil.WriteError(w, r, apiutil.NewFieldError(
			http.StatusUnprocessableEntity,
			"invalid_dashboard_data",
			"dashboard data is invalid",
			errBadRequest,
			"records",
			fmt.Sprintf("must contain between 1 and %d records", quota.Publish.RecordsPerRequest),
		))
		return
	}

	intent, err := json.Marshal([]any{auth.actorType, auth.actorID, auth.workspaceID, dashboardName, widgetName, req})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	hash := sha256.Sum256(intent)
	receivedAt := time.Now().UTC()

	tx, err := s.db.pool.Begin(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("begin dashboard publish", err))
		return
	}
	defer tx.Rollback(r.Context())
	queries := dashboarddb.New(tx)
	if apiErr := checkDashboardWrite(r.Context(), tx, agentName); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	widget, err := queries.DashboardLockWidget(r.Context(), dashboarddb.DashboardLockWidgetParams{
		TenantNamespace: auth.tenantNamespace,
		WorkspaceID:     auth.workspaceID,
		AgentName:       agentName,
		DashboardName:   dashboardName,
		WidgetName:      widgetName,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("get dashboard widget", err))
		return
	}
	if widget.Revision != req.DataRevision {
		apiutil.WriteError(w, r, apiutil.NewFieldError(
			http.StatusConflict,
			"stale_dashboard_revision",
			"widget definition changed. Get the dashboard and retry with its current data_revision",
			errBadRequest,
			"data_revision",
			"does not match the current widget revision",
		))
		return
	}
	var definition gatewayapi.DashboardWidgetDefinition
	err = json.Unmarshal(widget.Definition, &definition)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("decode stored widget definition: %w", err)))
		return
	}
	err = validateDashboardRecords(definition, req.Records, receivedAt)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.NewFieldError(
			http.StatusUnprocessableEntity,
			"invalid_dashboard_data",
			"dashboard data does not match the widget definition",
			err,
			"records",
			err.Error(),
		))
		return
	}

	replay, replayErr := queries.DashboardGetPublishReplay(r.Context(), dashboarddb.DashboardGetPublishReplayParams{
		TenantNamespace: auth.tenantNamespace,
		AgentName:       agentName,
		IdempotencyKey:  params.IdempotencyKey,
	})
	if replayErr == nil {
		if !bytes.Equal(replay.RequestHash, hash[:]) {
			apiutil.WriteError(w, r, apiutil.NewFieldError(
				http.StatusConflict,
				"idempotency_conflict",
				"idempotency key was already used with different data",
				errBadRequest,
				"Idempotency-Key",
				"must be unique for a different request body",
			))
			return
		}
		apiutil.WriteJSON(w, http.StatusOK, gatewayapi.PublishDashboardDataResponse{
			AcceptedRecords: replay.AcceptedRecords,
			ReceivedAt:      replay.ReceivedAt,
			Replayed:        true,
		})
		return
	}
	if !errors.Is(replayErr, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, mapDashboardStoreError("read publish idempotency", replayErr))
		return
	}

	stored := make([]dashboardStoredRecord, len(req.Records))
	var acceptedBytes int64
	for i, record := range req.Records {
		var recordedAt *time.Time
		if record.RecordedAt != nil {
			at := record.RecordedAt.UTC()
			recordedAt = &at
			record.RecordedAt = nil
		}
		raw, err := json.Marshal(record)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("encode record %d: %w", i, err)))
			return
		}
		stored[i] = dashboardStoredRecord{
			RecordedAt: recordedAt,
			Payload:    record,
			ByteSize:   len(raw),
		}
		acceptedBytes += int64(len(raw))
	}
	storedJSON, err := json.Marshal(stored)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("encode dashboard records: %w", err)))
		return
	}

	minute := receivedAt.Truncate(time.Minute)
	_, err = queries.DashboardReservePublishWindow(r.Context(), dashboarddb.DashboardReservePublishWindowParams{
		TenantNamespace: auth.tenantNamespace,
		AgentName:       agentName,
		WindowKind:      "minute",
		WindowStart:     minute,
		Calls:           1,
		Records:         0,
		Bytes:           0,
		MaxCalls:        int64(quota.Publish.RequestsPerMinutePerAgent),
		MaxRecords:      math.MaxInt64,
		MaxBytes:        math.MaxInt64,
	})
	if err != nil {
		writeDashboardQuotaError(w, r, &dashboardQuotaLimitError{
			field:      "spec.dashboardQuota.publish.requestsPerMinutePerAgent",
			message:    "publish rate limit reached. Retry after the current minute",
			attempted:  1,
			limit:      int64(quota.Publish.RequestsPerMinutePerAgent),
			retryAfter: time.Until(minute.Add(time.Minute)),
			cause:      err,
		})
		return
	}
	temporalRecords := int64(0)
	if definition.Mode == gatewayapi.Temporal {
		temporalRecords = int64(len(req.Records))
	}
	day := receivedAt.Truncate(24 * time.Hour)
	_, err = queries.DashboardReservePublishWindow(r.Context(), dashboarddb.DashboardReservePublishWindowParams{
		TenantNamespace: auth.tenantNamespace,
		AgentName:       agentName,
		WindowKind:      "day",
		WindowStart:     day,
		Calls:           0,
		Records:         0,
		Bytes:           acceptedBytes,
		MaxCalls:        math.MaxInt64,
		MaxRecords:      math.MaxInt64,
		MaxBytes:        quota.Publish.AcceptedBytesPerDay.Value(),
	})
	if err != nil {
		writeDashboardQuotaError(w, r, &dashboardQuotaLimitError{
			field:      "spec.dashboardQuota.publish.acceptedBytesPerDay",
			message:    "daily accepted-byte quota reached. Retry on the next UTC day",
			attempted:  acceptedBytes,
			limit:      quota.Publish.AcceptedBytesPerDay.Value(),
			retryAfter: time.Until(day.Add(24 * time.Hour)),
			cause:      err,
		})
		return
	}
	_, err = queries.DashboardReservePublishWindow(r.Context(), dashboarddb.DashboardReservePublishWindowParams{
		TenantNamespace: auth.tenantNamespace,
		AgentName:       agentName,
		WindowKind:      "day",
		WindowStart:     day,
		Calls:           0,
		Records:         temporalRecords,
		Bytes:           0,
		MaxCalls:        math.MaxInt64,
		MaxRecords:      quota.Publish.TemporalRecordsPerDay,
		MaxBytes:        math.MaxInt64,
	})
	if err != nil {
		writeDashboardQuotaError(w, r, &dashboardQuotaLimitError{
			field:      "spec.dashboardQuota.publish.temporalRecordsPerDay",
			message:    "daily temporal-record quota reached. Retry on the next UTC day",
			attempted:  temporalRecords,
			limit:      quota.Publish.TemporalRecordsPerDay,
			retryAfter: time.Until(day.Add(24 * time.Hour)),
			cause:      err,
		})
		return
	}

	switch definition.Mode {
	case gatewayapi.Temporal:
		_, err = queries.DashboardReserveTemporalUsage(r.Context(), dashboarddb.DashboardReserveTemporalUsageParams{
			TenantNamespace: auth.tenantNamespace,
			Records:         int64(len(req.Records)),
			Bytes:           acceptedBytes,
			MaxRecords:      quota.Publish.RetainedTemporalRecords,
		})
		if err != nil {
			writeDashboardQuotaError(w, r, &dashboardQuotaLimitError{
				field:     "spec.dashboardQuota.publish.retainedTemporalRecords",
				message:   "retained temporal-record quota reached. Wait for retention cleanup or delete a dashboard",
				attempted: int64(len(req.Records)),
				limit:     quota.Publish.RetainedTemporalRecords,
				cause:     err,
			})
			return
		}
		inserted, err := queries.DashboardInsertTemporalRecords(r.Context(), dashboarddb.DashboardInsertTemporalRecordsParams{
			TenantNamespace: auth.tenantNamespace,
			WidgetRevision:  widget.Revision,
			Records:         storedJSON,
		})
		if err == nil && inserted != int64(len(stored)) {
			err = fmt.Errorf("inserted %d of %d records", inserted, len(stored))
		}
		if err != nil {
			apiutil.WriteError(w, r, mapDashboardStoreError("append dashboard data", err))
			return
		}
	case gatewayapi.Latest:
		oldBytes, err := queries.DashboardLatestBytes(r.Context(), dashboarddb.DashboardLatestBytesParams{
			TenantNamespace: auth.tenantNamespace,
			WidgetRevision:  widget.Revision,
		})
		if err != nil {
			apiutil.WriteError(w, r, mapDashboardStoreError("read latest dashboard usage", err))
			return
		}
		_, err = queries.DashboardReserveLatestUsage(r.Context(), dashboarddb.DashboardReserveLatestUsageParams{
			TenantNamespace: auth.tenantNamespace,
			AgentName:       agentName,
			DeltaBytes:      acceptedBytes - oldBytes,
			MaxBytes:        quota.Publish.LatestBytesPerAgent.Value(),
		})
		if err != nil {
			writeDashboardQuotaError(w, r, &dashboardQuotaLimitError{
				field:     "spec.dashboardQuota.publish.latestBytesPerAgent",
				message:   "latest dashboard data exceeds the Agent byte quota. Publish fewer or smaller records",
				attempted: acceptedBytes,
				limit:     quota.Publish.LatestBytesPerAgent.Value(),
				cause:     err,
			})
			return
		}
		err = queries.DashboardReplaceLatestRecords(r.Context(), dashboarddb.DashboardReplaceLatestRecordsParams{
			TenantNamespace: auth.tenantNamespace,
			WidgetRevision:  widget.Revision,
			ReceivedAt:      receivedAt,
			Records:         storedJSON,
		})
		if err != nil {
			apiutil.WriteError(w, r, mapDashboardStoreError("replace latest dashboard data", err))
			return
		}
	}

	err = queries.DashboardSavePublishReplay(r.Context(), dashboarddb.DashboardSavePublishReplayParams{
		TenantNamespace: auth.tenantNamespace,
		AgentName:       agentName,
		IdempotencyKey:  params.IdempotencyKey,
		RequestHash:     hash[:],
		ReceivedAt:      receivedAt,
		AcceptedRecords: int32(len(req.Records)),
	})
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("save publish idempotency", err))
		return
	}
	err = tx.Commit(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("commit dashboard publish", err))
		return
	}
	apiErr = s.dashboardDelivery(r.Context(), auth, agentName, dashboardName, widget.DashboardID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.PublishDashboardDataResponse{
		AcceptedRecords: int32(len(req.Records)),
		ReceivedAt:      receivedAt,
		Replayed:        false,
	})
}

func writeDashboardQuotaError(w http.ResponseWriter, r *http.Request, limit *dashboardQuotaLimitError) {
	if !errors.Is(limit, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, mapDashboardStoreError("reserve dashboard quota", limit))
		return
	}
	if limit.retryAfter > 0 {
		seconds := max(int64(limit.retryAfter.Round(time.Second)/time.Second), 1)
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
	}
	apiutil.WriteError(w, r, apiutil.NewFieldError(
		http.StatusTooManyRequests,
		"dashboard_quota_exceeded",
		limit.message,
		limit,
		limit.field,
		fmt.Sprintf("this request adds %d. The configured maximum is %d", limit.attempted, limit.limit),
	))
}

func writeDashboardQueryReservationError(w http.ResponseWriter, r *http.Request, err error) {
	if limit, ok := errors.AsType[*dashboardQuotaLimitError](err); ok {
		writeDashboardQuotaError(w, r, limit)
		return
	}
	apiutil.WriteError(w, r, mapDashboardStoreError("reserve dashboard query", err))
}

func mapDashboardStoreError(action string, err error) *apiutil.APIError {
	if errors.Is(err, pgx.ErrNoRows) {
		return apiutil.NotFound("dashboard resource not found", err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return apiutil.NewError(http.StatusGatewayTimeout, "dashboard_query_timeout", "dashboard query timed out", err)
	}
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == "57014" {
		return apiutil.NewError(http.StatusGatewayTimeout, "dashboard_query_timeout", "dashboard query timed out", err)
	}
	return mapGatewayStoreError(action, err)
}

func (s *Service) sweepDashboards(ctx context.Context, _ *river.Job[dashboardRetentionArgs]) error {
	const batchSize = 1000
	now := time.Now()
	deadline := now.Add(5 * time.Second)
	q := s.db.dashboards
	expired := dashboarddb.DashboardDeleteExpiredParams{
		Cutoff:    now.Add(-dashboardRetention),
		BatchSize: batchSize,
	}
	windows := dashboarddb.DashboardDeleteExpiredWindowsParams{
		Cutoff:    now.Add(-48 * time.Hour),
		BatchSize: batchSize,
	}

	// Finish the current round when the budget expires. The next scheduled sweep resumes the backlog.
	moreKeys, moreWindows, moreRecords := true, true, true
	var deletedRecords, deletedBytes int64
	var keysErr, windowsErr, recordsErr error
	for moreKeys || moreWindows || moreRecords {
		if ctx.Err() != nil || time.Now().After(deadline) {
			break
		}
		if moreKeys {
			n, err := q.DashboardDeleteExpiredAccounting(ctx, dashboarddb.DashboardDeleteExpiredAccountingParams(expired))
			moreKeys = err == nil && n == batchSize
			if err != nil {
				keysErr = fmt.Errorf("delete expired dashboard idempotency records: %w", err)
			}
		}
		if moreWindows && ctx.Err() == nil {
			n, err := q.DashboardDeleteExpiredWindows(ctx, windows)
			moreWindows = err == nil && n == batchSize
			if err != nil {
				windowsErr = fmt.Errorf("delete expired dashboard quota windows: %w", err)
			}
		}
		if moreRecords && ctx.Err() == nil {
			var removed dashboarddb.DashboardDeleteExpiredRow
			err := pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
				// SKIP LOCKED protects records, but accounting can still wait on a tenant's usage row.
				if err := gatewaydb.New(tx).GatewaySetPurgeLockTimeout(ctx); err != nil {
					return err
				}
				var err error
				removed, err = dashboarddb.New(tx).DashboardDeleteExpired(ctx, expired)
				return err
			})
			moreRecords = err == nil && removed.DeletedRecords == batchSize
			if err != nil {
				recordsErr = fmt.Errorf("delete expired dashboard records: %w", err)
				continue
			}
			deletedRecords += removed.DeletedRecords
			deletedBytes += removed.DeletedBytes
		}
	}
	if deletedRecords > 0 {
		slog.InfoContext(ctx, "deleted expired dashboard records", "records", deletedRecords, "bytes", deletedBytes)
	}
	return errors.Join(keysErr, windowsErr, recordsErr, ctx.Err())
}

// QueryDashboard reads chart data for a dashboard over one time range.
func (s *Service) QueryDashboard(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, dashboardName gatewayapi.DashboardNamePath, params gatewayapi.QueryDashboardParams) {
	auth, quota, apiErr := dashboardRequestState(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.QueryDashboardRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if !req.To.After(req.From) || req.To.Sub(req.From) > dashboardRetention {
		apiutil.WriteError(w, r, apiutil.NewFieldError(
			http.StatusUnprocessableEntity,
			"invalid_time_range",
			"dashboard time range is invalid",
			errBadRequest,
			"to",
			"must be after from and no more than 30 days later",
		))
		return
	}
	maxPoints := int32(240)
	if req.MaxPoints != nil {
		maxPoints = *req.MaxPoints
	}
	if maxPoints < 1 || maxPoints > quota.Query.PointsPerSeries {
		apiutil.WriteError(w, r, apiutil.NewFieldError(
			http.StatusUnprocessableEntity,
			"invalid_max_points",
			"max_points is outside the configured limit",
			errBadRequest,
			"max_points",
			fmt.Sprintf("must be between 1 and %d", quota.Query.PointsPerSeries),
		))
		return
	}

	stored, err := s.db.dashboards.DashboardGet(r.Context(), dashboarddb.DashboardGetParams{
		TenantNamespace: auth.tenantNamespace,
		WorkspaceID:     auth.workspaceID,
		AgentName:       agentName,
		Name:            dashboardName,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("get dashboard", err))
		return
	}
	if params.Revision != nil && *params.Revision != stored.ID {
		apiutil.WriteError(w, r, staleDashboard())
		return
	}
	allWidgets, err := s.db.dashboards.DashboardListWidgets(r.Context(), dashboarddb.DashboardListWidgetsParams{
		TenantNamespace: auth.tenantNamespace,
		DashboardID:     stored.ID,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("list dashboard widgets", err))
		return
	}
	widgets := allWidgets
	if req.Widgets != nil {
		wanted := *req.Widgets
		widgets = slices.DeleteFunc(slices.Clone(allWidgets), func(widget dashboarddb.DashboardWidget) bool {
			return !slices.Contains(wanted, widget.Name)
		})
		if len(widgets) != len(wanted) {
			apiutil.WriteError(w, r, apiutil.NewFieldError(
				http.StatusNotFound,
				"widget_not_found",
				"one or more requested widgets do not exist",
				errBadRequest,
				"widgets",
				"must contain only widget names from this dashboard",
			))
			return
		}
	}

	lease, err := s.reserveDashboardQuery(r.Context(), auth, quota)
	if err != nil {
		writeDashboardQueryReservationError(w, r, err)
		return
	}
	defer s.releaseDashboardQuery(r.Context(), auth.tenantNamespace, lease)

	ctx, cancel := context.WithTimeout(r.Context(), quota.Query.Timeout.Duration)
	defer cancel()
	tx, err := s.db.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead})
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("begin dashboard query", err))
		return
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	queries := dashboarddb.New(tx)
	_, err = queries.DashboardSetStatementTimeout(ctx, fmt.Sprintf("%dms", quota.Query.Timeout.Milliseconds()))
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("set dashboard query timeout", err))
		return
	}

	results, returnedCells, queryErr := queryDashboardWidgets(ctx, queries, auth, widgets, req, maxPoints)
	if queryErr != nil {
		apiutil.WriteError(w, r, queryErr)
		return
	}
	err = tx.Commit(ctx)
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("commit dashboard query", err))
		return
	}
	response := gatewayapi.QueryDashboardResponse{From: req.From, To: req.To, Widgets: results}
	apiErr = s.dashboardDelivery(r.Context(), auth, agentName, dashboardName, stored.ID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.writeDashboardResponse(w, r, auth, quota, response, returnedCells)
}

func (s *Service) writeDashboardResponse(w http.ResponseWriter, r *http.Request, auth requestAuth, quota agentzv1alpha1.DashboardQuota, response any, returnedCells int64) {
	byteMessage := "query response exceeds the byte limit. Request fewer widgets or points"
	cellMessage := "query returned too many cells. Request fewer widgets or points"
	field := "max_points"
	if _, table := response.(gatewayapi.DashboardTablePage); table {
		byteMessage = "table response exceeds the byte limit. Narrow the selected time range"
		cellMessage = "table page returned too many cells. Narrow the selected time range"
		field = "page_token"
	}
	raw, err := json.Marshal(response)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("encode dashboard query: %w", err)))
		return
	}
	if int64(len(raw)) > quota.Query.ResponseBytes.Value() {
		detail := fmt.Sprintf("response is %d bytes. The configured maximum is %d", len(raw), quota.Query.ResponseBytes.Value())
		apiutil.WriteError(w, r, apiutil.NewFieldError(
			http.StatusTooManyRequests,
			"dashboard_response_limit_exceeded",
			byteMessage,
			errBadRequest,
			"spec.dashboardQuota.query.responseBytes",
			detail,
		))
		return
	}
	if returnedCells > int64(quota.Query.CellsPerRequest) {
		apiutil.WriteError(w, r, apiutil.NewFieldError(
			http.StatusTooManyRequests,
			"dashboard_query_limit_exceeded",
			cellMessage,
			errBadRequest,
			field,
			fmt.Sprintf("returned %d cells. The configured maximum is %d", returnedCells, quota.Query.CellsPerRequest),
		))
		return
	}
	cellLimit := s.reserveDashboardCells(r.Context(), auth, quota, returnedCells)
	if cellLimit != nil {
		writeDashboardQuotaError(w, r, cellLimit)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

// ListDashboardTableRows returns one page of validated table rows.
func (s *Service) ListDashboardTableRows(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, dashboardName gatewayapi.DashboardNamePath, widgetName gatewayapi.DashboardWidgetNamePath, params gatewayapi.ListDashboardTableRowsParams) {
	auth, quota, apiErr := dashboardRequestState(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	widget, err := s.db.dashboards.DashboardGetWidget(r.Context(), dashboarddb.DashboardGetWidgetParams{
		TenantNamespace: auth.tenantNamespace,
		WorkspaceID:     auth.workspaceID,
		AgentName:       agentName,
		DashboardName:   dashboardName,
		WidgetName:      widgetName,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("get dashboard table", err))
		return
	}
	var definition gatewayapi.DashboardWidgetDefinition
	err = json.Unmarshal(widget.Definition, &definition)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("decode table definition: %w", err)))
		return
	}
	if params.Revision != nil && *params.Revision != widget.DashboardID {
		apiutil.WriteError(w, r, staleDashboard())
		return
	}
	if definition.Kind != gatewayapi.Table {
		apiutil.WriteError(w, r, apiutil.NewFieldError(
			http.StatusUnprocessableEntity,
			"invalid_widget_kind",
			"row pagination is only available for table widgets",
			errBadRequest,
			"widget_name",
			"must identify a table widget",
		))
		return
	}

	from := time.Now().UTC().Add(-24 * time.Hour)
	to := time.Now().UTC()
	if params.EventTimeAfter != nil {
		from = *params.EventTimeAfter
	}
	if params.EventTimeBefore != nil {
		to = *params.EventTimeBefore
	}
	if !to.After(from) || to.Sub(from) > dashboardRetention {
		apiutil.WriteError(w, r, apiutil.NewFieldError(
			http.StatusUnprocessableEntity,
			"invalid_time_range",
			"dashboard table time range is invalid",
			errBadRequest,
			"event_time_before",
			"must be after event_time_after and no more than 30 days later",
		))
		return
	}
	offset, apiErr := decodeOffsetPageToken(params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if offset > math.MaxInt32-dashboardPageSize {
		apiutil.WriteError(w, r, invalidPageToken(errBadRequest))
		return
	}
	var sortIndices [3]pgtype.Int4
	var sortAscending [3]bool
	var sortDatetime [3]bool
	if params.Sort != nil {
		if len(*params.Sort) > len(sortIndices) {
			apiutil.WriteError(w, r, apiutil.NewFieldError(
				http.StatusUnprocessableEntity,
				"invalid_sort",
				"at most three sort columns are allowed",
				errBadRequest,
				"sort",
				"must contain at most three entries",
			))
			return
		}
		for i, item := range *params.Sort {
			name, direction, found := strings.Cut(item, ":")
			if !found || (direction != "asc" && direction != "desc") {
				apiutil.WriteError(w, r, apiutil.NewFieldError(
					http.StatusUnprocessableEntity,
					"invalid_sort",
					"sort entry is invalid",
					errBadRequest,
					fmt.Sprintf("sort[%d]", i),
					"must use column:asc or column:desc",
				))
				return
			}
			column := slices.IndexFunc(definition.Columns, func(column gatewayapi.DashboardTableColumn) bool {
				return column.Name == name && column.Sortable
			})
			if column < 0 {
				apiutil.WriteError(w, r, apiutil.NewFieldError(
					http.StatusUnprocessableEntity,
					"invalid_sort",
					"sort column is not available",
					errBadRequest,
					fmt.Sprintf("sort[%d]", i),
					fmt.Sprintf("column %q does not exist or is not sortable", name),
				))
				return
			}
			sortIndices[i] = pgtype.Int4{Int32: int32(column), Valid: true}
			sortAscending[i] = direction == "asc"
			sortDatetime[i] = definition.Columns[column].Type ==
				gatewayapi.DashboardTableColumnTypeDatetime
		}
	}
	lease, err := s.reserveDashboardQuery(r.Context(), auth, quota)
	if err != nil {
		writeDashboardQueryReservationError(w, r, err)
		return
	}
	defer s.releaseDashboardQuery(r.Context(), auth.tenantNamespace, lease)

	ctx, cancel := context.WithTimeout(r.Context(), quota.Query.Timeout.Duration)
	defer cancel()
	invalid, err := s.db.dashboards.DashboardCountInvalidRecords(ctx, dashboarddb.DashboardCountInvalidRecordsParams{
		TenantNamespace: auth.tenantNamespace,
		WidgetRevisions: []uuid.UUID{widget.Revision},
		FromTime:        from,
		ToTime:          to,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("validate dashboard table", err))
		return
	}
	if len(invalid) > 0 {
		apiutil.WriteJSON(w, http.StatusOK, gatewayapi.DashboardTablePage{
			Status:        gatewayapi.InvalidData,
			Rows:          []gatewayapi.DashboardTableRow{},
			NextPageToken: "",
			Error:         dashboardDataError(invalid[0].InvalidCount),
		})
		return
	}
	rows, err := s.db.dashboards.DashboardTableRows(ctx, dashboarddb.DashboardTableRowsParams{
		Sort0Ascending:  sortAscending[0],
		Sort0Datetime:   sortDatetime[0],
		Sort0Index:      sortIndices[0],
		Sort1Ascending:  sortAscending[1],
		Sort1Datetime:   sortDatetime[1],
		Sort1Index:      sortIndices[1],
		Sort2Ascending:  sortAscending[2],
		Sort2Datetime:   sortDatetime[2],
		Sort2Index:      sortIndices[2],
		PageOffset:      int32(offset),
		PageSize:        dashboardPageSize + 1,
		TenantNamespace: auth.tenantNamespace,
		WidgetRevision:  widget.Revision,
		FromTime:        from,
		ToTime:          to,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapDashboardStoreError("query dashboard table", err))
		return
	}
	next := ""
	if len(rows) > dashboardPageSize {
		next = encodeOffsetToken(offset + dashboardPageSize)
		rows = rows[:dashboardPageSize]
	}
	result := make([]gatewayapi.DashboardTableRow, len(rows))
	for i, row := range rows {
		var record gatewayapi.DashboardDataRecord
		err = json.Unmarshal(row.Payload, &record)
		if err != nil || record.Cells == nil {
			apiutil.WriteJSON(w, http.StatusOK, gatewayapi.DashboardTablePage{
				Status:        gatewayapi.InvalidData,
				Rows:          []gatewayapi.DashboardTableRow{},
				NextPageToken: "",
				Error:         dashboardDataError(1),
			})
			return
		}
		result[i] = gatewayapi.DashboardTableRow{At: row.At, Cells: *record.Cells}
	}
	status := gatewayapi.Ok
	if len(result) == 0 {
		status = gatewayapi.Empty
	}
	response := gatewayapi.DashboardTablePage{
		Status:        status,
		Rows:          result,
		NextPageToken: next,
	}
	apiErr = s.dashboardDelivery(r.Context(), auth, agentName, dashboardName, widget.DashboardID)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.writeDashboardResponse(w, r, auth, quota, response, int64(len(result)*len(definition.Columns)))
}

func (s *Service) reserveDashboardQuery(ctx context.Context, auth requestAuth, quota agentzv1alpha1.DashboardQuota) (uuid.UUID, error) {
	tx, err := s.db.pool.Begin(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	defer tx.Rollback(ctx)
	queries := dashboarddb.New(tx)
	now := time.Now().UTC()
	subject := auth.actorID
	if strings.TrimSpace(subject) == "" {
		subject = auth.apiKeyID
	}
	_, err = queries.DashboardReserveQueryWindow(ctx, dashboarddb.DashboardReserveQueryWindowParams{
		TenantNamespace: auth.tenantNamespace,
		SubjectID:       subject,
		WindowKind:      "minute",
		WindowStart:     now.Truncate(time.Minute),
		Calls:           1,
		Cells:           0,
		MaxCalls:        int64(quota.Query.RequestsPerMinutePerUser),
		MaxCells:        math.MaxInt64,
	})
	if err != nil {
		return uuid.Nil, &dashboardQuotaLimitError{
			field:      "spec.dashboardQuota.query.requestsPerMinutePerUser",
			message:    "dashboard query rate limit reached. Retry after the current minute",
			attempted:  1,
			limit:      int64(quota.Query.RequestsPerMinutePerUser),
			retryAfter: time.Until(now.Truncate(time.Minute).Add(time.Minute)),
			cause:      err,
		}
	}
	// Take the lock before the count so its snapshot includes the previous holder's commit.
	if err := queries.DashboardLockQueryLeases(ctx, auth.tenantNamespace); err != nil {
		return uuid.Nil, err
	}
	token := uuid.New()
	_, err = queries.DashboardAcquireQueryLease(ctx, dashboarddb.DashboardAcquireQueryLeaseParams{
		TenantNamespace: auth.tenantNamespace,
		Token:           token,
		LifetimeSeconds: (quota.Query.Timeout.Duration + 5*time.Second).Seconds(),
		MaxConcurrent:   quota.Query.ConcurrentRequests,
	})
	if err != nil {
		return uuid.Nil, &dashboardQuotaLimitError{
			field:     "spec.dashboardQuota.query.concurrentRequests",
			message:   "dashboard query concurrency limit reached. Retry when another query finishes",
			attempted: 1,
			limit:     int64(quota.Query.ConcurrentRequests),
			cause:     err,
		}
	}
	err = tx.Commit(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	return token, nil
}

func (s *Service) reserveDashboardCells(ctx context.Context, auth requestAuth, quota agentzv1alpha1.DashboardQuota, cells int64) *dashboardQuotaLimitError {
	if cells == 0 {
		return nil
	}
	now := time.Now().UTC()
	_, err := s.db.dashboards.DashboardReserveQueryWindow(ctx, dashboarddb.DashboardReserveQueryWindowParams{
		TenantNamespace: auth.tenantNamespace,
		SubjectID:       "*",
		WindowKind:      "hour",
		WindowStart:     now.Truncate(time.Hour),
		Calls:           0,
		Cells:           cells,
		MaxCalls:        math.MaxInt64,
		MaxCells:        quota.Query.ReturnedCellsPerHour,
	})
	if err == nil {
		return nil
	}
	return &dashboardQuotaLimitError{
		field:      "spec.dashboardQuota.query.returnedCellsPerHour",
		message:    "hourly returned-cell quota reached. Retry after the current hour",
		attempted:  cells,
		limit:      quota.Query.ReturnedCellsPerHour,
		retryAfter: time.Until(now.Truncate(time.Hour).Add(time.Hour)),
		cause:      err,
	}
}

func (s *Service) releaseDashboardQuery(ctx context.Context, namespace string, token uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, _ = s.db.dashboards.DashboardReleaseQueryLease(ctx, dashboarddb.DashboardReleaseQueryLeaseParams{
		Token:           token,
		TenantNamespace: namespace,
	})
}

func dashboardDataError(count int64) *gatewayapi.DashboardWidgetError {
	return &gatewayapi.DashboardWidgetError{
		Code:               "invalid_data",
		Message:            "Stored data does not match this widget definition.",
		IssuePaths:         []string{"records"},
		InvalidRecordCount: count,
		Remediation: "Return to the agent chat and ask the agent to delete and " +
			"recreate this dashboard, then publish corrected data.",
	}
}

func dashboardBucketSeconds(period time.Duration, maxPoints int32) int32 {
	required := int64(math.Ceil(period.Seconds() / float64(maxPoints)))
	intervals := [...]int64{1, 5, 10, 30, 60, 300, 900, 1800, 3600, 10800, 21600, 43200, 86400}
	for _, interval := range intervals {
		if required <= interval {
			return int32(interval)
		}
	}
	return 86400
}

func dashboardRequestState(ctx context.Context) (requestAuth, agentzv1alpha1.DashboardQuota, *apiutil.APIError) {
	auth, ok := requestAuthState(ctx)
	if !ok || auth.tenantNamespace == "" || auth.workspaceID == "" {
		return requestAuth{}, agentzv1alpha1.DashboardQuota{}, apiutil.Unauthorized("missing dashboard request scope", errBadRequest)
	}
	tenant, err := tenantObject(ctx)
	if err != nil {
		return requestAuth{}, agentzv1alpha1.DashboardQuota{}, apiutil.RequestFailed(fmt.Errorf("dashboard quota is unavailable: %w", err))
	}
	if tenant.Spec.DashboardQuota == nil {
		return requestAuth{}, agentzv1alpha1.DashboardQuota{}, apiutil.RequestFailed(errors.New("tenant dashboard quota is not configured"))
	}
	auth.organizationID = tenant.Spec.OrganizationID
	return auth, *tenant.Spec.DashboardQuota, nil
}

func validateDashboard(req gatewayapi.CreateDashboardRequest, maxWidgets int32) error {
	if len(validation.IsDNS1123Label(req.Name)) != 0 {
		return errors.New("name must be a DNS label")
	}
	titleLength := utf8.RuneCountInString(req.Title)
	if titleLength < 1 || titleLength > 80 {
		return errors.New("title must contain 1-80 characters")
	}
	if len(req.Widgets) == 0 || len(req.Widgets) > int(maxWidgets) {
		return fmt.Errorf("dashboard must contain between 1 and %d widgets", maxWidgets)
	}
	names := make([]string, 0, len(req.Widgets))
	for i, widget := range req.Widgets {
		if slices.Contains(names, widget.Name) {
			return fmt.Errorf("widgets[%d].name %q is duplicated", i, widget.Name)
		}
		names = append(names, widget.Name)
		err := validateDashboardWidget(widget)
		if err != nil {
			return fmt.Errorf("widgets[%d]: %w", i, err)
		}
	}
	return nil
}

func validateDashboardWidget(widget gatewayapi.DashboardWidgetDefinition) error {
	if widget.Series == nil || widget.Columns == nil || widget.Thresholds == nil {
		return errors.New("series, columns, and thresholds must be arrays")
	}
	if len(validation.IsDNS1123Label(widget.Name)) != 0 {
		return errors.New("name must be a DNS label")
	}
	titleLength := utf8.RuneCountInString(widget.Title)
	if titleLength < 1 || titleLength > 80 {
		return errors.New("title must contain 1-80 characters")
	}
	switch widget.Width {
	case gatewayapi.Full, gatewayapi.Half, gatewayapi.Third:
	default:
		return fmt.Errorf("unsupported widget width %q", widget.Width)
	}
	switch widget.Mode {
	case gatewayapi.Temporal, gatewayapi.Latest:
	default:
		return fmt.Errorf("unsupported widget mode %q", widget.Mode)
	}
	seriesNames := make([]string, 0, len(widget.Series))
	for i, series := range widget.Series {
		if len(validation.IsDNS1123Label(series.Name)) != 0 {
			return fmt.Errorf("series[%d].name must be a DNS label", i)
		}
		if slices.Contains(seriesNames, series.Name) {
			return fmt.Errorf("series[%d].name %q is duplicated", i, series.Name)
		}
		seriesNames = append(seriesNames, series.Name)
		labelLength := utf8.RuneCountInString(series.Label)
		if labelLength < 1 || labelLength > 80 {
			return fmt.Errorf("series[%d].label must contain 1-80 characters", i)
		}
		switch series.Aggregation {
		case gatewayapi.Sum, gatewayapi.Average, gatewayapi.Minimum,
			gatewayapi.Maximum, gatewayapi.Last, gatewayapi.Count:
		default:
			return fmt.Errorf("series[%d] has unsupported aggregation %q", i, series.Aggregation)
		}
	}
	columnNames := make([]string, 0, len(widget.Columns))
	for i, column := range widget.Columns {
		if len(validation.IsDNS1123Label(column.Name)) != 0 {
			return fmt.Errorf("columns[%d].name must be a DNS label", i)
		}
		if slices.Contains(columnNames, column.Name) {
			return fmt.Errorf("columns[%d].name %q is duplicated", i, column.Name)
		}
		columnNames = append(columnNames, column.Name)
		labelLength := utf8.RuneCountInString(column.Label)
		if labelLength < 1 || labelLength > 80 {
			return fmt.Errorf("columns[%d].label must contain 1-80 characters", i)
		}
		switch column.Type {
		case gatewayapi.DashboardTableColumnTypeText,
			gatewayapi.DashboardTableColumnTypeNumber,
			gatewayapi.DashboardTableColumnTypeBoolean,
			gatewayapi.DashboardTableColumnTypeDatetime:
		default:
			return fmt.Errorf("columns[%d] has unsupported type %q", i, column.Type)
		}
	}
	seriesCount := len(widget.Series)
	columnCount := len(widget.Columns)
	switch widget.Kind {
	case gatewayapi.Line, gatewayapi.Area, gatewayapi.Step:
		if widget.Mode != gatewayapi.Temporal || seriesCount == 0 || seriesCount > 5 || columnCount != 0 {
			return errors.New("time charts require temporal mode, 1-5 series, and no columns")
		}
	case gatewayapi.Pie:
		if widget.Mode != gatewayapi.Latest || seriesCount != 1 || columnCount != 0 {
			return errors.New("pie charts require latest mode, one series, and no columns")
		}
	case gatewayapi.Funnel, gatewayapi.HorizontalFunnel:
		if widget.Mode != gatewayapi.Latest || seriesCount != 1 || columnCount != 0 {
			return errors.New("funnel charts require latest mode, one series, and no columns")
		}
	case gatewayapi.Sankey:
		if widget.Mode != gatewayapi.Latest || seriesCount != 1 || columnCount != 0 {
			return errors.New("sankey charts require latest mode, one series, and no columns")
		}
	case gatewayapi.Gauge:
		hasRange := widget.Minimum != nil && widget.Maximum != nil
		validRange := hasRange && *widget.Minimum < *widget.Maximum
		singleSeries := widget.Mode == gatewayapi.Latest && seriesCount == 1 && columnCount == 0
		if !singleSeries || !validRange {
			return errors.New("gauges require latest mode, one series, no columns, and an increasing range")
		}
		previous := *widget.Minimum
		for i, threshold := range widget.Thresholds {
			inRange := threshold.Value >= *widget.Minimum &&
				threshold.Value <= *widget.Maximum
			increasing := i == 0 || threshold.Value > previous
			if !inRange || !increasing {
				return fmt.Errorf("thresholds[%d].value must increase within the gauge range", i)
			}
			previous = threshold.Value
			switch threshold.Tone {
			case gatewayapi.DashboardGaugeThresholdToneNeutral,
				gatewayapi.DashboardGaugeThresholdToneWarning,
				gatewayapi.DashboardGaugeThresholdToneCritical:
			default:
				return fmt.Errorf("thresholds[%d] has unsupported tone %q", i, threshold.Tone)
			}
		}
	case gatewayapi.Bar, gatewayapi.HorizontalGroupedBar:
		if seriesCount == 0 || seriesCount > 5 || columnCount != 0 {
			return errors.New("bar charts require 1-5 series and no columns")
		}
	case gatewayapi.Scatter:
		if widget.Axes == nil || seriesCount == 0 || seriesCount > 5 || columnCount != 0 {
			return errors.New("scatter plots require axes, 1-5 series, and no columns")
		}
		if err := validateDashboardAxis("x", widget.Axes.X); err != nil {
			return err
		}
		if err := validateDashboardAxis("y", widget.Axes.Y); err != nil {
			return err
		}
	case gatewayapi.Table:
		if columnCount == 0 || columnCount > 12 || seriesCount != 0 {
			return errors.New("tables require 1-12 columns and no series")
		}
	default:
		return fmt.Errorf("unsupported widget kind %q", widget.Kind)
	}
	hasGaugeFields := widget.Minimum != nil || widget.Maximum != nil ||
		len(widget.Thresholds) != 0
	if widget.Kind != gatewayapi.Gauge && hasGaugeFields {
		return errors.New("only gauges may declare a range or thresholds")
	}
	if widget.Kind != gatewayapi.Scatter && widget.Axes != nil {
		return errors.New("only scatter plots may declare axes")
	}
	return nil
}

func validateDashboardAxis(name string, axis gatewayapi.DashboardScatterAxis) error {
	if n := utf8.RuneCountInString(axis.Label); n < 1 || n > 80 {
		return fmt.Errorf("axes.%s.label must contain 1-80 characters", name)
	}
	if axis.Unit == nil {
		return nil
	}
	if n := utf8.RuneCountInString(*axis.Unit); n < 1 || n > 32 {
		return fmt.Errorf("axes.%s.unit must contain 1-32 characters", name)
	}
	return nil
}

func validateDashboardRecords(widget gatewayapi.DashboardWidgetDefinition, records []gatewayapi.DashboardDataRecord, receivedAt time.Time) error {
	if widget.Kind == gatewayapi.Gauge && len(records) != 1 {
		return errors.New("gauges require exactly one record")
	}
	for i, record := range records {
		err := validateDashboardRecord(widget, record, receivedAt)
		if err != nil {
			return fmt.Errorf("records[%d]: %w", i, err)
		}
	}
	if widget.Kind == gatewayapi.Funnel || widget.Kind == gatewayapi.HorizontalFunnel {
		stages := make(map[string]struct{}, len(records))
		previous := math.Inf(1)
		for i, record := range records {
			_, exists := stages[*record.Category]
			if exists {
				return fmt.Errorf("records[%d]: category is duplicated", i)
			}
			stages[*record.Category] = struct{}{}
			if (*record.Values)[0] > previous {
				return fmt.Errorf("records[%d]: funnel values must not increase", i)
			}
			previous = (*record.Values)[0]
		}
	}
	if widget.Kind != gatewayapi.Sankey {
		return nil
	}

	edges := make(map[string]map[string]struct{}, len(records))
	indegree := make(map[string]int, len(records)+1)
	for i, record := range records {
		targets := edges[*record.Source]
		if targets == nil {
			targets = map[string]struct{}{}
			edges[*record.Source] = targets
		}
		_, exists := targets[*record.Target]
		if exists {
			return fmt.Errorf("records[%d]: source and target pair is duplicated", i)
		}
		targets[*record.Target] = struct{}{}
		indegree[*record.Target]++
		_, exists = indegree[*record.Source]
		if !exists {
			indegree[*record.Source] = 0
		}
	}
	queue := make([]string, 0, len(indegree))
	for node, degree := range indegree {
		if degree == 0 {
			queue = append(queue, node)
		}
	}
	visited := 0
	for next := 0; next < len(queue); next++ {
		node := queue[next]
		visited++
		for target := range edges[node] {
			indegree[target]--
			if indegree[target] == 0 {
				queue = append(queue, target)
			}
		}
	}
	if visited != len(indegree) {
		return errors.New("sankey links must form an acyclic graph")
	}
	return nil
}

func validateDashboardRecord(widget gatewayapi.DashboardWidgetDefinition, record gatewayapi.DashboardDataRecord, receivedAt time.Time) error {
	shape := record
	shape.RecordedAt = nil
	if widget.Mode == gatewayapi.Temporal {
		if record.RecordedAt == nil {
			return errors.New("recorded_at is required for temporal widgets")
		}
		if record.RecordedAt.Before(receivedAt.Add(-dashboardRetention)) {
			return errors.New("recorded_at is outside the retained period")
		}
		if record.RecordedAt.After(receivedAt.Add(dashboardFutureSkew)) {
			return errors.New("recorded_at is too far in the future")
		}
	}
	if widget.Mode == gatewayapi.Latest && record.RecordedAt != nil {
		return errors.New("recorded_at is forbidden for latest widgets")
	}

	valuesMatch := record.Values != nil && len(*record.Values) == len(widget.Series)
	switch widget.Kind {
	case gatewayapi.Line, gatewayapi.Area, gatewayapi.Step, gatewayapi.Gauge:
		if valuesMatch && shape == (gatewayapi.DashboardDataRecord{Values: record.Values}) {
			return nil
		}
		fields := "values only"
		if widget.Mode == gatewayapi.Temporal {
			fields = "recorded_at and values only"
		}
		return fmt.Errorf("expected %s, with one value for each of %d series", fields, len(widget.Series))
	case gatewayapi.Pie, gatewayapi.Bar, gatewayapi.HorizontalGroupedBar, gatewayapi.Funnel, gatewayapi.HorizontalFunnel:
		want := gatewayapi.DashboardDataRecord{Category: record.Category, Values: record.Values}
		if shape != want || record.Category == nil || !valuesMatch {
			fields := "category and values only"
			if widget.Mode == gatewayapi.Temporal {
				fields = "recorded_at, category, and values only"
			}
			return fmt.Errorf("expected %s, with one value for each of %d series", fields, len(widget.Series))
		}
		categoryLength := utf8.RuneCountInString(*record.Category)
		if categoryLength < 1 || categoryLength > 120 {
			return errors.New("category must contain 1-120 characters")
		}
		isFunnel := widget.Kind == gatewayapi.Funnel ||
			widget.Kind == gatewayapi.HorizontalFunnel
		if isFunnel && (*record.Values)[0] < 0 {
			return errors.New("funnel values must not be negative")
		}
		return nil
	case gatewayapi.Sankey:
		flow := gatewayapi.DashboardDataRecord{
			Source: record.Source,
			Target: record.Target,
			Value:  record.Value,
		}
		if shape != flow || record.Source == nil || record.Target == nil || record.Value == nil {
			return errors.New("expected source, target, and value only")
		}
		sourceLength := utf8.RuneCountInString(*record.Source)
		if sourceLength < 1 || sourceLength > 120 {
			return errors.New("source must contain 1-120 characters")
		}
		targetLength := utf8.RuneCountInString(*record.Target)
		if targetLength < 1 || targetLength > 120 {
			return errors.New("target must contain 1-120 characters")
		}
		if *record.Source == *record.Target {
			return errors.New("source and target must differ")
		}
		if *record.Value <= 0 {
			return errors.New("value must be positive")
		}
		return nil
	case gatewayapi.Scatter:
		seriesMatches := record.Series != nil &&
			*record.Series >= 0 &&
			int(*record.Series) < len(widget.Series)
		point := gatewayapi.DashboardDataRecord{
			Series: record.Series,
			X:      record.X,
			Y:      record.Y,
			Label:  record.Label,
		}
		if shape != point || record.X == nil || record.Y == nil || !seriesMatches {
			if widget.Mode == gatewayapi.Temporal {
				return errors.New("expected recorded_at, series, x, y, and optional label only")
			}
			return errors.New("expected series, x, y, and optional label only")
		}
		if record.Label == nil {
			return nil
		}
		labelLength := utf8.RuneCountInString(*record.Label)
		if labelLength < 1 || labelLength > 120 {
			return errors.New("label must contain 1-120 characters")
		}
		return nil
	case gatewayapi.Table:
		cellsMatch := record.Cells != nil && len(*record.Cells) == len(widget.Columns)
		if shape != (gatewayapi.DashboardDataRecord{Cells: record.Cells}) || !cellsMatch {
			fields := "cells only"
			if widget.Mode == gatewayapi.Temporal {
				fields = "recorded_at and cells only"
			}
			return fmt.Errorf("expected %s, with one cell for each of %d columns", fields, len(widget.Columns))
		}
		for i, cell := range *record.Cells {
			if !dashboardCellMatches(widget.Columns[i].Type, cell) {
				return fmt.Errorf("cell %d does not match column type %q", i, widget.Columns[i].Type)
			}
			if cell.Text != nil && utf8.RuneCountInString(*cell.Text) > 1024 {
				return fmt.Errorf("cell %d text contains more than 1024 characters", i)
			}
		}
		return nil
	default:
		return fmt.Errorf("unsupported widget kind %q", widget.Kind)
	}
}

func dashboardCellMatches(columnType gatewayapi.DashboardTableColumnType, cell gatewayapi.DashboardCell) bool {
	if cell == (gatewayapi.DashboardCell{}) {
		return false
	}
	switch columnType {
	case gatewayapi.DashboardTableColumnTypeText:
		return cell == (gatewayapi.DashboardCell{Text: cell.Text})
	case gatewayapi.DashboardTableColumnTypeNumber:
		return cell == (gatewayapi.DashboardCell{Number: cell.Number})
	case gatewayapi.DashboardTableColumnTypeBoolean:
		return cell == (gatewayapi.DashboardCell{Boolean: cell.Boolean})
	case gatewayapi.DashboardTableColumnTypeDatetime:
		return cell == (gatewayapi.DashboardCell{Datetime: cell.Datetime})
	default:
		return false
	}
}

func queryDashboardWidgets(ctx context.Context, queries dashboarddb.Querier, auth requestAuth, widgets []dashboarddb.DashboardWidget, req gatewayapi.QueryDashboardRequest, maxPoints int32) ([]gatewayapi.DashboardWidgetQueryResult, int64, *apiutil.APIError) {
	ns := auth.tenantNamespace
	results := make([]gatewayapi.DashboardWidgetQueryResult, 0, len(widgets))
	byID := make(map[uuid.UUID]*gatewayapi.DashboardWidgetQueryResult, len(widgets))
	revisions := make([]uuid.UUID, 0, len(widgets))
	for _, widget := range widgets {
		kind := gatewayapi.DashboardWidgetKind(widget.Kind)
		if kind == gatewayapi.Table {
			continue
		}
		revisions = append(revisions, widget.Revision)
		results = append(results, gatewayapi.DashboardWidgetQueryResult{
			WidgetName:   widget.Name,
			DataRevision: widget.Revision,
			Kind:         kind,
			Status:       gatewayapi.Empty,
			Points:       []gatewayapi.DashboardTimePoint{},
			Categories:   []gatewayapi.DashboardCategory{},
			Scatter:      []gatewayapi.DashboardScatterPoint{},
			SankeyNodes:  []gatewayapi.DashboardSankeyNode{},
			SankeyLinks:  []gatewayapi.DashboardSankeyLink{},
		})
		byID[widget.Revision] = &results[len(results)-1]
	}
	counts, err := queries.DashboardCountInvalidRecords(ctx, dashboarddb.DashboardCountInvalidRecordsParams{
		TenantNamespace: ns,
		WidgetRevisions: revisions,
		FromTime:        req.From,
		ToTime:          req.To,
	})
	if err != nil {
		return nil, 0, mapDashboardStoreError("validate dashboard records", err)
	}
	for _, count := range counts {
		result := byID[count.Revision]
		result.Status, result.Error = gatewayapi.InvalidData, dashboardDataError(count.InvalidCount)
	}
	var series, categories, scatter, latest []uuid.UUID
	bucket := dashboardBucketSeconds(req.To.Sub(req.From), maxPoints)
	for id, result := range byID {
		if result.Error != nil {
			continue
		}
		switch result.Kind {
		case gatewayapi.Line, gatewayapi.Area, gatewayapi.Step:
			series = append(series, id)
			result.BucketSeconds = new(int64(bucket))
		case gatewayapi.Pie, gatewayapi.Bar, gatewayapi.HorizontalGroupedBar:
			categories = append(categories, id)
		case gatewayapi.Scatter:
			scatter = append(scatter, id)
		case gatewayapi.Sankey, gatewayapi.Gauge, gatewayapi.Funnel, gatewayapi.HorizontalFunnel:
			latest = append(latest, id)
		}
	}
	var cells int64
	if len(series) > 0 {
		rows, err := queries.DashboardBucketTimeSeries(ctx, dashboarddb.DashboardBucketTimeSeriesParams{
			TenantNamespace: ns,
			WidgetRevisions: series,
			FromTime:        req.From,
			ToTime:          req.To,
			BucketSeconds:   bucket,
		})
		if err != nil {
			return nil, 0, mapDashboardStoreError("query time series", err)
		}
		// SQL orders buckets by revision and time. Split one allocation at
		// revision boundaries, capping each widget's slice at its last point.
		points := make([]gatewayapi.DashboardTimePoint, len(rows))
		start := 0
		for i, row := range rows {
			points[i] = gatewayapi.DashboardTimePoint{At: row.Bucket, Values: row.Values}
			cells += int64(len(row.Values) + 1)
			end := i + 1
			if end == len(rows) || rows[end].Revision != row.Revision {
				result := byID[row.Revision]
				result.Status = gatewayapi.Ok
				result.Points = points[start:end:end]
				start = end
			}
		}
	}
	if len(categories) > 0 {
		rows, err := queries.DashboardAggregateCategories(ctx, dashboarddb.DashboardAggregateCategoriesParams{
			TenantNamespace: ns,
			WidgetRevisions: categories,
			FromTime:        req.From,
			ToTime:          req.To,
		})
		if err != nil {
			return nil, 0, mapDashboardStoreError("query categories", err)
		}
		for _, row := range rows {
			result := byID[row.Revision]
			result.Status = gatewayapi.Ok
			category := gatewayapi.DashboardCategory{Label: row.Label, Values: row.Values}
			result.Categories = append(result.Categories, category)
			cells += int64(len(row.Values) + 1)
		}
	}
	if len(scatter) > 0 {
		rows, err := queries.DashboardSampleScatter(ctx, dashboarddb.DashboardSampleScatterParams{
			TenantNamespace: ns,
			WidgetRevisions: scatter,
			FromTime:        req.From,
			ToTime:          req.To,
			MaxPoints:       maxPoints,
		})
		if err != nil {
			return nil, 0, mapDashboardStoreError("query scatter", err)
		}
		for _, row := range rows {
			result := byID[row.Revision]
			var point gatewayapi.DashboardScatterPoint
			if err := json.Unmarshal(row.Payload, &point); err != nil {
				return nil, 0, mapDashboardStoreError("decode scatter", err)
			}
			result.Status = gatewayapi.Ok
			result.Scatter = append(result.Scatter, point)
			cells += 3
			if point.Label != nil {
				cells++
			}
		}
	}
	if len(latest) > 0 {
		rows, err := queries.DashboardReadRecords(ctx, dashboarddb.DashboardReadRecordsParams{
			TenantNamespace: ns,
			WidgetRevisions: latest,
		})
		if err != nil {
			return nil, 0, mapDashboardStoreError("query latest records", err)
		}
		nodes := map[string]int32{}
		var previous uuid.UUID
		for _, row := range rows {
			result := byID[row.Revision]
			var record gatewayapi.DashboardDataRecord
			if err := json.Unmarshal(row.Payload, &record); err != nil {
				return nil, 0, mapDashboardStoreError("decode latest record", err)
			}
			result.Status = gatewayapi.Ok
			switch result.Kind {
			case gatewayapi.Gauge:
				result.Value = &(*record.Values)[0]
				cells++
			case gatewayapi.Sankey:
				if previous != row.Revision {
					clear(nodes)
					previous = row.Revision
				}
				index := func(name string) int32 {
					if i, ok := nodes[name]; ok {
						return i
					}
					i := int32(len(nodes))
					nodes[name] = i
					result.SankeyNodes = append(result.SankeyNodes, gatewayapi.DashboardSankeyNode{Name: name})
					cells++
					return i
				}
				link := gatewayapi.DashboardSankeyLink{
					Source: index(*record.Source),
					Target: index(*record.Target),
					Value:  *record.Value,
				}
				result.SankeyLinks = append(result.SankeyLinks, link)
				cells += 3
			default:
				category := gatewayapi.DashboardCategory{Label: *record.Category, Values: *record.Values}
				result.Categories = append(result.Categories, category)
				cells += int64(len(*record.Values) + 1)
			}
		}
	}
	return results, cells, nil
}
