package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/utils/ptr"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	internalmcp "github.com/accuknox/agentz/internal/mcp"
	internaloauth "github.com/accuknox/agentz/internal/oauth"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	"github.com/accuknox/agentz/internal/scope"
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
	access, apiErr := s.mcpAccess(r.Context(), workspaceID, "", authorization.OperationListMCPConnections)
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

	list := func(scope resourceAccess, selected map[string]struct{}) ([]gatewayapi.MCPConnectionSummary, error) {
		if scope.installationID != "" {
			return s.listWorkerMCPConnections(r.Context(), scope, selected)
		}
		connections, err := s.listMCPConnections(r.Context(), scope.namespace)
		if err != nil {
			return nil, err
		}
		return s.mcpConnectionSummaries(r.Context(), scope, connections, selected)
	}
	readOnly := func(item *gatewayapi.MCPConnectionSummary) { item.CanDelete = false }
	items, err := listScopedWithInherited(r.Context(), s, access, agentzv1alpha1.OrganizationResourceKindMCPConnection, list, readOnly)
	if err != nil && access.installationID != "" {
		if ptr.Deref(params.AllowSummary, false) {
			s.mcpSummaries(w, r, access, offset, limit)
			return
		}
		apiutil.WriteError(w, r, configurationError(err))
		return
	}
	if err != nil {
		writeMCPInternalError(w, r, err)
		return
	}
	byCreatedAt := ptr.Deref(params.SortBy, "") == gatewayapi.ListMCPConnectionsParamsSortByResourceSortCreatedAt
	descending := ptr.Deref(params.SortOrder, "") == gatewayapi.ListMCPConnectionsParamsSortOrderDesc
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
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListMCPConnectionsResponse{
		McpConnections: page,
		NextPageToken:  next,
	})
}

// WatchMCPConnections handles POST /api/mcp-connection/watch.
func (s *Service) WatchMCPConnections(w http.ResponseWriter, r *http.Request, params gatewayapi.WatchMCPConnectionsParams) {
	s.serveStream(w, r, func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError) {
		workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
		access, apiErr := s.mcpAccess(r.Context(), workspaceID, "", authorization.OperationWatchMCPConnections)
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
		watched := func(name string) bool {
			_, ok := names[name]
			return len(names) == 0 || ok
		}
		var sent sentItems[gatewayapi.MCPConnectionSummary]
		send := func(out sseWriter, items []gatewayapi.MCPConnectionSummary) error {
			return sent.sendChanges(out, items,
				func(item gatewayapi.MCPConnectionSummary) string { return item.Name },
				func(rows []gatewayapi.MCPConnectionSummary) any {
					return gatewayapi.WatchMCPConnectionsEvent{McpConnections: rows}
				},
			)
		}
		if access.installationID != "" {
			return &stream{
				update: func(ctx context.Context, out sseWriter) (time.Duration, error) {
					var selected map[string]struct{}
					if len(names) > 0 {
						selected = names
					}
					items, err := s.listWorkerMCPConnections(ctx, access, selected)
					if err != nil {
						return 0, err
					}
					refresh := mcpSteadyStatusRefresh
					pending := slices.ContainsFunc(items, func(item gatewayapi.MCPConnectionSummary) bool {
						return item.Status == gatewayapi.MCPConnectionLifecycleAccepted || item.Credential != nil
					})
					if pending {
						refresh = mcpStatusRefresh
					}
					return refresh, send(out, items)
				},
			}, nil
		}
		match := func(conn *agentzv1alpha1.MCPConnection) bool { return watched(conn.Name) }
		s.kube.resolver.mcpConnections.notify(r.Context(), access.namespace, match, wake)
		update := func(ctx context.Context, out sseWriter) (time.Duration, error) {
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
			return stale, send(out, items)
		}
		return &stream{update: update}, nil
	})
}

