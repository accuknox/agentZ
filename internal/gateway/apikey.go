package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"k8s.io/apimachinery/pkg/types"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
)

const (
	openCodeAPIKeyConfigID = "opencode"
	webhookAPIKeyConfigID  = "webhook"
)

// resolveOpenCodeAPIKeyAuth authenticates an OpenCode key for the Agent named in the request path.
func (s *Service) resolveOpenCodeAPIKeyAuth(r *http.Request) (requestAuth, error) {
	username, password, ok := r.BasicAuth()
	agentName := strings.TrimSpace(chi.URLParam(r, "agentName"))
	if !ok || username != opencodeUser || agentName == "" {
		return requestAuth{}, invalidAPIKeyAuthError(errBadRequest)
	}
	return s.openCodePasswordAuth(r.Context(), password, agentName)
}

// resolveOpenCodePortAuth authenticates an OpenCode key on the OpenCode port, where the Basic
// auth username names the Agent. A blank username or opencode selects the key's only Agent.
func (s *Service) resolveOpenCodePortAuth(r *http.Request) (requestAuth, error) {
	username, password, ok := r.BasicAuth()
	if !ok {
		return requestAuth{}, invalidAPIKeyAuthError(errBadRequest)
	}
	if username == opencodeUser {
		username = ""
	}
	return s.openCodePasswordAuth(r.Context(), password, username)
}

// openCodePasswordAuth authorizes the OpenCode key whose secret is password, as openCodeKeyAuth does.
func (s *Service) openCodePasswordAuth(ctx context.Context, password, agentName string) (requestAuth, error) {
	if strings.TrimSpace(password) == "" {
		return requestAuth{}, invalidAPIKeyAuthError(errBadRequest)
	}
	key, err := s.getAPIKeyByHash(ctx, password, openCodeAPIKeyConfigID)
	if err != nil {
		return requestAuth{}, invalidAPIKeyAuthError(err)
	}
	return s.openCodeKeyAuth(ctx, key, agentName)
}

// openCodeKeyAuth authorizes an OpenCode key for agentName, or for the key's only Agent when
// agentName is empty.
func (s *Service) openCodeKeyAuth(ctx context.Context, key gatewaydb.GatewayGetAPIKeyByHashRow, agentName string) (requestAuth, error) {
	scope, targets, err := s.resolveAPIKeyTargets(ctx, key, gatewaydb.ApiKeyTargetTypeAgent)
	if err != nil {
		return requestAuth{}, invalidAPIKeyAuthError(err)
	}
	if agentName == "" {
		if len(targets) != 1 {
			return requestAuth{}, apiutil.BadRequest("This key reaches several Agents. Please set the username to the Agent's name.", nil)
		}
		agentName = targets[0].AgentName
	}
	allowed := slices.ContainsFunc(targets, func(target gatewaydb.GatewayListAPIKeyTargetsRow) bool {
		return target.AgentName == agentName
	})
	if !allowed {
		return requestAuth{}, invalidAPIKeyAuthError(fmt.Errorf("api key %q is not authorized for agent %q", key.ID, agentName))
	}
	actorName := key.ID
	if key.Name.Valid {
		actorName = key.Name.String
	}
	return requestAuth{
		apiKeyID:        key.ID,
		apiKeyAgent:     agentName,
		installationID:  scope.installationID,
		workspaceUID:    scope.workspaceUID,
		apiKeyExpiry:    key.ExpiresAt.Time,
		userID:          scope.CreatorUserID,
		userName:        scope.CreatorUserName,
		actorType:       requestActorAPIKey,
		actorID:         key.ID,
		actorName:       actorName,
		organizationID:  key.ReferenceID,
		workspaceID:     scope.WorkspaceID,
		tenantNamespace: scope.TenantNamespace,
	}, nil
}

