package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	baoapi "github.com/openbao/openbao/api/v2"
	"golang.org/x/oauth2"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	internalmcp "github.com/accuknox/agentz/internal/mcp"
	internaloauth "github.com/accuknox/agentz/internal/oauth"
	"github.com/accuknox/agentz/internal/scope"
	mcpconnwebhook "github.com/accuknox/agentz/internal/webhook/v1alpha1/mcpconn"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const mcpInternalErrorMessage = "Internal error"

func mcpAPIError(err *apiutil.APIError) *apiutil.APIError {
	if err != nil && err.Status >= http.StatusInternalServerError {
		err.Message = mcpInternalErrorMessage
	}
	return err
}

// ListMCPConnections handles GET /api/mcp-connection.
func (s *Service) ListMCPConnections(w http.ResponseWriter, r *http.Request, params gatewayapi.ListMCPConnectionsParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.resolveScopedAccess(r.Context(), workspaceID, "", authorization.OperationListMCPConnections)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	limit := pageLimit(params.Limit)

	offset, apiErr := decodeOffsetPageToken(params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	items, err := listScopedWithInherited(r.Context(), s, access, agentzv1alpha1.OrganizationResourceKindMCPConnection, func(scope resourceAccess, selected map[string]struct{}) ([]gatewayapi.MCPConnectionSummary, error) {
		return s.listMCPConnectionSummaries(r.Context(), scope, selected)
	}, func(item *gatewayapi.MCPConnectionSummary) { item.CanDelete = false })
	if err != nil {
		writeMCPInternalError(w, r, err)
		return
	}
	byCreatedAt := params.SortBy != nil &&
		*params.SortBy == gatewayapi.ListMCPConnectionsParamsSortByResourceSortCreatedAt
	descending := params.SortOrder != nil &&
		*params.SortOrder == gatewayapi.ListMCPConnectionsParamsSortOrderDesc
	slices.SortFunc(items, func(a, b gatewayapi.MCPConnectionSummary) int {
		order := cmp.Compare(a.Name, b.Name)
		if byCreatedAt {
			order = a.CreatedAt.Compare(b.CreatedAt)
		}
		if descending {
			order = -order
		}
		if order != 0 {
			return order
		}
		return cmp.Compare(string(a.Scope), string(b.Scope))
	})

	page, next := offsetPage(items, offset, limit)
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListMCPConnectionsResponse{McpConnections: page, NextPageToken: next})
}

// WatchMCPConnections handles POST /api/mcp-connection/watch.
func (s *Service) WatchMCPConnections(w http.ResponseWriter, r *http.Request, params gatewayapi.WatchMCPConnectionsParams) {
	s.serveStream(w, r, func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError) {
		workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
		access, apiErr := s.resolveScopedAccess(r.Context(), workspaceID, "", authorization.OperationWatchMCPConnections)
		if apiErr != nil {
			return nil, apiErr
		}
		var req gatewayapi.WatchMCPConnectionsRequest
		if apiErr := apiutil.DecodeJSONBody(r, &req, true); apiErr != nil {
			return nil, apiErr
		}
		names := map[string]struct{}{}
		for _, ref := range ptr.Deref(req.Connections, nil) {
			name := strings.TrimSpace(ref.Name)
			if fields := validateMCPConnectionName(name, "names"); len(fields) > 0 {
				return nil, invalidRequest(fields...)
			}
			names[name] = struct{}{}
		}
		watched := func(name string) bool { _, ok := names[name]; return len(names) == 0 || ok }
		connections := s.kube.resolver.mcpConnections.watch(r.Context(), access.namespace, func(conn *agentzv1alpha1.MCPConnection) bool {
			return watched(conn.Name)
		}, wake)
		sent := sentItems[gatewayapi.MCPConnectionSummary]{}
		return &stream{update: func(ctx context.Context, out sseWriter) (time.Duration, error) {
			var deleted []gatewayapi.MCPConnectionSummary
			for _, c := range connections.take() {
				if !c.deleted {
					continue
				}
				if item, ok := sent.forget(c.object.Name); ok {
					deleted = append(deleted, item)
				}
			}
			if len(deleted) > 0 {
				if err := out.send("DELETE", gatewayapi.WatchMCPConnectionsEvent{McpConnections: deleted}); err != nil {
					return 0, err
				}
			}
			conns, err := s.listMCPConnections(ctx, access.namespace)
			if err != nil {
				return 0, err
			}
			// A connection's status turns stale with time alone.
			var stale time.Duration
			for _, conn := range conns {
				if conn.Status.LastProbeTime == nil || !watched(conn.Name) {
					continue
				}
				wait := time.Until(conn.Status.LastProbeTime.Add(s.cfg.MCPProbeStaleAfter))
				if wait > 0 && (stale == 0 || wait < stale) {
					stale = wait
				}
			}
			items, err := s.mcpConnectionSummaries(ctx, access, conns, names)
			if err != nil {
				return 0, err
			}
			changed, err := sent.changed(items, func(item gatewayapi.MCPConnectionSummary) string { return item.Name })
			if err != nil || len(changed) == 0 {
				return stale, err
			}
			return stale, out.send("", gatewayapi.WatchMCPConnectionsEvent{McpConnections: changed})
		}}, nil
	})
}

