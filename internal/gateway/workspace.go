package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/gosimple/slug"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	openapi_types "github.com/oapi-codegen/runtime/types"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

type workspaceEventTrail struct {
	organizationID string
	workspaceID    string
	actorType      gatewaydb.EventTrailActor
	actorID        string
	action         string
	result         gatewaydb.EventTrailResult
	before         []gatewayapi.EventTrailField
	after          []gatewayapi.EventTrailField
}

// ListWorkspaces handles GET /api/workspace.
func (s *Service) ListWorkspaces(w http.ResponseWriter, r *http.Request, params gatewayapi.ListWorkspacesParams) {
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	limit := pageLimit(params.Limit)
	cursor, _, apiErr := decodeCursorPageToken[workspacePageCursor](params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	effective, err := authorization.New(s.db.queries).Resolve(r.Context(), authorization.Subject{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("resolve workspace authority: %w", err)))
		return
	}
	organizationScope := authorization.Scope{OrganizationID: claims.OrganizationID}
	rows, err := s.db.queries.GatewayListAccessibleWorkspaces(r.Context(), gatewaydb.GatewayListAccessibleWorkspacesParams{
		OrganizationID: claims.OrganizationID,
		CursorName:     cursor.Name,
		CursorID:       cursor.ID,
		PageSize:       int32(limit + 1),
		UserID:         claims.UserID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("list accessible workspaces: %w", err)))
		return
	}
	workspace := func(row gatewaydb.GatewayListAccessibleWorkspacesRow) gatewayapi.Workspace {
		capabilities := resourceCapabilities(effective, claims.OrganizationID, row.Workspace.ID)
		return workspaceView(row.Workspace, row.Placement, row.WorkspaceAdminCount, row.CanAdminister, capabilities)
	}
	pageCursor := func(row gatewaydb.GatewayListAccessibleWorkspacesRow) workspacePageCursor {
		return workspacePageCursor{Name: row.Workspace.Name, ID: row.Workspace.ID}
	}
	workspaces, next := cursorPage(rows, limit, workspace, pageCursor)

	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListWorkspacesResponse{
		CanCreate:            effective.CanAdminister(organizationScope),
		CanEnterOrganization: effective.HasAccess(organizationScope),
		NextPageToken:        next,
		Workspaces:           workspaces,
	})
}

// ListWorkspaceMemberCandidates handles GET /api/workspace/member-candidate.
func (s *Service) ListWorkspaceMemberCandidates(w http.ResponseWriter, r *http.Request) {
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	allowed, err := s.db.queries.GatewayIsActiveSuperadmin(r.Context(), gatewaydb.GatewayIsActiveSuperadminParams{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("authorize workspace member list: %w", err)))
		return
	}
	if !allowed {
		cause := errors.New("workspace member list requires Superadmin authority")
		apiutil.WriteError(w, r, apiutil.Forbidden("Superadmin authority is required", cause))
		return
	}

	rows, err := s.db.queries.GatewayListWorkspaceAdminCandidates(r.Context(), gatewaydb.GatewayListWorkspaceAdminCandidatesParams{
		OrganizationID: claims.OrganizationID,
		ActorUserID:    claims.UserID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("list workspace admin candidates: %w", err)))
		return
	}
	members := make([]gatewayapi.WorkspaceMemberCandidate, 0, len(rows))
	for _, row := range rows {
		member := gatewayapi.WorkspaceMemberCandidate{
			Email:    openapi_types.Email(row.Email),
			MemberId: row.MemberID,
			Name:     row.Name,
			UserId:   row.UserID,
		}
		if row.Image.Valid {
			member.Image = &row.Image.String
		}
		members = append(members, member)
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListWorkspaceMemberCandidatesResponse{Members: members})
}

// A retry must find the same workspace even after it has been renamed.
func workspaceCreation(claims gatewayClaims, key *uuid.UUID, req gatewayapi.CreateWorkspaceRequest) (string, pgtype.Text, error) {
	if key == nil {
		return uuid.NewString(), pgtype.Text{}, nil
	}
	body, err := json.Marshal(req)
	if err != nil {
		return "", pgtype.Text{}, err
	}
	id := uuid.NewSHA1(*key, []byte(claims.OrganizationID+"\x00"+claims.UserID))
	return id.String(), pgtype.Text{String: fmt.Sprintf("%x", sha256.Sum256(body)), Valid: true}, nil
}