func (s *Service) resolveWebhookAPIKeyAuth(r *http.Request) (requestAuth, error) {
	rawKey := strings.TrimSpace(r.Header.Get("X-API-Key"))
	if rawKey == "" {
		return requestAuth{}, invalidAPIKeyAuthError(errBadRequest)
	}

	key, err := s.getAPIKeyByHash(r.Context(), rawKey, webhookAPIKeyConfigID)
	if err != nil {
		return requestAuth{}, invalidAPIKeyAuthError(err)
	}

	scope, targets, err := s.resolveAPIKeyTargets(r.Context(), key, gatewaydb.ApiKeyTargetTypeWorkflow)
	if err != nil {
		return requestAuth{}, invalidAPIKeyAuthError(err)
	}

	agentName := strings.TrimSpace(chi.URLParam(r, "agentName"))
	workflowName := strings.TrimSpace(chi.URLParam(r, "workflowName"))
	if agentName == "" || workflowName == "" {
		return requestAuth{}, invalidAPIKeyAuthError(errBadRequest)
	}
	allowed := slices.ContainsFunc(targets, func(target gatewaydb.GatewayListAPIKeyTargetsRow) bool {
		return target.AgentName == agentName && target.WorkflowName == workflowName
	})
	if !allowed {
		denied := fmt.Errorf("api key %q is not authorized for workflow %q/%q", key.ID, agentName, workflowName)
		return requestAuth{}, invalidAPIKeyAuthError(denied)
	}
	return requestAuth{
		apiKeyID:        key.ID,
		installationID:  scope.installationID,
		workspaceUID:    scope.workspaceUID,
		apiKeyExpiry:    key.ExpiresAt.Time,
		userID:          scope.CreatorUserID,
		userName:        scope.CreatorUserName,
		organizationID:  key.ReferenceID,
		workspaceID:     scope.WorkspaceID,
		tenantNamespace: scope.TenantNamespace,
	}, nil
}

func (s *Service) getAPIKeyByHash(ctx context.Context, rawKey string, configID string) (gatewaydb.GatewayGetAPIKeyByHashRow, error) {
	sum := sha256.Sum256([]byte(rawKey))
	return s.db.queries.GatewayGetAPIKeyByHash(ctx, gatewaydb.GatewayGetAPIKeyByHashParams{
		Key:      base64.RawURLEncoding.EncodeToString(sum[:]),
		ConfigID: configID,
		NowAt:    pgtype.Timestamp{Time: time.Now().UTC(), Valid: true},
	})
}

type apiKeyScope struct {
	gatewaydb.GatewayGetAPIKeyScopeByKeyRow
	TenantNamespace string
	installationID  string
	workspaceUID    types.UID
}

func (s *Service) apiKeyScope(ctx context.Context, key gatewaydb.GatewayGetAPIKeyByHashRow) (apiKeyScope, error) {
	scope, err := s.db.queries.GatewayGetAPIKeyScopeByKey(ctx, gatewaydb.GatewayGetAPIKeyScopeByKeyParams{
		ApiKeyID:       key.ID,
		OrganizationID: key.ReferenceID,
	})
	if err != nil {
		return apiKeyScope{}, fmt.Errorf("resolve api key scope: %w", err)
	}
	workspace, err := s.db.queries.GatewayGetWorkspace(ctx, gatewaydb.GatewayGetWorkspaceParams{
		ID:             scope.WorkspaceID,
		OrganizationID: scope.OrganizationID,
	})
	if err != nil {
		return apiKeyScope{}, fmt.Errorf("resolve api key workspace: %w", err)
	}
	if scope.RevokedAt.Valid {
		reason := strings.TrimSpace(scope.RevokedReason.String)
		if reason == "" {
			reason = "api key was revoked"
		}
		return apiKeyScope{}, fmt.Errorf("api key scope revoked: %s", reason)
	}
	result := apiKeyScope{
		GatewayGetAPIKeyScopeByKeyRow: scope,
		TenantNamespace:               workspace.Namespace,
	}
	if workspace.InstallationID.Valid {
		if workspace.DeletedAt.Valid || workspace.State != gatewaydb.WorkspaceStateReady || workspace.WorkerUid.String == "" {
			return apiKeyScope{}, errors.New("self-hosted workspace is unavailable")
		}
		result.installationID = uuid.UUID(workspace.InstallationID.Bytes).String()
		result.workspaceUID = types.UID(workspace.WorkerUid.String)
	}
	return result, nil
}

func (s *Service) resolveAPIKeyTargets(ctx context.Context, key gatewaydb.GatewayGetAPIKeyByHashRow, targetType gatewaydb.ApiKeyTargetType) (apiKeyScope, []gatewaydb.GatewayListAPIKeyTargetsRow, error) {
	scope, err := s.apiKeyScope(ctx, key)
	if err != nil {
		return apiKeyScope{}, nil, err
	}
	targets, err := s.db.queries.GatewayListAPIKeyTargets(ctx, key.ID)
	if err != nil {
		return apiKeyScope{}, nil, fmt.Errorf("list api key targets: %w", err)
	}
	if len(targets) == 0 {
		reason := "API key has no targets"
		if err := s.revokeAPIKeyScope(ctx, scope, reason); err != nil {
			return apiKeyScope{}, nil, err
		}
		return apiKeyScope{}, nil, errors.New(reason)
	}
	for _, target := range targets {
		if target.TargetType == targetType {
			continue
		}
		reason := "API key target type does not match its credential type"
		if err := s.revokeAPIKeyScope(ctx, scope, reason); err != nil {
			return apiKeyScope{}, nil, err
		}
		return apiKeyScope{}, nil, errors.New(reason)
	}
	if err := s.validateAPIKeyTargets(ctx, scope, targets); err != nil {
		return apiKeyScope{}, nil, err
	}
	return scope, targets, nil
}