// CreateMCPConnection handles POST /api/mcp-connection.
func (s *Service) CreateMCPConnection(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateMCPConnectionParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.resolveScopedAccess(r.Context(), workspaceID, "", authorization.OperationCreateMCPConnection)
	if apiErr != nil {
		if access.organizationID != "" && access.userID != "" {
			err := s.recordResourceEvent(r.Context(), access, "unknown", access.failureResult())
			if err != nil {
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
				return
			}
		}
		apiutil.WriteError(w, r, apiErr)
		return
	}
	ns := access.namespace

	var req gatewayapi.CreateMCPConnectionRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		err := s.recordResourceEvent(r.Context(), access, "unknown", gatewaydb.EventTrailResultFailed)
		if err != nil {
			apiutil.RecordRequestError(w, "internal_error", err)
		}
		return
	}

	name := strings.TrimSpace(req.Name)
	fields := validateMCPConnectionName(name, "name")
	if len(fields) > 0 {
		s.rejectResource(w, r, access, name, invalidRequest(fields...))
		return
	}

	conn := &agentzv1alpha1.MCPConnection{
		TypeMeta: metav1.TypeMeta{
			APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
			Kind:       "MCPConnection",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       ns,
			OwnerReferences: []metav1.OwnerReference{access.owner},
		},
	}

	spec, fields := mcpConnectionSpecFromRequest(req.Endpoint, &req.Auth)
	if len(fields) > 0 {
		s.rejectResource(w, r, access, name, invalidRequest(fields...))
		return
	}
	conn.Spec = spec
	conn.Spec.ResourceAudit = agentzv1alpha1.ResourceAudit{
		CreatedByUserID:      access.userID,
		LastModifiedByUserID: access.userID,
	}
	setMCPConnectionSecretRef(ns, name, &conn.Spec)

	mcpconnwebhook.ApplyDefaults(&conn.Spec)
	if err := mcpconnwebhook.Validate(conn); err != nil {
		err = s.recordResourceFailure(r.Context(), access, name, err)
		apiutil.WriteError(w, r, mcpAPIError(mapKubeHTTPError("create mcp connection", err)))
		return
	}
	if err := s.putMCPConnectionCredentials(r.Context(), conn.Spec, req.Credentials); err != nil {
		eventTrailErr := s.recordResourceEvent(r.Context(), access, name, gatewaydb.EventTrailResultFailed)
		if eventTrailErr != nil {
			err.Cause = errors.Join(err.Cause, eventTrailErr)
		}
		apiutil.WriteError(w, r, mcpAPIError(err))
		return
	}
	if err := s.kube.client.Create(r.Context(), conn); err != nil {
		delErr := s.deleteMCPConnectionCredentials(r.Context(), *conn)
		if delErr != nil {
			err = errors.Join(err, delErr)
		}
		err = s.recordResourceFailure(r.Context(), access, name, err)
		apiutil.WriteError(w, r, mcpAPIError(mapKubeHTTPError("create mcp connection", err)))
		return
	}
	if apiErr := s.recordResourceSuccess(r.Context(), access, name); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	actors, err := s.resourceActors(r.Context(), conn.Spec.CreatedByUserID, conn.Spec.LastModifiedByUserID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusCreated, s.mcpConnectionDetail(access, resourceScope(access.workspaceID), *conn, actors))
}