// CreateWorkspace handles POST /api/workspace.
func (s *Service) CreateWorkspace(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateWorkspaceParams) {
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if r.URL.Query().Has("installation_id") {
		apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{
			Field:   "installation_id",
			Message: "Specify placement in the request body",
		}))
		return
	}
	var req gatewayapi.CreateWorkspaceRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{Field: "name", Message: "must not be blank"}))
		return
	}

	workspaceType := gatewaydb.WorkspaceTypeGeneral
	if req.Type != nil {
		workspaceType = gatewaydb.WorkspaceType(*req.Type)
	}

	var installation pgtype.UUID
	placement := "Hosted"
	if req.InstallationId != nil {
		if workspaceType != gatewaydb.WorkspaceTypeGeneral {
			apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{
				Field:   "installation_id",
				Message: "Coding workspaces run on Hosted",
			}))
			return
		}
		installation = pgtype.UUID{Valid: true, Bytes: *req.InstallationId}
	}
	selected := agentzv1alpha1.SelectedOrganizationResources{
		Skills:               slices.Clone(req.SelectedOrganizationResources.Skills),
		Sandboxes:            slices.Clone(req.SelectedOrganizationResources.Sandboxes),
		MCPConnections:       slices.Clone(req.SelectedOrganizationResources.McpConnections),
		InferenceProviders:   slices.Clone(req.SelectedOrganizationResources.InferenceProviders),
		GuardrailConnections: slices.Clone(req.SelectedOrganizationResources.GuardrailConnections),
		GuardrailPolicies:    slices.Clone(req.SelectedOrganizationResources.GuardrailPolicies),
	}
	workerSelection := installation.Valid && !selected.Equal(agentzv1alpha1.SelectedOrganizationResources{})
	var selectionErr *apiutil.APIError
	if workerSelection {
		// The transaction below must not wait for a cluster.
		selectionErr = s.checkWorkerSelection(r.Context(), claims, installation, selected)
	}
	workspaceUUID, digest, err := workspaceCreation(claims, params.IdempotencyKey, req)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	id := "workspace-" + workspaceUUID
	workspaceSlug := slug.Make(req.Name)
	if workspaceSlug == "" {
		workspaceSlug = "workspace"
	}
	workspaceSlug += "-" + workspaceUUID[:8]
	namespace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, id)

	tx, err := s.db.pool.Begin(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("begin create workspace: %w", err)))
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	q := gatewaydb.New(tx)
	_, err = q.GatewayLockOrganization(r.Context(), claims.OrganizationID)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("create workspace", err))
		return
	}
	allowed, err := q.GatewayIsActiveSuperadmin(r.Context(), gatewaydb.GatewayIsActiveSuperadminParams{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("authorize workspace create: %w", err)))
		return
	}
	if !allowed {
		err = recordChange(r.Context(), q, gatewaydb.GatewayCreateEventTrailEventParams{
			OrganizationID: claims.OrganizationID,
			ActorType:      gatewaydb.EventTrailActorUser,
			ActorID:        pgtype.Text{String: claims.UserID, Valid: true},
			TargetType:     gatewaydb.EventTrailTargetOrganization,
			TargetID:       claims.OrganizationID,
			Category:       "workspace",
			Action:         "workspace.create",
			Result:         gatewaydb.EventTrailResultDenied,
		}, nil, []gatewayapi.EventTrailField{{Field: gatewayapi.EventTrailFieldName, Value: req.Name}})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("commit denied workspace create: %w", err)))
			return
		}
		cause := errors.New("workspace creation requires Superadmin authority")
		apiutil.WriteError(w, r, apiutil.Forbidden("Superadmin authority is required", cause))
		return
	}
	if digest.Valid {
		row, err := q.GatewayGetWorkspace(r.Context(), gatewaydb.GatewayGetWorkspaceParams{
			ID:             id,
			OrganizationID: claims.OrganizationID,
		})
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if err == nil {
			_ = tx.Rollback(r.Context())
			if row.CreationDigest != digest || row.DeletedAt.Valid {
				apiutil.WriteError(w, r, apiutil.Conflict("This creation attempt has already been used", errBadRequest))
				return
			}
			s.writeAccessibleWorkspace(w, r, claims, id, http.StatusCreated)
			return
		}
	}
	if selectionErr != nil {
		apiutil.WriteError(w, r, selectionErr)
		return
	}
	if installation.Valid {
		placement, apiErr = s.workspacePlacement(r.Context(), q, claims.OrganizationID, installation)
		if apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
	}
	var fields []gatewayapi.FieldError
	switch {
	case workerSelection:
		fields, err = pendingDeleteFields(r.Context(), q, claims.OrganizationID, installation, selected)
	default:
		fields, err = s.validateOrganizationResourceSelection(r.Context(), claims.OrganizationID, selected)
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if len(fields) > 0 {
		err = createWorkspaceEventTrail(r.Context(), q, workspaceEventTrail{
			organizationID: claims.OrganizationID,
			workspaceID:    id,
			actorType:      gatewaydb.EventTrailActorUser,
			actorID:        claims.UserID,
			action:         "workspace.create",
			result:         gatewaydb.EventTrailResultFailed,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("commit failed workspace create event trail: %w", err)))
			return
		}
		apiutil.WriteError(w, r, apiutil.BadRequest("selected Organisation resources are invalid", errBadRequest, fields...))
		return
	}

	err = q.GatewayCreateWorkspace(r.Context(), gatewaydb.GatewayCreateWorkspaceParams{
		CreationDigest: digest,
		ID:             id,
		Type:           workspaceType,
		OrganizationID: claims.OrganizationID,
		Name:           req.Name,
		Slug:           workspaceSlug,
		Namespace:      namespace,
		InstallationID: installation,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("create workspace", err))
		return
	}
	err = insertWorkspaceResourceSelection(r.Context(), q, id, claims.OrganizationID, selected, !installation.Valid)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	role, err := q.GatewayCreateWorkspaceAdminRole(r.Context(), gatewaydb.GatewayCreateWorkspaceAdminRoleParams{
		WorkspaceID:    id,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("create Workspace Admin role: %w", err)))
		return
	}
	assigned, err := q.GatewayAssignWorkspaceAdmins(r.Context(), gatewaydb.GatewayAssignWorkspaceAdminsParams{
		RoleID:         role.RoleID,
		MemberIds:      req.AdminMemberIds,
		OrganizationID: claims.OrganizationID,
		WorkspaceID:    pgtype.Text{String: id, Valid: true},
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("assign Workspace Admins: %w", err)))
		return
	}
	if assigned != int64(len(req.AdminMemberIds)) {
		_ = tx.Rollback(r.Context())
		err = createWorkspaceEventTrail(r.Context(), s.db.queries, workspaceEventTrail{
			organizationID: claims.OrganizationID,
			workspaceID:    id,
			actorType:      gatewaydb.EventTrailActorUser,
			actorID:        claims.UserID,
			action:         "workspace.create",
			result:         gatewaydb.EventTrailResultDenied,
			after: []gatewayapi.EventTrailField{
				{Field: gatewayapi.EventTrailFieldName, Value: req.Name},
			},
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		apiutil.WriteError(w, r, apiutil.NewFieldError(
			http.StatusUnprocessableEntity,
			"invalid_request",
			"one or more Workspace Admins are not eligible",
			errors.New("workspace admin selection changed"),
			"admin_member_ids",
			"contains an ineligible member",
		))
		return
	}
	projected, err := q.GatewayProjectMemberRoleTransports(r.Context(), gatewaydb.GatewayProjectMemberRoleTransportsParams{
		MemberIds:      req.AdminMemberIds,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("project Workspace Admin roles: %w", err)))
		return
	}
	if projected != assigned {
		apiutil.WriteError(w, r, apiutil.RequestFailed(errors.New("projected Workspace Admin count changed")))
		return
	}
	err = createWorkspaceEventTrail(r.Context(), q, workspaceEventTrail{
		organizationID: claims.OrganizationID,
		workspaceID:    id,
		actorType:      gatewaydb.EventTrailActorUser,
		actorID:        claims.UserID,
		action:         "workspace.create",
		result:         gatewaydb.EventTrailResultSucceeded,
		after: []gatewayapi.EventTrailField{
			{Field: gatewayapi.EventTrailFieldName, Value: req.Name},
			{Field: gatewayapi.EventTrailFieldSlug, Value: workspaceSlug},
			{Field: gatewayapi.EventTrailFieldProvisioningAttempt, Value: "1"},
			{Field: gatewayapi.EventTrailFieldState, Value: "provisioning"},
		},
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if installation.Valid {
		err := s.enqueueWorkspace(r.Context(), tx, claims.OrganizationID, id, installation.Bytes)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("commit workspace create: %w", err)))
		return
	}

	row, err := s.db.queries.GatewayGetWorkspace(r.Context(), gatewaydb.GatewayGetWorkspaceParams{
		ID:             id,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("read created workspace: %w", err)))
		return
	}
	if err := s.ensureWorkspaceResource(r.Context(), row); err != nil {
		reason := fmt.Sprintf("create Workspace resource: %v", err)
		row, err = s.failWorkspaceProvisioning(r.Context(), row, reason)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	}
	capabilities, err := s.resolveResourceCapabilities(r.Context(), claims, row.ID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusCreated, workspaceView(row, placement, int64(len(req.AdminMemberIds)), true, capabilities))
}