func (s *Service) validateAPIKeyTargets(ctx context.Context, scope apiKeyScope, targets []gatewaydb.GatewayListAPIKeyTargetsRow) error {
	subject := authorization.Subject{
		UserID:         scope.CreatorUserID,
		OrganizationID: scope.OrganizationID,
	}
	effective, err := authorization.New(s.db.queries).Resolve(ctx, subject)
	if err != nil {
		return fmt.Errorf("resolve api key creator permissions: %w", err)
	}
	// A disabled Membership can be restored, so its keys stay inert instead of revoked.
	if !effective.Active() {
		return errors.New("api key creator has no active Organisation Membership")
	}
	access := resourceAccess{
		userID:         scope.CreatorUserID,
		organizationID: scope.OrganizationID,
		effective:      effective,
		workspaceID:    scope.WorkspaceID,
	}
	revoke := func(reason string) error {
		if err := s.revokeAPIKeyScope(ctx, scope, reason); err != nil {
			return err
		}
		return errors.New(reason)
	}
	agentCreated := make(map[string]time.Time, len(targets))
	workflows := workflowdb.New(s.db.pool)
	for _, target := range targets {
		missing := "Target Agent " + target.AgentName + " no longer exists."
		created, validated := agentCreated[target.AgentName]
		if !validated {
			owner, err := s.db.queries.GatewayGetAgentOwner(ctx, gatewaydb.GatewayGetAgentOwnerParams{
				OrganizationID: scope.OrganizationID,
				WorkspaceID:    scope.WorkspaceID,
				AgentName:      target.AgentName,
			})
			if errors.Is(err, pgx.ErrNoRows) {
				return revoke(missing)
			}
			if err != nil {
				return fmt.Errorf("resolve api key Agent target: %w", err)
			}
			created = owner.CreatedAt.Time
		}
		// A key scoped by name must not follow an Agent recreated after it became a target.
		if created.After(target.CreatedAt.Time) {
			return revoke(missing)
		}
		if !validated {
			allowed, err := s.agentOperationAllowed(ctx, access, target.AgentName, authorization.OperationUseSharedAgent)
			if err != nil {
				return err
			}
			if !allowed {
				return revoke("Creator no longer has access to Agent " + target.AgentName + ".")
			}
			agentCreated[target.AgentName] = created
		}

		if target.TargetType != gatewaydb.ApiKeyTargetTypeWorkflow {
			continue
		}
		_, err := workflows.WorkflowGet(ctx, workflowdb.WorkflowGetParams{
			TenantNamespace: scope.TenantNamespace,
			AgentName:       target.AgentName,
			WorkflowName:    target.WorkflowName,
		})
		if err == nil {
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("resolve api key workflow target: %w", err)
		}
		return revoke("Target Workflow " + target.AgentName + "/" + target.WorkflowName + " no longer exists.")
	}
	return nil
}

func (s *Service) revokeAPIKeyScope(ctx context.Context, scope apiKeyScope, reason string) error {
	now := pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
	_, err := s.db.queries.GatewayRevokeScopedAPIKey(ctx, gatewaydb.GatewayRevokeScopedAPIKeyParams{
		ApiKeyID:       scope.ApiKeyID,
		EventTrailID:   "event-trail-" + uuid.NewString(),
		OrganizationID: scope.OrganizationID,
		WorkspaceID:    scope.WorkspaceID,
		RevokedAt:      now,
		RevokedReason:  pgtype.Text{String: reason, Valid: true},
		UpdatedAt:      pgtype.Timestamp{Time: now.Time, Valid: true},
	})
	if err != nil {
		return fmt.Errorf("revoke api key scope: %w", err)
	}
	return nil
}

func invalidAPIKeyAuthError(err error) *apiutil.APIError {
	return apiutil.Unauthorized("missing or invalid credentials", err)
}