// ReauthenticateMCPConnection replaces credentials while preserving connection references.
func (s *Service) ReauthenticateMCPConnection(w http.ResponseWriter, r *http.Request, name gatewayapi.MCPConnectionNamePath, params gatewayapi.ReauthenticateMCPConnectionParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.resolveScopedAccess(r.Context(), workspaceID, name, authorization.OperationReauthenticateMCPConnection)
	result := gatewaydb.EventTrailResultFailed
	if apiErr != nil {
		result = access.failureResult()
	}
	defer func() {
		if access.organizationID == "" {
			return
		}
		err := s.recordResourceEvent(context.WithoutCancel(r.Context()), access, name, result)
		if err != nil {
			if result != gatewaydb.EventTrailResultSucceeded {
				apiutil.RecordRequestError(w, "internal_error", err)
				return
			}
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if result == gatewaydb.EventTrailResultSucceeded {
			w.WriteHeader(http.StatusNoContent)
		}
	}()
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.ReauthenticateMCPConnectionJSONRequestBody
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	conn := &agentzv1alpha1.MCPConnection{}
	err := s.kube.authorityReader().Get(r.Context(), ctrlclient.ObjectKey{Namespace: access.namespace, Name: name}, conn)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get MCP connection", err))
		return
	}
	if req.ResourceVersion != fmt.Sprintf("%s:%d", conn.UID, conn.Generation) {
		apiutil.WriteError(w, r, apiutil.Conflict("connection changed. Reload before retrying", nil))
		return
	}
	if conn.Spec.Auth == nil {
		apiutil.WriteError(w, r, apiutil.BadRequest("connection has no authentication", nil))
		return
	}
	oauth := req.Credentials.Oauth
	if oauth != nil && (oauth.AccessToken == nil || strings.TrimSpace(*oauth.AccessToken) == "") {
		apiutil.WriteError(w, r, apiutil.BadRequest("OAuth replacement requires an access token", nil))
		return
	}
	previous := conn.DeepCopy()
	setMCPConnectionSecretRef(conn.Namespace, conn.Name, &conn.Spec)
	apiErr = s.putMCPConnectionCredentials(r.Context(), conn.Spec, req.Credentials)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	conn.Spec.LastModifiedByUserID = access.userID
	// Status writes must not invalidate sign-in or race the final save.
	// Kubernetes generation changes on spec edits, including secret revisions.
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		latest := &agentzv1alpha1.MCPConnection{}
		err := s.kube.authorityReader().Get(r.Context(), ctrlclient.ObjectKeyFromObject(conn), latest)
		if err != nil {
			return err
		}
		if latest.UID != previous.UID || latest.Generation != previous.Generation {
			return apierrors.NewConflict(agentzv1alpha1.Resource("mcpconnections"), name, errors.New("connection changed"))
		}
		latest.Spec = conn.Spec
		return s.kube.client.Update(r.Context(), latest)
	})
	if err != nil {
		// An uncertain write may have activated this revision. Only clean up
		// authoritative rejections so a transport failure cannot delete it.
		if apierrors.IsConflict(err) || apierrors.IsInvalid(err) || apierrors.IsForbidden(err) {
			cleanupErr := s.deleteMCPConnectionCredentials(context.WithoutCancel(r.Context()), *conn)
			if cleanupErr != nil {
				slog.ErrorContext(r.Context(), "clean up rejected MCP credentials", "err", cleanupErr)
			}
		}
		apiutil.WriteError(w, r, mapKubeHTTPError("reauthenticate MCP connection", err))
		return
	}
	result = gatewaydb.EventTrailResultSucceeded
	err = s.deleteMCPConnectionCredentials(context.WithoutCancel(r.Context()), *previous)
	if err != nil {
		slog.ErrorContext(r.Context(), "delete superseded MCP credentials", "err", err)
	}
}

// GetMCPConnection handles GET /api/mcp-connection/{name}.
func (s *Service) GetMCPConnection(w http.ResponseWriter, r *http.Request, name gatewayapi.MCPConnectionNamePath, params gatewayapi.GetMCPConnectionParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.resolveScopedAccess(r.Context(), workspaceID, name, authorization.OperationGetMCPConnection)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	resourceScope := agentzv1alpha1.ResourceScope(params.Scope)
	ns, err := scope.SelectedNamespace(r.Context(), s.kube.client, access.namespace, scope.Selection{
		Scope: resourceScope,
		Kind:  agentzv1alpha1.OrganizationResourceKindMCPConnection,
		Name:  name,
	})
	if err != nil {
		apiutil.WriteError(w, r, &apiutil.APIError{
			Status:  http.StatusNotFound,
			Code:    "not_found",
			Message: "mcp connection not found",
		})
		return
	}
	conn, apiErr := s.getMCPConnection(r.Context(), ns, name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	actors, err := s.resourceActors(r.Context(), conn.Spec.CreatedByUserID, conn.Spec.LastModifiedByUserID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, s.mcpConnectionDetail(access, params.Scope, *conn, actors))
}

// DeleteMCPConnection handles DELETE /api/mcp-connection/{name}.
func (s *Service) DeleteMCPConnection(w http.ResponseWriter, r *http.Request, name gatewayapi.MCPConnectionNamePath, params gatewayapi.DeleteMCPConnectionParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.resolveScopedAccess(r.Context(), workspaceID, name, authorization.OperationDeleteMCPConnection)
	if apiErr != nil {
		if access.organizationID != "" && access.userID != "" {
			err := s.recordResourceEvent(r.Context(), access, name, access.failureResult())
			if err != nil {
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
				return
			}
		}
		apiutil.WriteError(w, r, apiErr)
		return
	}
	conn, apiErr := s.getMCPConnection(r.Context(), access.namespace, name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		err := s.recordResourceEvent(r.Context(), access, name, gatewaydb.EventTrailResultFailed)
		if err != nil {
			apiutil.RecordRequestError(w, "internal_error", err)
		}
		return
	}
	conflict, err := s.selectedOrganizationResourceConflict(r.Context(), access, agentzv1alpha1.OrganizationResourceKindMCPConnection, name)
	if err != nil || conflict != nil {
		eventTrailErr := s.recordResourceEvent(r.Context(), access, name, gatewaydb.EventTrailResultFailed)
		if err != nil || eventTrailErr != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(errors.Join(err, eventTrailErr)))
			return
		}
		apiutil.WriteError(w, r, conflict)
		return
	}

	referrers, err := s.referencingSandboxes(r.Context(), access.namespace, conn.Name)
	if err != nil {
		err = s.recordResourceFailure(r.Context(), access, name, err)
		writeMCPInternalError(w, r, fmt.Errorf("list sandbox references: %w", err))
		return
	}
	if len(referrers) > 0 {
		err := s.recordResourceEvent(r.Context(), access, name, gatewaydb.EventTrailResultFailed)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		apiutil.WriteError(w, r, apiutil.Conflict(
			"mcp connection is referenced by sandboxes: "+strings.Join(referrers, ", "),
			errBadRequest,
			gatewayapi.FieldError{
				Field:   "name",
				Message: "referenced by sandboxes: " + strings.Join(referrers, ", "),
			},
		))
		return
	}

	if err := s.kube.client.Delete(r.Context(), conn); err != nil {
		err = s.recordResourceFailure(r.Context(), access, name, err)
		apiutil.WriteError(w, r, mcpAPIError(mapKubeHTTPError("delete mcp connection", err)))
		return
	}
	if err := s.deleteMCPConnectionCredentials(r.Context(), *conn); err != nil {
		err = s.recordResourceFailure(r.Context(), access, name, err)
		apiutil.WriteError(w, r, mcpAPIError(mapOpenBaoError(err)))
		return
	}
	if err := s.waitForMCPConnectionDeletion(r.Context(), conn.Name); err != nil {
		err = s.recordResourceFailure(r.Context(), access, name, err)
		writeMCPInternalError(w, r, err)
		return
	}
	if apiErr := s.recordResourceSuccess(r.Context(), access, name); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) getMCPConnection(ctx context.Context, namespace, rawName string) (*agentzv1alpha1.MCPConnection, *apiutil.APIError) {
	name := strings.TrimSpace(rawName)
	fields := validateMCPConnectionName(name, "name")
	if len(fields) > 0 {
		return nil, invalidRequest(fields...)
	}

	conn := &agentzv1alpha1.MCPConnection{}
	key := ctrlclient.ObjectKey{Name: name, Namespace: namespace}
	if err := s.kube.client.Get(ctx, key, conn); err != nil {
		return nil, mcpAPIError(mapKubeHTTPError("get mcp connection", err))
	}
	return conn, nil
}