// GetWorkspace handles GET /api/workspace/{workspaceId}.
func (s *Service) GetWorkspace(w http.ResponseWriter, r *http.Request, workspaceID gatewayapi.WorkspaceIDPath) {
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.writeAccessibleWorkspace(w, r, claims, workspaceID, http.StatusOK)
}

func (s *Service) writeAccessibleWorkspace(w http.ResponseWriter, r *http.Request, claims gatewayClaims, workspaceID string, status int) {
	rows, err := s.db.queries.GatewayListAccessibleWorkspaces(r.Context(), gatewaydb.GatewayListAccessibleWorkspacesParams{
		OrganizationID: claims.OrganizationID,
		UserID:         claims.UserID,
		SelectedID:     pgtype.Text{String: workspaceID, Valid: true},
		PageSize:       1,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	for _, row := range rows {
		if row.Workspace.ID != workspaceID {
			continue
		}
		capabilities, err := s.resolveResourceCapabilities(r.Context(), claims, row.Workspace.ID)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		view := workspaceView(row.Workspace, row.Placement, row.WorkspaceAdminCount, row.CanAdminister, capabilities)
		apiutil.WriteJSON(w, status, view)
		return
	}
	apiutil.WriteError(w, r, workspaceNotFound(workspaceID))
}

// idleRepair is how long a stream of a workspace on a customer cluster stays
// idle before it repeats itself, in case a notification was lost. Up to a minute
// more is added to spread out streams that opened together, since each repeat
// makes a reader refetch.
const idleRepair = 5 * time.Minute

// checkedInvalidations sends an invalidation on every update and ends the
// stream once checkAccess fails. checkAccess also reports whether the workspace
// is on a customer cluster.
func checkedInvalidations(checkAccess func(context.Context) (placed bool, apiErr *apiutil.APIError), send func(context.Context, sseWriter) (time.Duration, error)) *stream {
	return &stream{
		update: func(ctx context.Context, out sseWriter) (time.Duration, error) {
			placed, apiErr := checkAccess(ctx)
			if apiErr != nil {
				return 0, io.EOF
			}
			next, err := send(ctx, out)
			if placed {
				next = idleRepair + rand.N(time.Minute)
			}
			return next, err
		},
		recheck: func(ctx context.Context) *apiutil.APIError {
			_, apiErr := checkAccess(ctx)
			return apiErr
		},
	}
}

// WatchExternalAgents streams revisions while the caller retains external-use authority.
func (s *Service) WatchExternalAgents(w http.ResponseWriter, r *http.Request, _ gatewayapi.WatchExternalAgentsParams) {
	s.serveStream(w, r, func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError) {
		claims, apiErr := externalWorkspaceClaims(r.Context())
		if apiErr != nil {
			return nil, apiErr
		}
		checkAccess := func(ctx context.Context) (bool, *apiutil.APIError) {
			if claims.WorkspaceID == "" {
				return false, resourceForbidden(errors.New("select a workspace"))
			}
			access := resourceAccess{
				organizationID: claims.OrganizationID,
				workspaceID:    claims.WorkspaceID,
			}
			if _, apiErr := s.placeWorkspace(ctx, &access, "external agents"); apiErr != nil {
				return false, apiErr
			}
			capabilities, err := s.resolveResourceCapabilities(ctx, claims, claims.WorkspaceID)
			if err != nil {
				return false, apiutil.RequestFailed(err)
			}
			if !capabilities.externalAgent.Read {
				return false, resourceForbidden(errors.New("external use permission is required"))
			}
			return access.installationID != "", nil
		}
		if _, apiErr := checkAccess(r.Context()); apiErr != nil {
			return nil, apiErr
		}
		s.streams.externalAgents.subscribe(r.Context(), claims.WorkspaceID, wake)
		return checkedInvalidations(checkAccess, invalidations(func(revision string) any {
			return gatewayapi.WatchExternalAgentsEvent{Revision: revision}
		})), nil
	})
}

// ResolveWorkspaceSlug handles GET /api/workspace/slug/{workspaceSlug}.
func (s *Service) ResolveWorkspaceSlug(w http.ResponseWriter, r *http.Request, workspaceSlug gatewayapi.WorkspaceSlugPath) {
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	resolved, err := s.db.queries.GatewayResolveWorkspaceSlug(r.Context(), gatewaydb.GatewayResolveWorkspaceSlugParams{
		OrganizationID: claims.OrganizationID,
		Slug:           workspaceSlug,
		UserID:         claims.UserID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, workspaceNotFound(workspaceSlug))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("resolve workspace slug: %w", err)))
		return
	}
	s.writeAccessibleWorkspace(w, r, claims, resolved.Workspace.ID, http.StatusOK)
}