// openCodeTicketLifetime caps a ticket at OpenCode's own lifetime.
const openCodeTicketLifetime = 60

// openCodeTicketConnects maps each ticket route to the connect it unlocks.
var openCodeTicketConnects = map[string]string{
	"pty.connect.token":                       "pty.connect",
	"experimental.persistentPty.connectToken": "experimental.persistentPty.connect",
}

// openCodeTicketResponse is OpenCode's response to a ticket route.
type openCodeTicketResponse struct {
	Data gatewayapi.OpencodePtyTicketConnectToken `json:"data"`
}

// recordOpenCodeTicket remembers the key that requested a ticket. OpenCode clients open
// terminals with single-use tickets, since browsers cannot set headers on WebSocket upgrades.
func (s *Service) recordOpenCodeTicket(ctx context.Context, resp *http.Response, route *opencodeRouteMatch, auth requestAuth, agentName string) error {
	body, err := decodeOpenCodeResponse[openCodeTicketResponse](resp)
	if err != nil {
		return err
	}
	token := body.Data
	if token.Ticket == "" || token.ExpiresIn <= 0 {
		return errors.New("OpenCode returned an invalid terminal ticket")
	}
	hash := sha256.Sum256([]byte(token.Ticket))
	return s.db.queries.GatewayCreateOpenCodeTicket(ctx, gatewaydb.GatewayCreateOpenCodeTicketParams{
		TicketHash:      hash[:],
		ApiKeyID:        auth.apiKeyID,
		AgentName:       agentName,
		ConnectRoute:    openCodeTicketConnects[route.ID],
		PtyID:           route.Params["ptyID"],
		LifetimeSeconds: int32(min(token.ExpiresIn, openCodeTicketLifetime)),
	})
}

// openCodeTicket returns the route and ticket of a terminal upgrade that
// carries a ticket instead of a credential. Upgrades with a credential, like
// the AgentZ web app's, authenticate with it as usual.
func openCodeTicket(r *http.Request) (*opencodeRouteMatch, string, bool) {
	ticket := r.URL.Query().Get("ticket")
	upgrade := r.Method == http.MethodGet && strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
	credential := r.Header.Get("Authorization") != "" || strings.Contains(r.Header.Get("Sec-WebSocket-Protocol"), "agentz.bearer.")
	if ticket == "" || !upgrade || credential {
		return nil, "", false
	}
	path := r.URL.Path
	if agentName := chi.URLParam(r, "agentName"); agentName != "" {
		path = strings.TrimPrefix(path, opencodePrefix+"/"+agentName)
	}
	route, _ := matchOpenCodeRoute(r.Method, path)
	if route == nil {
		return nil, "", false
	}
	for _, connect := range openCodeTicketConnects {
		if route.ID == connect {
			return route, ticket, true
		}
	}
	return nil, "", false
}

// withOpenCodeTicket authenticates a credential-less terminal upgrade by its
// ticket, and any other request with resolve.
func (s *Service) withOpenCodeTicket(resolve func(*http.Request) (requestAuth, error)) func(*http.Request) (requestAuth, error) {
	return func(r *http.Request) (requestAuth, error) {
		route, ticket, ok := openCodeTicket(r)
		if !ok {
			return resolve(r)
		}
		hash := sha256.Sum256([]byte(ticket))
		spent, err := s.db.queries.GatewayConsumeOpenCodeTicket(r.Context(), gatewaydb.GatewayConsumeOpenCodeTicketParams{
			TicketHash:   hash[:],
			ConnectRoute: route.ID,
			PtyID:        route.Params["ptyID"],
			ConfigID:     openCodeAPIKeyConfigID,
			NowAt:        pgtype.Timestamp{Time: time.Now().UTC(), Valid: true},
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return requestAuth{}, invalidAPIKeyAuthError(errors.New("terminal ticket is unknown, spent or expired"))
		}
		if err != nil {
			return requestAuth{}, apiutil.Internal("unexpected server error", err)
		}
		pathAgent := chi.URLParam(r, "agentName")
		if pathAgent != "" && pathAgent != spent.AgentName {
			return requestAuth{}, invalidAPIKeyAuthError(errors.New("terminal ticket belongs to another Agent"))
		}
		key := gatewaydb.GatewayGetAPIKeyByHashRow{
			ID:          spent.ID,
			ReferenceID: spent.ReferenceID,
			Name:        spent.Name,
			ExpiresAt:   spent.ExpiresAt,
		}
		return s.openCodeKeyAuth(r.Context(), key, spent.AgentName)
	}
}