// listMCPConnections returns all MCPConnection resources in the service
// namespace.
func (s *Service) listMCPConnections(ctx context.Context, namespace string) ([]agentzv1alpha1.MCPConnection, error) {
	list := &agentzv1alpha1.MCPConnectionList{}
	if err := s.kube.client.List(ctx, list, ctrlclient.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("list mcp connections: %w", err)
	}
	return list.Items, nil
}

func (s *Service) listMCPConnectionSummaries(ctx context.Context, access resourceAccess, names map[string]struct{}) ([]gatewayapi.MCPConnectionSummary, error) {
	items, err := s.listMCPConnections(ctx, access.namespace)
	if err != nil {
		return nil, err
	}

	return s.mcpConnectionSummaries(ctx, access, items, names)
}

func (s *Service) mcpConnectionSummaries(ctx context.Context, access resourceAccess, items []agentzv1alpha1.MCPConnection, names map[string]struct{}) ([]gatewayapi.MCPConnectionSummary, error) {
	connections := make([]agentzv1alpha1.MCPConnection, 0, len(items))
	userIDs := make([]string, 0, len(items)*2)
	for _, conn := range items {
		if _, ok := names[conn.Name]; len(names) > 0 && !ok {
			continue
		}
		connections = append(connections, conn)
		userIDs = append(userIDs, conn.Spec.CreatedByUserID, conn.Spec.LastModifiedByUserID)
	}
	actors, err := s.resourceActors(ctx, userIDs...)
	if err != nil {
		return nil, err
	}

	summaries := make([]gatewayapi.MCPConnectionSummary, 0, len(connections))
	for _, conn := range connections {
		summaries = append(summaries, s.mcpConnectionSummary(access, conn, actors))
	}
	slices.SortFunc(summaries, func(a, b gatewayapi.MCPConnectionSummary) int {
		return strings.Compare(a.Name, b.Name)
	})
	return summaries, nil
}

func (s *Service) mcpConnectionSummary(access resourceAccess, conn agentzv1alpha1.MCPConnection, actors map[string]gatewayapi.ResourceActor) gatewayapi.MCPConnectionSummary {
	status, reason, message := s.mcpConnectionStatus(conn)
	return gatewayapi.MCPConnectionSummary{
		Scope:            resourceScope(access.workspaceID),
		CanDelete:        mcpCanMutate(access, conn, authorization.OperationDeleteMCPConnection),
		Name:             conn.Name,
		AuthMode:         conn.Status.AuthMode,
		EndpointUrl:      conn.Spec.Endpoint.URL,
		CreatedAt:        conn.CreationTimestamp.Time,
		Status:           status,
		Reason:           reason,
		Message:          message,
		ToolCatalogReady: conn.Status.ToolCatalogReady,
		ToolCount:        int64(len(conn.Status.Tools)),
		CreatedBy:        actors[conn.Spec.CreatedByUserID],
		LastModifiedBy:   actors[conn.Spec.LastModifiedByUserID],
	}
}