// RetryWorkspace handles POST /api/workspace/{workspaceId}/retry.
func (s *Service) RetryWorkspace(w http.ResponseWriter, r *http.Request, workspaceID gatewayapi.WorkspaceIDPath) {
	claims, apiErr := externalWorkspaceClaims(r.Context())
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if r.URL.Query().Has("installation_id") {
		apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{
			Field:   "installation_id",
			Message: "Workspace placement cannot change",
		}))
		return
	}
	if apiErr := apiutil.DecodeJSONBody(r, &struct{}{}, true); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	tx, err := s.db.pool.Begin(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("begin retry workspace: %w", err)))
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	q := gatewaydb.New(tx)
	_, err = q.GatewayLockOrganization(r.Context(), claims.OrganizationID)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("retry workspace", err))
		return
	}
	allowed, err := q.GatewayIsActiveSuperadmin(r.Context(), gatewaydb.GatewayIsActiveSuperadminParams{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("authorize workspace retry: %w", err)))
		return
	}
	current, getErr := q.GatewayGetWorkspace(r.Context(), gatewaydb.GatewayGetWorkspaceParams{
		ID:             workspaceID,
		OrganizationID: claims.OrganizationID,
	})
	if !allowed || getErr != nil || current.State != gatewaydb.WorkspaceStateFailed {
		err = createWorkspaceEventTrail(r.Context(), q, workspaceEventTrail{
			organizationID: claims.OrganizationID,
			workspaceID:    workspaceID,
			actorType:      gatewaydb.EventTrailActorUser,
			actorID:        claims.UserID,
			action:         "workspace.retry",
			result:         gatewaydb.EventTrailResultDenied,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("commit denied workspace retry: %w", err)))
			return
		}
		switch {
		case !allowed:
			cause := errors.New("workspace retry requires Superadmin authority")
			apiutil.WriteError(w, r, apiutil.Forbidden("Superadmin authority is required", cause))
		case errors.Is(getErr, pgx.ErrNoRows):
			apiutil.WriteError(w, r, workspaceNotFound(workspaceID))
		case getErr != nil:
			apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("get workspace for retry: %w", getErr)))
		default:
			cause := errors.New("workspace is not failed")
			apiutil.WriteError(w, r, apiutil.Conflict("only failed Workspace provisioning can be retried", cause))
		}
		return
	}

	updatedAt := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	changed, err := q.GatewayRetryWorkspaceProvisioning(r.Context(), gatewaydb.GatewayRetryWorkspaceProvisioningParams{
		UpdatedAt:      updatedAt,
		ID:             workspaceID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("retry workspace provisioning: %w", err)))
		return
	}
	if changed != 1 {
		cause := errors.New("workspace retry compare-and-set failed")
		apiutil.WriteError(w, r, apiutil.Conflict("Workspace provisioning state changed", cause))
		return
	}
	err = createWorkspaceEventTrail(r.Context(), q, workspaceEventTrail{
		organizationID: claims.OrganizationID,
		workspaceID:    workspaceID,
		actorType:      gatewaydb.EventTrailActorUser,
		actorID:        claims.UserID,
		action:         "workspace.retry",
		result:         gatewaydb.EventTrailResultSucceeded,
		before: []gatewayapi.EventTrailField{
			{
				Field: gatewayapi.EventTrailFieldProvisioningAttempt,
				Value: strconv.FormatInt(current.ProvisioningAttempt, 10),
			},
			{Field: gatewayapi.EventTrailFieldState, Value: "failed"},
		},
		after: []gatewayapi.EventTrailField{
			{
				Field: gatewayapi.EventTrailFieldProvisioningAttempt,
				Value: strconv.FormatInt(current.ProvisioningAttempt+1, 10),
			},
			{Field: gatewayapi.EventTrailFieldState, Value: "provisioning"},
		},
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if current.InstallationID.Valid {
		err := s.enqueueWorkspace(r.Context(), tx, claims.OrganizationID, current.ID, current.InstallationID.Bytes)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	}
	if err := tx.Commit(r.Context()); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("commit workspace retry: %w", err)))
		return
	}
	current, err = s.db.queries.GatewayGetWorkspace(r.Context(), gatewaydb.GatewayGetWorkspaceParams{
		ID:             workspaceID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("read retried workspace: %w", err)))
		return
	}
	if err := s.ensureWorkspaceResource(r.Context(), current); err != nil {
		reason := fmt.Sprintf("update Workspace resource: %v", err)
		current, err = s.failWorkspaceProvisioning(r.Context(), current, reason)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
	}
	s.writeAccessibleWorkspace(w, r, claims, current.ID, http.StatusOK)
}