// CreateMCPConnection handles POST /api/mcp-connection.
func (s *Service) CreateMCPConnection(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateMCPConnectionParams) {
	var req gatewayapi.CreateMCPConnectionRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	name := strings.TrimSpace(req.Name)
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.mcpAccess(r.Context(), workspaceID, "", authorization.OperationCreateMCPConnection)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	fields := validateMCPConnectionName(name, "name")
	spec, invalid := mcpConnectionSpecFromRequest(req.Endpoint, &req.Auth)
	fields = append(fields, invalid...)
	if len(fields) > 0 {
		s.rejectResource(w, r, access, name, invalidRequest(fields...))
		return
	}
	hasCredential := req.Credentials.Bearer != nil || req.Credentials.Oauth != nil
	if access.installationID != "" && (hasCredential || spec.Auth != nil) {
		s.rejectResource(w, r, access, name, errMCPEncryptionRequired)
		return
	}
	credential, apiErr := mcpCredentialFromRequest(access.namespace, name, params.IdempotencyKey, spec, req.Credentials)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	data, err := json.Marshal(spec)
	if err != nil {
		s.rejectResource(w, r, access, name, apiutil.RequestFailed(err))
		return
	}
	conn, apiErr := s.saveMCPConnection(
		r.Context(), access, name, params.IdempotencyKey, "", &pb.MCPConnectionWrite{SpecJson: data}, credential,
	)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	actors, err := s.resourceActors(r.Context(), conn.Spec.CreatedByUserID, conn.Spec.LastModifiedByUserID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusCreated, s.mcpConnectionDetail(access, resourceScope(access.workspaceID), conn, actors))
}