func (s *Service) mcpConnectionDetail(access resourceAccess, scope gatewayapi.ResourceScope, conn agentzv1alpha1.MCPConnection, actors map[string]gatewayapi.ResourceActor) gatewayapi.MCPConnectionDetail {
	headers := map[string]string{}
	maps.Copy(headers, conn.Spec.Endpoint.Headers)

	endpoint := gatewayapi.MCPConnectionEndpoint{
		Url:                conn.Spec.Endpoint.URL,
		InsecureSkipVerify: conn.Spec.Endpoint.InsecureSkipVerify,
		Headers:            headers,
	}
	if conn.Spec.Endpoint.Timeout != nil {
		timeout := conn.Spec.Endpoint.Timeout.Duration.String()
		endpoint.Timeout = &timeout
	}

	auth := gatewayapi.MCPConnectionAuth{}
	if conn.Spec.Auth != nil && conn.Spec.Auth.Bearer != nil {
		auth.Bearer = &gatewayapi.MCPConnectionBearerAuth{
			Location: authLocationToResponse(conn.Spec.Auth.Bearer.Location),
		}
	}
	if conn.Spec.Auth != nil && conn.Spec.Auth.OAuth != nil {
		auth.Oauth = &gatewayapi.MCPConnectionOAuthAuth{
			Location: authLocationToResponse(conn.Spec.Auth.OAuth.Location),
		}
		if conn.Spec.Auth.OAuth.Issuer != "" {
			value := conn.Spec.Auth.OAuth.Issuer
			auth.Oauth.Issuer = &value
		}
		if conn.Spec.Auth.OAuth.AuthorizationEndpoint != "" {
			value := conn.Spec.Auth.OAuth.AuthorizationEndpoint
			auth.Oauth.AuthorizationEndpoint = &value
		}
		if conn.Spec.Auth.OAuth.TokenEndpoint != "" {
			value := conn.Spec.Auth.OAuth.TokenEndpoint
			auth.Oauth.TokenEndpoint = &value
		}
		if conn.Spec.Auth.OAuth.RegistrationEndpoint != "" {
			value := conn.Spec.Auth.OAuth.RegistrationEndpoint
			auth.Oauth.RegistrationEndpoint = &value
		}
		if conn.Spec.Auth.OAuth.Resource != "" {
			value := conn.Spec.Auth.OAuth.Resource
			auth.Oauth.Resource = &value
		}
		if len(conn.Spec.Auth.OAuth.Scopes) > 0 {
			scopes := append([]string{}, conn.Spec.Auth.OAuth.Scopes...)
			auth.Oauth.Scopes = &scopes
		}
	}

	status, reason, message := s.mcpConnectionStatus(conn)
	tools := make([]gatewayapi.MCPConnectionTool, 0, len(conn.Status.Tools))
	for _, tool := range conn.Status.Tools {
		tools = append(tools, gatewayapi.MCPConnectionTool{Name: tool.Name})
	}
	ownScope := scope == resourceScope(access.workspaceID)
	return gatewayapi.MCPConnectionDetail{
		Scope:             scope,
		ResourceVersion:   fmt.Sprintf("%s:%d", conn.UID, conn.Generation),
		CanReauthenticate: ownScope && mcpCanMutate(access, conn, authorization.OperationReauthenticateMCPConnection),
		CanDelete:         ownScope && mcpCanMutate(access, conn, authorization.OperationDeleteMCPConnection),
		Name:              conn.Name,
		CreatedAt:         conn.CreationTimestamp.Time,
		Endpoint:          endpoint,
		Auth:              auth,
		Status:            status,
		Reason:            reason,
		Message:           message,
		ToolCatalogReady:  conn.Status.ToolCatalogReady,
		Tools:             tools,
		CreatedBy:         actors[conn.Spec.CreatedByUserID],
		LastModifiedBy:    actors[conn.Spec.LastModifiedByUserID],
	}
}

func mcpCanMutate(access resourceAccess, conn agentzv1alpha1.MCPConnection, operation authorization.Operation) bool {
	scope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	if access.effective.Allows(scope, operation) {
		return true
	}
	return conn.Spec.CreatedByUserID == access.userID &&
		access.effective.Allows(scope, authorization.OperationCreateMCPConnection)
}