// UpdateWorkspaceLifecycle handles PATCH /api/workspace/{workspaceId}/lifecycle.
func (s *Service) UpdateWorkspaceLifecycle(w http.ResponseWriter, r *http.Request, workspaceID gatewayapi.WorkspaceIDPath) {
	auth, ok := requestAuthState(r.Context())
	if !ok || auth.claims != nil || auth.tenantNamespace == "" {
		cause := errors.New("external caller cannot update workspace lifecycle")
		apiutil.WriteError(w, r, apiutil.Forbidden("Workspace lifecycle is restricted to internal controllers", cause))
		return
	}
	tenant, err := tenantObject(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	var req gatewayapi.UpdateWorkspaceLifecycleRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	state := gatewaydb.WorkspaceStateReady
	reason := pgtype.Text{}
	if req.State == gatewayapi.UpdateWorkspaceLifecycleRequestStateFailed {
		failure := strings.TrimSpace(ptr.Deref(req.FailureReason, ""))
		if failure == "" {
			field := gatewayapi.FieldError{
				Field:   "failure_reason",
				Message: "is required when state is failed",
			}
			apiutil.WriteError(w, r, apiutil.BadRequest("failure_reason is required for a failed Workspace", errBadRequest, field))
			return
		}
		state = gatewaydb.WorkspaceStateFailed
		reason = pgtype.Text{String: failure, Valid: true}
	}

	tx, err := s.db.pool.Begin(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("begin workspace lifecycle update: %w", err)))
		return
	}
	defer func() { _ = tx.Rollback(r.Context()) }()
	q := gatewaydb.New(tx)
	_, err = q.GatewayLockOrganization(r.Context(), tenant.Spec.OrganizationID)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("update workspace lifecycle", err))
		return
	}
	previous, err := q.GatewayGetWorkspace(r.Context(), gatewaydb.GatewayGetWorkspaceParams{
		ID:             workspaceID,
		OrganizationID: tenant.Spec.OrganizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, workspaceNotFound(workspaceID))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("get workspace lifecycle: %w", err)))
		return
	}
	if previous.InstallationID.Valid {
		apiutil.WriteError(w, r, workspaceNotFound(workspaceID))
		return
	}
	if previous.ProvisioningAttempt == req.ProvisioningAttempt && previous.State == state {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	changed, err := q.GatewayTransitionWorkspaceProvisioning(r.Context(), gatewaydb.GatewayTransitionWorkspaceProvisioningParams{
		State:               state,
		FailureReason:       reason,
		UpdatedAt:           pgtype.Timestamptz{Time: time.Now(), Valid: true},
		ID:                  workspaceID,
		OrganizationID:      tenant.Spec.OrganizationID,
		ProvisioningAttempt: req.ProvisioningAttempt,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("transition workspace lifecycle: %w", err)))
		return
	}
	attempt := strconv.FormatInt(req.ProvisioningAttempt, 10)
	before := []gatewayapi.EventTrailField{
		{Field: gatewayapi.EventTrailFieldProvisioningAttempt, Value: attempt},
		{Field: gatewayapi.EventTrailFieldState, Value: string(previous.State)},
	}
	after := []gatewayapi.EventTrailField{
		{Field: gatewayapi.EventTrailFieldProvisioningAttempt, Value: attempt},
		{Field: gatewayapi.EventTrailFieldState, Value: string(state)},
	}
	if changed == 0 {
		err = createWorkspaceEventTrail(r.Context(), q, workspaceEventTrail{
			organizationID: tenant.Spec.OrganizationID,
			workspaceID:    workspaceID,
			actorType:      gatewaydb.EventTrailActorSystem,
			action:         "workspace.lifecycle",
			result:         gatewaydb.EventTrailResultDenied,
			before:         before,
			after:          after,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if err := tx.Commit(r.Context()); err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("commit denied workspace lifecycle: %w", err)))
			return
		}
		cause := errors.New("workspace lifecycle compare-and-set failed")
		apiutil.WriteError(w, r, apiutil.Conflict("Workspace provisioning attempt is stale", cause))
		return
	}
	err = createWorkspaceEventTrail(r.Context(), q, workspaceEventTrail{
		organizationID: tenant.Spec.OrganizationID,
		workspaceID:    workspaceID,
		actorType:      gatewaydb.EventTrailActorSystem,
		action:         "workspace." + string(state),
		result:         gatewaydb.EventTrailResultSucceeded,
		before:         before,
		after:          after,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("commit workspace lifecycle: %w", err)))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func externalWorkspaceClaims(ctx context.Context) (gatewayClaims, *apiutil.APIError) {
	auth, ok := requestAuthState(ctx)
	if !ok || auth.claims == nil {
		return gatewayClaims{}, apiutil.Unauthorized("missing bearer claims", errors.New("missing bearer claims"))
	}
	return *auth.claims, nil
}