// ReauthenticateMCPConnection replaces a Hosted connection's credentials.
func (s *Service) ReauthenticateMCPConnection(w http.ResponseWriter, r *http.Request, name gatewayapi.MCPConnectionNamePath, params gatewayapi.ReauthenticateMCPConnectionParams) {
	var req gatewayapi.ReauthenticateMCPConnectionJSONRequestBody
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.mcpAccess(r.Context(), workspaceID, name, authorization.OperationReauthenticateMCPConnection)
	if apiErr == nil && access.installationID != "" {
		apiErr = errMCPEncryptionRequired
	}
	if apiErr == nil && params.IfMatch == "" {
		apiErr = configurationConflict()
	}
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	current, _, err := s.readMCPConnection(r.Context(), access, name)
	if err != nil {
		s.rejectResource(w, r, access, name, configurationError(err))
		return
	}
	if current.Spec.Auth == nil {
		s.rejectResource(w, r, access, name, apiutil.BadRequest("connection has no authentication", nil))
		return
	}
	oauth := req.Credentials.Oauth
	if oauth != nil && strings.TrimSpace(ptr.Deref(oauth.AccessToken, "")) == "" {
		s.rejectResource(w, r, access, name, apiutil.BadRequest("OAuth replacement requires an access token", nil))
		return
	}
	credential, apiErr := mcpCredentialFromRequest(access.namespace, name, params.IdempotencyKey, current.Spec, req.Credentials)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	_, apiErr = s.saveMCPConnection(r.Context(), access, name, params.IdempotencyKey, params.IfMatch, &pb.MCPConnectionWrite{}, credential)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// GetMCPConnection handles GET /api/mcp-connection/{name}.
func (s *Service) GetMCPConnection(w http.ResponseWriter, r *http.Request, name gatewayapi.MCPConnectionNamePath, params gatewayapi.GetMCPConnectionParams) {
	workspaceID := ptr.Deref(params.XAgentZWorkspaceID, "")
	access, apiErr := s.mcpAccess(r.Context(), workspaceID, name, authorization.OperationGetMCPConnection)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	read := s.getHostedMCPConnection
	if access.installationID != "" {
		read = s.getWorkerMCPConnection
	}
	conn, credential, apiErr := read(r.Context(), access, params.Scope, name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	actors, err := s.resourceActors(r.Context(), conn.Spec.CreatedByUserID, conn.Spec.LastModifiedByUserID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	detail := s.mcpConnectionDetail(access, params.Scope, conn, actors)
	detail.Credential = credential
	apiutil.WriteJSON(w, http.StatusOK, detail)
}

func (s *Service) getHostedMCPConnection(ctx context.Context, access resourceAccess, from gatewayapi.ResourceScope, name string) (agentzv1alpha1.MCPConnection, *gatewayapi.Credential, *apiutil.APIError) {
	ns, err := scope.SelectedNamespace(ctx, s.kube.client, access.namespace, scope.Selection{
		Scope: agentzv1alpha1.ResourceScope(from),
		Kind:  agentzv1alpha1.OrganizationResourceKindMCPConnection,
		Name:  name,
	})
	if err != nil {
		return agentzv1alpha1.MCPConnection{}, nil, apiutil.NotFound("mcp connection not found", err)
	}
	conn, apiErr := s.getMCPConnection(ctx, ns, name)
	if apiErr != nil {
		return agentzv1alpha1.MCPConnection{}, nil, apiErr
	}
	return *conn, nil, nil
}

func (s *Service) getWorkerMCPConnection(ctx context.Context, access resourceAccess, from gatewayapi.ResourceScope, name string) (agentzv1alpha1.MCPConnection, *gatewayapi.Credential, *apiutil.APIError) {
	var zero agentzv1alpha1.MCPConnection
	owner := access
	if from != resourceScope(access.workspaceID) {
		selected, err := s.selectedOrganizationResourceNames(
			ctx, access.workspaceID, access.organizationID, agentzv1alpha1.OrganizationResourceKindMCPConnection,
		)
		if err != nil {
			return zero, nil, apiutil.RequestFailed(err)
		}
		if _, ok := selected[name]; !ok {
			return zero, nil, apiutil.NotFound("mcp connection not found", errors.New("not selected by the Workspace"))
		}
		owner.workspaceID = ""
	}
	conn, _, err := s.readMCPConnection(ctx, owner, name)
	if err != nil {
		return zero, nil, configurationError(err)
	}
	rows, err := s.mcpCredentials(ctx, owner)
	if err != nil {
		return zero, nil, apiutil.RequestFailed(err)
	}
	resourceID := conn.Annotations[configuration.ResourceID]
	if row, ok := pendingCredentials(rows)[resourceID]; ok {
		return conn, new(mcpCredentialView(row)), nil
	}
	active := slices.IndexFunc(rows, func(row gatewaydb.GatewayListCredentialsRow) bool { return row.ResourceID.String() == resourceID })
	if active < 0 {
		return conn, nil, nil
	}
	return conn, new(mcpCredentialView(rows[active])), nil
}

// DeleteMCPConnection handles DELETE /api/mcp-connection/{name}.
func (s *Service) DeleteMCPConnection(w http.ResponseWriter, r *http.Request, name gatewayapi.MCPConnectionNamePath, params gatewayapi.DeleteMCPConnectionParams) {
	ctx := r.Context()
	access, apiErr := s.mcpAccess(ctx, ptr.Deref(params.XAgentZWorkspaceID, ""), name, authorization.OperationDeleteMCPConnection)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	if fields := validateMCPConnectionName(name, "name"); len(fields) > 0 {
		s.rejectResource(w, r, access, name, invalidRequest(fields...))
		return
	}
	// A disconnected cluster keeps the connection until nothing there uses it.
	conn, sandboxes, err := s.readMCPConnection(ctx, access, name)
	if err == nil && len(sandboxes) > 0 {
		used := strings.Join(sandboxes, ", ")
		field := gatewayapi.FieldError{
			Field:   "name",
			Message: "referenced by sandboxes: " + used,
		}
		s.rejectResource(w, r, access, name, apiutil.Conflict("mcp connection is referenced by sandboxes: "+used, errBadRequest, field))
		return
	}
	// Withdrawing the credential cannot be undone, so a stale request must stop
	// here. One accepted earlier stands, whatever has the name by now.
	if err == nil && access.installationID != "" && configuration.Revision(&conn) != params.IfMatch {
		_, err := s.db.queries.ConfigurationAttempt(ctx, params.IdempotencyKey)
		if errors.Is(err, pgx.ErrNoRows) {
			s.rejectResource(w, r, access, name, configurationConflict())
			return
		}
		if err != nil {
			s.rejectResource(w, r, access, name, apiutil.RequestFailed(err))
			return
		}
	}
	row, apiErr := s.reserveConfigurationDelete(ctx, access, mcpKind, name, params.IdempotencyKey, params.IfMatch)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	apiErr = s.awaitMCPRemoval(ctx, access, row)
	if apiErr != nil && apiErr.Status == http.StatusServiceUnavailable {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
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
	if configuration.Staged(conn) {
		return nil, apiutil.NotFound("mcp connection not found", errors.New("the connection is not active"))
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
	return slices.DeleteFunc(list.Items, func(conn agentzv1alpha1.MCPConnection) bool {
		return !configuration.Live(&conn)
	}), nil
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
		Revision:         configuration.Revision(&conn),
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
			auth.Oauth.Scopes = new(slices.Clone(conn.Spec.Auth.OAuth.Scopes))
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
		Revision:          configuration.Revision(&conn),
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
	if access.allows(operation) {
		return true
	}
	return conn.Spec.CreatedByUserID == access.userID &&
		access.allows(authorization.OperationCreateMCPConnection)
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
		return gatewayapi.MCPConnectionLifecycleError, gatewayapi.MCPConnectionReasonInternalError, mcpInternalErrorMessage
	}
	if conn.Status.LastProbeTime == nil {
		message := statusConditionMessage("Status check pending", probeHealthy)
		return gatewayapi.MCPConnectionLifecycleAccepted, gatewayapi.MCPConnectionReasonProbePending, message
	}
	probeStale := time.Since(conn.Status.LastProbeTime.Time) > s.cfg.MCPProbeStaleAfter
	// A result for an earlier credential says nothing about the current one.
	probePending := probeHealthy == nil || probeHealthy.Status == metav1.ConditionUnknown ||
		probeHealthy.ObservedGeneration != conn.Generation
	if probeStale || probePending {
		message := statusConditionMessage("Status check pending", probeHealthy)
		return gatewayapi.MCPConnectionLifecycleAccepted, gatewayapi.MCPConnectionReasonProbePending, message
	}

	if probeHealthy.Status == metav1.ConditionTrue {
		return gatewayapi.MCPConnectionLifecycleReady, gatewayapi.MCPConnectionReasonReady, "Ready"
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
		spec.Auth.OAuth.Issuer = strings.TrimSpace(ptr.Deref(auth.Oauth.Issuer, ""))
		spec.Auth.OAuth.AuthorizationEndpoint = strings.TrimSpace(ptr.Deref(auth.Oauth.AuthorizationEndpoint, ""))
		spec.Auth.OAuth.TokenEndpoint = strings.TrimSpace(ptr.Deref(auth.Oauth.TokenEndpoint, ""))
		spec.Auth.OAuth.RegistrationEndpoint = strings.TrimSpace(ptr.Deref(auth.Oauth.RegistrationEndpoint, ""))
		spec.Auth.OAuth.Resource = strings.TrimSpace(ptr.Deref(auth.Oauth.Resource, ""))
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

// mcpCredentialFromRequest validates a Hosted credential and names the revision
// that this request stores it as. It returns nil when none is needed.
func mcpCredentialFromRequest(namespace, name string, revision uuid.UUID, spec agentzv1alpha1.MCPConnectionSpec, req gatewayapi.MCPConnectionCredentials) (*hostedMCPCredential, *apiutil.APIError) {
	invalid := func(field, message string) (*hostedMCPCredential, *apiutil.APIError) {
		return nil, invalidRequest(gatewayapi.FieldError{Field: field, Message: message})
	}
	if spec.Auth == nil {
		if req.Bearer != nil || req.Oauth != nil {
			return invalid("credentials", "credentials require an auth mode")
		}
		return nil, nil
	}
	credential := &hostedMCPCredential{
		path: internalmcp.SecretPath(namespace, name) + "/" + revision.String(),
	}
	now := time.Now().UTC()
	switch {
	case req.Bearer != nil && req.Oauth == nil:
		if spec.Auth.Bearer == nil {
			return invalid("credentials.bearer", "bearer credentials do not match auth mode")
		}
		token, err := internalmcp.ParseBearerToken(req.Bearer.Token)
		if err != nil {
			return invalid("credentials.bearer.token", "must be a token without control characters")
		}
		credential.record = internalmcp.BearerSecretRecord{Token: token, UpdatedAt: now}
	case req.Oauth != nil && req.Bearer == nil:
		if spec.Auth.OAuth == nil {
			return invalid("credentials.oauth", "oauth credentials do not match auth mode")
		}
		credential.record = oauthMCPRecord(*req.Oauth, now)
	default:
		return invalid("credentials", "exactly one credential payload must be set")
	}
	return credential, nil
}

func jsonObject(object *gatewayapi.JSONObject) map[string]any {
	if object == nil {
		return nil
	}
	out := make(map[string]any, len(*object))
	for key, value := range *object {
		out[key] = value
	}
	return out
}

func oauthMCPRecord(req gatewayapi.MCPConnectionOAuthCredentials, now time.Time) internalmcp.OAuthSecretRecord {
	record := internalmcp.OAuthSecretRecord{Record: internaloauth.Record{UpdatedAt: now}}
	record.ClientID = strings.TrimSpace(ptr.Deref(req.ClientId, ""))
	record.ClientSecret = ptr.Deref(req.ClientSecret, "")
	record.Scopes = slices.Clone(ptr.Deref(req.Scopes, nil))
	record.Registration = jsonObject(req.Registration)
	record.Revocation = jsonObject(req.Revocation)
	token := oauth2.Token{
		AccessToken:  ptr.Deref(req.AccessToken, ""),
		TokenType:    strings.TrimSpace(ptr.Deref(req.TokenType, "")),
		RefreshToken: ptr.Deref(req.RefreshToken, ""),
	}
	if req.ExpiresAt != nil {
		token.Expiry = req.ExpiresAt.UTC()
	}
	if token.AccessToken != "" || token.RefreshToken != "" || token.TokenType != "" || !token.Expiry.IsZero() {
		record.Token = &token
	}
	return record
}