func (s *Service) mcpConnectionStatus(conn agentzv1alpha1.MCPConnection) (gatewayapi.MCPConnectionLifecycle, gatewayapi.MCPConnectionReason, string) {
	accepted := apimeta.FindStatusCondition(conn.Status.Conditions, internalmcp.ConditionAccepted)
	degraded := apimeta.FindStatusCondition(conn.Status.Conditions, internalmcp.ConditionDegraded)
	probeHealthy := apimeta.FindStatusCondition(conn.Status.Conditions, internalmcp.ConditionProbeHealthy)
	unreachable := apimeta.FindStatusCondition(conn.Status.Conditions, internalmcp.ConditionConnectionUnreachable)
	credentialsInvalid := apimeta.FindStatusCondition(conn.Status.Conditions, internalmcp.ConditionCredentialsInvalid)
	protocolError := apimeta.FindStatusCondition(conn.Status.Conditions, internalmcp.ConditionProtocolError)

	stateDegraded := conn.Status.State == agentzv1alpha1.MCPConnectionStateDegraded
	notAccepted := accepted != nil && accepted.Status == metav1.ConditionFalse
	conditionDegraded := degraded != nil && degraded.Status == metav1.ConditionTrue
	if stateDegraded || notAccepted || conditionDegraded {
		message := statusConditionMessage(mcpInternalErrorMessage, degraded, accepted)
		return gatewayapi.MCPConnectionLifecycleError, gatewayapi.MCPConnectionReasonInternalError, message
	}
	if conn.Status.LastProbeTime == nil {
		message := statusConditionMessage("Status check pending", probeHealthy, accepted)
		return gatewayapi.MCPConnectionLifecycleAccepted, gatewayapi.MCPConnectionReasonProbePending, message
	}
	probeStale := time.Since(conn.Status.LastProbeTime.Time) > s.cfg.MCPProbeStaleAfter
	probePending := probeHealthy == nil || probeHealthy.Status == metav1.ConditionUnknown
	if probeStale || probePending {
		message := statusConditionMessage("Status check pending", probeHealthy, accepted)
		return gatewayapi.MCPConnectionLifecycleAccepted, gatewayapi.MCPConnectionReasonProbePending, message
	}

	if probeHealthy.Status == metav1.ConditionTrue {
		message := statusConditionMessage("Ready", probeHealthy, accepted)
		return gatewayapi.MCPConnectionLifecycleReady, gatewayapi.MCPConnectionReasonReady, message
	}

	switch {
	case unreachable != nil && unreachable.Status == metav1.ConditionTrue:
		message := statusConditionMessage("Server unreachable", unreachable, probeHealthy)
		return gatewayapi.MCPConnectionLifecycleError, gatewayapi.MCPConnectionReasonUnreachable, message
	case credentialsInvalid != nil && credentialsInvalid.Status == metav1.ConditionTrue:
		message := statusConditionMessage("Credentials invalid", credentialsInvalid, probeHealthy)
		return gatewayapi.MCPConnectionLifecycleError, gatewayapi.MCPConnectionReasonInvalidCredentials, message
	case protocolError != nil && protocolError.Status == metav1.ConditionTrue:
		message := statusConditionMessage("Protocol error", protocolError, probeHealthy)
		return gatewayapi.MCPConnectionLifecycleError, gatewayapi.MCPConnectionReasonProtocolError, message
	default:
		return gatewayapi.MCPConnectionLifecycleError, gatewayapi.MCPConnectionReasonInternalError, mcpInternalErrorMessage
	}
}

func statusConditionMessage(fallback string, conditions ...*metav1.Condition) string {
	for _, cond := range conditions {
		if cond == nil {
			continue
		}
		message := strings.TrimSpace(cond.Message)
		if message != "" {
			return message
		}
	}

	return fallback
}

func (s *Service) waitForMCPConnectionDeletion(ctx context.Context, name string) error {
	ns, err := tenantNamespace(ctx)
	if err != nil {
		return err
	}

	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		conn := &agentzv1alpha1.MCPConnection{}
		key := ctrlclient.ObjectKey{Namespace: ns, Name: name}
		err := s.kube.client.Get(ctx, key, conn)
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("wait for mcp connection deletion: %w", err)
		}

		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for mcp connection deletion: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func writeMCPInternalError(w http.ResponseWriter, r *http.Request, err error) {
	apiutil.WriteError(w, r, apiutil.Internal(mcpInternalErrorMessage, err))
}

func mcpConnectionSpecFromRequest(endpoint gatewayapi.MCPConnectionEndpoint, auth *gatewayapi.MCPConnectionAuth) (agentzv1alpha1.MCPConnectionSpec, []gatewayapi.FieldError) {
	spec := agentzv1alpha1.MCPConnectionSpec{
		Endpoint: agentzv1alpha1.MCPConnectionEndpoint{
			URL:                strings.TrimSpace(endpoint.Url),
			InsecureSkipVerify: endpoint.InsecureSkipVerify,
			Headers:            map[string]string{},
		},
	}
	if endpoint.Timeout != nil {
		duration, err := time.ParseDuration(strings.TrimSpace(*endpoint.Timeout))
		if err != nil {
			return spec, []gatewayapi.FieldError{{Field: "endpoint.timeout", Message: "must be a valid duration"}}
		}
		spec.Endpoint.Timeout = &metav1.Duration{Duration: duration}
	}
	maps.Copy(spec.Endpoint.Headers, endpoint.Headers)

	if auth == nil {
		return spec, nil
	}

	spec.Auth = &agentzv1alpha1.MCPConnectionAuth{}
	if auth.Bearer != nil {
		spec.Auth.Bearer = &agentzv1alpha1.MCPConnectionBearerAuth{
			Location: authLocationFromRequest(auth.Bearer.Location),
		}
	}
	if auth.Oauth != nil {
		spec.Auth.OAuth = &agentzv1alpha1.MCPConnectionOAuthAuth{
			Location: authLocationFromRequest(auth.Oauth.Location),
		}
		if auth.Oauth.Issuer != nil {
			spec.Auth.OAuth.Issuer = strings.TrimSpace(*auth.Oauth.Issuer)
		}
		if auth.Oauth.AuthorizationEndpoint != nil {
			spec.Auth.OAuth.AuthorizationEndpoint = strings.TrimSpace(*auth.Oauth.AuthorizationEndpoint)
		}
		if auth.Oauth.TokenEndpoint != nil {
			spec.Auth.OAuth.TokenEndpoint = strings.TrimSpace(*auth.Oauth.TokenEndpoint)
		}
		if auth.Oauth.RegistrationEndpoint != nil {
			spec.Auth.OAuth.RegistrationEndpoint = strings.TrimSpace(*auth.Oauth.RegistrationEndpoint)
		}
		if auth.Oauth.Resource != nil {
			spec.Auth.OAuth.Resource = strings.TrimSpace(*auth.Oauth.Resource)
		}
		if auth.Oauth.Scopes != nil {
			spec.Auth.OAuth.Scopes = append([]string{}, (*auth.Oauth.Scopes)...)
		}
	}
	if spec.Auth.Bearer == nil && spec.Auth.OAuth == nil {
		spec.Auth = nil
	}
	return spec, nil
}