func workspaceView(row gatewaydb.Workspace, placement string, workspaceAdminCount int64, canAdminister bool, capabilities resourceCapabilitySet) gatewayapi.Workspace {
	view := gatewayapi.Workspace{
		Placement: placement,
		Type:      gatewayapi.WorkspaceType(row.Type),
		Capabilities: gatewayapi.WorkspaceCapabilities{
			Administer:           canAdminister,
			Agents:               gatewayapi.AgentWorkspaceCapabilities{Author: capabilities.canAuthorAgents},
			ApiKeys:              capabilities.apiKey,
			ExternalAgents:       capabilities.externalAgent,
			InferencePools:       capabilities.inferencePool,
			InferenceProviders:   capabilities.inferenceProvider,
			GuardrailConnections: capabilities.guardrailConnection,
			GuardrailPolicies:    capabilities.guardrailPolicy,
			GuardrailEvents:      capabilities.guardrailEvent,
			McpConnections:       capabilities.mcp,
			Observability:        capabilities.observability,
			Sandboxes:            capabilities.sandbox,
			Skills:               capabilities.skill,
		},
		CreatedAt:           row.CreatedAt.Time,
		Id:                  row.ID,
		Name:                row.Name,
		ProvisioningAttempt: row.ProvisioningAttempt,
		Slug:                row.Slug,
		State:               gatewayapi.WorkspaceState(row.State),
		UpdatedAt:           row.UpdatedAt.Time,
		WorkspaceAdminCount: workspaceAdminCount,
	}
	if row.InstallationID.Valid {
		view.InstallationId = ptr.To(uuid.UUID(row.InstallationID.Bytes))
	}
	if row.FailureReason.Valid {
		view.FailureReason = &row.FailureReason.String
	}
	return view
}