func authLocationFromRequest(location *gatewayapi.MCPConnectionAuthLocation) *agentzv1alpha1.MCPConnectionAuthLocation {
	if location == nil {
		return nil
	}

	out := &agentzv1alpha1.MCPConnectionAuthLocation{}
	if location.Header != nil {
		out.Header = &agentzv1alpha1.MCPConnectionHeaderLocation{
			Name: strings.TrimSpace(location.Header.Name),
		}
		if location.Header.Prefix != nil {
			prefix := strings.TrimSpace(*location.Header.Prefix)
			out.Header.Prefix = &prefix
		}
	}
	if location.QueryParameter != nil {
		out.QueryParameter = &agentzv1alpha1.MCPConnectionQueryParameterLocation{
			Name: strings.TrimSpace(location.QueryParameter.Name),
		}
	}
	if location.Cookie != nil {
		out.Cookie = &agentzv1alpha1.MCPConnectionCookieLocation{
			Name: strings.TrimSpace(location.Cookie.Name),
		}
	}
	return out
}

func authLocationToResponse(location *agentzv1alpha1.MCPConnectionAuthLocation) *gatewayapi.MCPConnectionAuthLocation {
	if location == nil {
		return nil
	}

	out := &gatewayapi.MCPConnectionAuthLocation{}
	if location.Header != nil {
		out.Header = &gatewayapi.MCPConnectionHeaderLocation{Name: location.Header.Name}
		if location.Header.Prefix != nil {
			prefix := *location.Header.Prefix
			out.Header.Prefix = &prefix
		}
	}
	if location.QueryParameter != nil {
		out.QueryParameter = &gatewayapi.MCPConnectionQueryParameterLocation{
			Name: location.QueryParameter.Name,
		}
	}
	if location.Cookie != nil {
		out.Cookie = &gatewayapi.MCPConnectionCookieLocation{Name: location.Cookie.Name}
	}
	return out
}

func validateMCPConnectionName(name string, fieldName string) []gatewayapi.FieldError {
	fields := []gatewayapi.FieldError{}
	if name == "" {
		return append(fields, gatewayapi.FieldError{Field: fieldName, Message: "required"})
	}
	if len(name) > 32 {
		fields = append(fields, gatewayapi.FieldError{
			Field:   fieldName,
			Message: "must be at most 32 characters",
		})
	}
	for _, msg := range validation.IsDNS1123Label(name) {
		fields = append(fields, gatewayapi.FieldError{Field: fieldName, Message: msg})
	}
	return fields
}

func (s *Service) referencingSandboxes(ctx context.Context, namespace, connectionName string) ([]string, error) {
	var sandboxList agentzv1alpha1.SandboxList
	if err := s.kube.client.List(ctx, &sandboxList, ctrlclient.InNamespace(namespace)); err != nil {
		return nil, err
	}

	referrers := []string{}
	for _, sandbox := range sandboxList.Items {
		for _, ref := range sandbox.Spec.MCPConnectionRefs {
			if ref.Name != connectionName {
				continue
			}
			referrers = append(referrers, sandbox.Name)
			break
		}
	}
	slices.Sort(referrers)
	return referrers, nil
}

func (s *Service) putMCPConnectionSecret(ctx context.Context, ref agentzv1alpha1.MCPConnectionSecretRef, record any) error {
	encoded, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("marshal mcp connection secret: %w", err)
	}

	data := map[string]any{ref.Key: string(encoded)}
	_, err = s.baoKV.Put(ctx, ref.Path, data)
	return err
}