// requireWorkspaceFeatures applies Workspace restrictions to every caller,
// including service accounts and webhook API keys.
func (s *Service) requireWorkspaceFeatures(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, ok := requestAuthState(r.Context())
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		workspaceID, organizationID := auth.workspaceID, auth.organizationID
		if auth.claims != nil {
			workspaceID, organizationID = auth.claims.WorkspaceID, auth.claims.OrganizationID
		}
		if workspaceID == "" {
			next.ServeHTTP(w, r)
			return
		}
		// SQL is authoritative while the controller reconciles the Workspace.
		// A stale Kubernetes projection must not relax coding project privacy.
		workspace, err := s.db.queries.GatewayGetWorkspace(r.Context(), gatewaydb.GatewayGetWorkspaceParams{
			ID:             workspaceID,
			OrganizationID: organizationID,
		})
		if err != nil {
			apiutil.WriteError(w, r, mapGatewayStoreError("get workspace", err))
			return
		}
		auth.workspaceType = agentzv1alpha1.WorkspaceType(workspace.Type)
		path := chi.RouteContext(r.Context()).RoutePattern()
		disabledInCoding := path == "/api/workflow" || strings.HasPrefix(path, "/api/workflow/") ||
			path == "/api/dashboard" ||
			strings.HasPrefix(path, "/api/agent/{agentName}/steps/") ||
			strings.HasPrefix(path, "/api/agent/{agentName}/dashboard")
		if auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding && disabledInCoding {
			message := "workflows and dashboards are disabled in coding workspaces"
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusForbidden, "feature_disabled", message, nil))
			return
		}
		ctx := context.WithValue(r.Context(), authContextKey{}, auth)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Service) ensureWorkspaceResource(ctx context.Context, row gatewaydb.Workspace) error {
	if row.InstallationID.Valid {
		// The transaction that reserved this attempt also queued worker provisioning.
		return nil
	}
	tenant := &agentzv1alpha1.Tenant{}
	tenantName := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, row.OrganizationID)
	err := s.kube.client.Get(ctx, ctrlclient.ObjectKey{Name: tenantName}, tenant)
	if err != nil {
		return err
	}
	key := ctrlclient.ObjectKey{Name: row.Namespace}
	var workspace agentzv1alpha1.Workspace
	err = s.kube.authorityReader().Get(ctx, key, &workspace)
	if apierrors.IsNotFound(err) {
		selected, err := s.workspaceResourceSelection(ctx, row.ID, row.OrganizationID)
		if err != nil {
			return err
		}
		owner := metav1.NewControllerRef(tenant, agentzv1alpha1.SchemeGroupVersion.WithKind("Tenant"))
		workspace = agentzv1alpha1.Workspace{
			ObjectMeta: metav1.ObjectMeta{
				Name: row.Namespace,
				Labels: map[string]string{
					agentzv1alpha1.TenantOrganizationIDLabel: tenant.Name,
					agentzv1alpha1.WorkspaceNameLabel:        row.Namespace,
				},
				Annotations:     map[string]string{agentzv1alpha1.WorkspaceIDAnnotation: row.ID},
				OwnerReferences: []metav1.OwnerReference{*owner},
			},
			Spec: agentzv1alpha1.WorkspaceSpec{
				Type:                          agentzv1alpha1.WorkspaceType(row.Type),
				WorkspaceID:                   row.ID,
				OrganizationID:                row.OrganizationID,
				ProvisioningAttempt:           row.ProvisioningAttempt,
				SelectedOrganizationResources: selected,
			},
		}
		return s.kube.client.Create(ctx, &workspace)
	}
	if err != nil {
		return err
	}
	workspaceMismatch := workspace.Spec.WorkspaceID != row.ID
	organizationMismatch := workspace.Spec.OrganizationID != row.OrganizationID
	typeMismatch := workspace.Spec.Type != agentzv1alpha1.WorkspaceType(row.Type)
	if workspaceMismatch || organizationMismatch || typeMismatch {
		return errors.New("workspace resource identity conflicts with database state")
	}
	selected, err := s.workspaceResourceSelection(ctx, row.ID, row.OrganizationID)
	if err != nil {
		return err
	}
	attemptCurrent := workspace.Spec.ProvisioningAttempt == row.ProvisioningAttempt
	selectionCurrent := workspace.Spec.SelectedOrganizationResources.Equal(selected)
	if attemptCurrent && selectionCurrent {
		return nil
	}
	workspace.Spec.ProvisioningAttempt = row.ProvisioningAttempt
	workspace.Spec.SelectedOrganizationResources = selected
	return s.kube.client.Update(ctx, &workspace)
}

func (s *Service) recoverWorkspaceProvisioning(ctx context.Context) error {
	rows, err := s.db.queries.GatewayListProvisioningWorkspaces(ctx)
	if err != nil {
		return fmt.Errorf("list provisioning workspaces: %w", err)
	}
	for _, row := range rows {
		err := s.ensureWorkspaceResource(ctx, row)
		if err == nil {
			continue
		}
		reason := fmt.Sprintf("recover Workspace resource: %v", err)
		_, failErr := s.failWorkspaceProvisioning(ctx, row, reason)
		if failErr != nil {
			return failErr
		}
	}
	return nil
}

func (s *Service) failWorkspaceProvisioning(ctx context.Context, row gatewaydb.Workspace, reason string) (gatewaydb.Workspace, error) {
	tx, err := s.db.pool.Begin(ctx)
	if err != nil {
		return gatewaydb.Workspace{}, fmt.Errorf("begin fail workspace provisioning: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := gatewaydb.New(tx)
	changed, err := q.GatewayTransitionWorkspaceProvisioning(ctx, gatewaydb.GatewayTransitionWorkspaceProvisioningParams{
		State:               gatewaydb.WorkspaceStateFailed,
		FailureReason:       pgtype.Text{String: reason, Valid: true},
		UpdatedAt:           pgtype.Timestamptz{Time: time.Now(), Valid: true},
		ID:                  row.ID,
		OrganizationID:      row.OrganizationID,
		ProvisioningAttempt: row.ProvisioningAttempt,
	})
	if err != nil {
		return gatewaydb.Workspace{}, fmt.Errorf("fail workspace provisioning: %w", err)
	}
	if changed == 1 {
		attempt := gatewayapi.EventTrailField{
			Field: gatewayapi.EventTrailFieldProvisioningAttempt,
			Value: strconv.FormatInt(row.ProvisioningAttempt, 10),
		}
		err = createWorkspaceEventTrail(ctx, q, workspaceEventTrail{
			organizationID: row.OrganizationID,
			workspaceID:    row.ID,
			actorType:      gatewaydb.EventTrailActorSystem,
			action:         "workspace.failed",
			result:         gatewaydb.EventTrailResultFailed,
			before: []gatewayapi.EventTrailField{
				attempt,
				{Field: gatewayapi.EventTrailFieldState, Value: "provisioning"},
			},
			after: []gatewayapi.EventTrailField{
				attempt,
				{Field: gatewayapi.EventTrailFieldState, Value: "failed"},
			},
		})
		if err != nil {
			return gatewaydb.Workspace{}, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return gatewaydb.Workspace{}, fmt.Errorf("commit failed workspace provisioning: %w", err)
	}
	current, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             row.ID,
		OrganizationID: row.OrganizationID,
	})
	if err != nil {
		return gatewaydb.Workspace{}, fmt.Errorf("read failed workspace provisioning: %w", err)
	}
	return current, nil
}

func createWorkspaceEventTrail(ctx context.Context, q gatewaydb.Querier, eventTrail workspaceEventTrail) error {
	params := gatewaydb.GatewayCreateEventTrailEventParams{
		OrganizationID: eventTrail.organizationID,
		ActorType:      eventTrail.actorType,
		TargetType:     gatewaydb.EventTrailTargetWorkspace,
		TargetID:       eventTrail.workspaceID,
		Category:       "workspace",
		Action:         eventTrail.action,
		Result:         eventTrail.result,
		ActorID:        pgtype.Text{String: eventTrail.actorID, Valid: eventTrail.actorID != ""},
		WorkspaceID:    pgtype.Text{String: eventTrail.workspaceID, Valid: eventTrail.workspaceID != ""},
	}
	return recordChange(ctx, q, params, eventTrail.before, eventTrail.after)
}

func workspaceNotFound(value string) *apiutil.APIError {
	cause := fmt.Errorf("workspace %q was not found", value)
	return apiutil.NewError(http.StatusNotFound, "workspace_not_found", "Workspace was not found", cause)
}