func (s *Service) putMCPConnectionCredentials(ctx context.Context, spec agentzv1alpha1.MCPConnectionSpec, req gatewayapi.MCPConnectionCredentials) *apiutil.APIError {
	if spec.Auth == nil {
		if req.Bearer == nil && req.Oauth == nil {
			return nil
		}
		return invalidRequest(gatewayapi.FieldError{Field: "credentials", Message: "credentials require an auth mode"})
	}

	now := time.Now().UTC()
	switch {
	case req.Bearer != nil && req.Oauth == nil:
		if spec.Auth.Bearer == nil || spec.Auth.Bearer.SecretRef == nil {
			return invalidRequest(gatewayapi.FieldError{Field: "credentials.bearer", Message: "bearer credentials do not match auth mode"})
		}

		token := strings.TrimSpace(req.Bearer.Token)
		if token == "" {
			return invalidRequest(gatewayapi.FieldError{Field: "credentials.bearer.token", Message: "required"})
		}

		record := internalmcp.BearerSecretRecord{Token: token, UpdatedAt: now}
		if err := s.putMCPConnectionSecret(ctx, *spec.Auth.Bearer.SecretRef, record); err != nil {
			return mapOpenBaoError(err)
		}
		return nil
	case req.Oauth != nil && req.Bearer == nil:
		if spec.Auth.OAuth == nil || spec.Auth.OAuth.SecretRef == nil {
			return invalidRequest(gatewayapi.FieldError{Field: "credentials.oauth", Message: "oauth credentials do not match auth mode"})
		}

		record := internalmcp.OAuthSecretRecord{Record: internaloauth.Record{UpdatedAt: now}}
		if req.Oauth.ClientId != nil {
			record.ClientID = strings.TrimSpace(*req.Oauth.ClientId)
		}
		if req.Oauth.ClientSecret != nil {
			record.ClientSecret = *req.Oauth.ClientSecret
		}
		if req.Oauth.Scopes != nil {
			record.Scopes = append([]string{}, (*req.Oauth.Scopes)...)
		}
		if req.Oauth.Registration != nil {
			record.Registration = make(map[string]any, len(*req.Oauth.Registration))
			for key, value := range *req.Oauth.Registration {
				record.Registration[key] = value
			}
		}
		if req.Oauth.Revocation != nil {
			record.Revocation = make(map[string]any, len(*req.Oauth.Revocation))
			for key, value := range *req.Oauth.Revocation {
				record.Revocation[key] = value
			}
		}

		token := oauth2.Token{}
		if req.Oauth.AccessToken != nil {
			token.AccessToken = *req.Oauth.AccessToken
		}
		if req.Oauth.TokenType != nil {
			token.TokenType = strings.TrimSpace(*req.Oauth.TokenType)
		}
		if req.Oauth.RefreshToken != nil {
			token.RefreshToken = *req.Oauth.RefreshToken
		}
		if req.Oauth.ExpiresAt != nil {
			token.Expiry = req.Oauth.ExpiresAt.UTC()
		}
		hasToken := token.AccessToken != "" || token.RefreshToken != ""
		hasMetadata := token.TokenType != "" || !token.Expiry.IsZero()
		if hasToken || hasMetadata {
			record.Token = &token
		}

		if err := s.putMCPConnectionSecret(ctx, *spec.Auth.OAuth.SecretRef, record); err != nil {
			return mapOpenBaoError(err)
		}
		return nil
	default:
		return invalidRequest(gatewayapi.FieldError{Field: "credentials", Message: "exactly one credential payload must be set"})
	}
}

// setMCPConnectionSecretRef points the credentials at a new revision, so
// writing them never touches another connection's or revision's credentials.
// A retried create that loses to an existing connection deletes only its own.
func setMCPConnectionSecretRef(namespace, name string, spec *agentzv1alpha1.MCPConnectionSpec) {
	if spec.Auth == nil {
		return
	}
	ref := &agentzv1alpha1.MCPConnectionSecretRef{
		Path: internalmcp.SecretPath(namespace, name) + "/" + uuid.NewString(),
		Key:  internalmcp.SecretRecordKey,
	}
	if spec.Auth.Bearer != nil {
		spec.Auth.Bearer.SecretRef = ref
	}
	if spec.Auth.OAuth != nil {
		spec.Auth.OAuth.SecretRef = ref
	}
}

func (s *Service) deleteMCPConnectionCredentials(ctx context.Context, conn agentzv1alpha1.MCPConnection) error {
	if conn.Spec.Auth == nil {
		return nil
	}
	if conn.Spec.Auth.Bearer != nil && conn.Spec.Auth.Bearer.SecretRef != nil {
		return s.deleteMCPConnectionSecret(ctx, *conn.Spec.Auth.Bearer.SecretRef)
	}
	if conn.Spec.Auth.OAuth != nil && conn.Spec.Auth.OAuth.SecretRef != nil {
		return s.deleteMCPConnectionSecret(ctx, *conn.Spec.Auth.OAuth.SecretRef)
	}
	return nil
}

func (s *Service) deleteMCPConnectionSecret(ctx context.Context, ref agentzv1alpha1.MCPConnectionSecretRef) error {
	err := s.baoKV.DeleteMetadata(ctx, ref.Path)
	if err != nil && !errors.Is(err, baoapi.ErrSecretNotFound) {
		return err
	}
	return nil
}
