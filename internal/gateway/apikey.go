package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	workflowdb "github.com/accuknox/agentz/internal/gateway/workflow/db"
)

const (
	openCodeAPIKeyConfigID = "opencode"
	webhookAPIKeyConfigID  = "webhook"
)

func (s *Service) resolveOpenCodeAPIKeyAuth(r *http.Request) (requestAuth, error) {
	username, password, ok := r.BasicAuth()
	if !ok {
		return requestAuth{}, invalidAPIKeyAuthError(errBadRequest)
	}
	if username != "opencode" || strings.TrimSpace(password) == "" {
		return requestAuth{}, invalidAPIKeyAuthError(errBadRequest)
	}

	key, err := s.getAPIKeyByHash(r.Context(), password, openCodeAPIKeyConfigID)
	if err != nil {
		return requestAuth{}, invalidAPIKeyAuthError(err)
	}

	scope, targets, err := s.resolveAPIKeyTargets(
		r.Context(),
		key,
		gatewaydb.ApiKeyTargetTypeAgent,
	)
	if err != nil {
		return requestAuth{}, invalidAPIKeyAuthError(err)
	}

	agentName := strings.TrimSpace(chi.URLParam(r, "agentName"))
	if agentName == "" {
		return requestAuth{}, invalidAPIKeyAuthError(errBadRequest)
	}
	var allowed bool
	for _, target := range targets {
		if target.AgentName == agentName {
			allowed = true
			break
		}
	}
	if !allowed {
		return requestAuth{}, invalidAPIKeyAuthError(
			fmt.Errorf("api key %q is not authorized for agent %q", key.ID, agentName),
		)
	}
	actorName := key.ID
	if key.Name.Valid {
		actorName = key.Name.String
	}
	return requestAuth{
		apiKeyID:        key.ID,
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

	scope, targets, err := s.resolveAPIKeyTargets(
		r.Context(),
		key,
		gatewaydb.ApiKeyTargetTypeWorkflow,
	)
	if err != nil {
		return requestAuth{}, invalidAPIKeyAuthError(err)
	}

	agentName := strings.TrimSpace(chi.URLParam(r, "agentName"))
	workflowName := strings.TrimSpace(chi.URLParam(r, "workflowName"))
	if agentName == "" || workflowName == "" {
		return requestAuth{}, invalidAPIKeyAuthError(errBadRequest)
	}
	var allowed bool
	for _, target := range targets {
		if target.AgentName == agentName && target.WorkflowName == workflowName {
			allowed = true
			break
		}
	}
	if !allowed {
		return requestAuth{}, invalidAPIKeyAuthError(
			fmt.Errorf(
				"api key %q is not authorized for workflow %q/%q",
				key.ID,
				agentName,
				workflowName,
			),
		)
	}
	return requestAuth{
		apiKeyID:        key.ID,
		userID:          scope.CreatorUserID,
		userName:        scope.CreatorUserName,
		organizationID:  key.ReferenceID,
		workspaceID:     scope.WorkspaceID,
		tenantNamespace: scope.TenantNamespace,
	}, nil
}

// hashAPIKey derives the stored credential digest. The pepper keeps the
// digest useless to an attacker who only obtains the apikeys table, since
// HMAC cannot be reversed or brute-forced without it.
func hashAPIKey(pepper string, rawKey string) string {
	mac := hmac.New(sha256.New, []byte(pepper))
	mac.Write([]byte(rawKey))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// legacyAPIKeyHash reproduces the pre-pepper digest so keys created before
// the migration still authenticate once, then upgrade on first use.
func legacyAPIKeyHash(rawKey string) string {
	sum := sha256.Sum256([]byte(rawKey))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

type apiKeyStore interface {
	GatewayGetAPIKeyByHash(ctx context.Context, arg gatewaydb.GatewayGetAPIKeyByHashParams) (gatewaydb.GatewayGetAPIKeyByHashRow, error)
	GatewayRehashAPIKey(ctx context.Context, arg gatewaydb.GatewayRehashAPIKeyParams) error
}

func lookupAPIKeyByHash(ctx context.Context, store apiKeyStore, pepper string, rawKey string, configID string) (gatewaydb.GatewayGetAPIKeyByHashRow, error) {
	now := pgtype.Timestamp{Time: time.Now().UTC(), Valid: true}
	key, err := store.GatewayGetAPIKeyByHash(ctx, gatewaydb.GatewayGetAPIKeyByHashParams{
		Key:      hashAPIKey(pepper, rawKey),
		ConfigID: configID,
		NowAt:    now,
	})
	if err == nil {
		return key, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return gatewaydb.GatewayGetAPIKeyByHashRow{}, err
	}

	key, err = store.GatewayGetAPIKeyByHash(ctx, gatewaydb.GatewayGetAPIKeyByHashParams{
		Key:      legacyAPIKeyHash(rawKey),
		ConfigID: configID,
		NowAt:    now,
	})
	if err != nil {
		return gatewaydb.GatewayGetAPIKeyByHashRow{}, err
	}
	if rehashErr := store.GatewayRehashAPIKey(ctx, gatewaydb.GatewayRehashAPIKeyParams{
		Key:       hashAPIKey(pepper, rawKey),
		ID:        key.ID,
		UpdatedAt: pgtype.Timestamp{Time: time.Now().UTC(), Valid: true},
	}); rehashErr != nil {
		slog.WarnContext(ctx, "rehash legacy api key failed", "error", rehashErr, "key_id", key.ID)
	}
	return key, nil
}

func (s *Service) getAPIKeyByHash(ctx context.Context, rawKey string, configID string) (gatewaydb.GatewayGetAPIKeyByHashRow, error) {
	return lookupAPIKeyByHash(ctx, s.queries, s.cfg.APIKeyPepper, rawKey, configID)
}

type apiKeyScope struct {
	gatewaydb.GatewayGetAPIKeyScopeByKeyRow
	TenantNamespace string
}

func (s *Service) apiKeyScope(ctx context.Context, key gatewaydb.GatewayGetAPIKeyByHashRow) (apiKeyScope, error) {
	scope, err := s.queries.GatewayGetAPIKeyScopeByKey(
		ctx,
		gatewaydb.GatewayGetAPIKeyScopeByKeyParams{
			ApiKeyID:       key.ID,
			OrganizationID: key.ReferenceID,
		},
	)
	if err != nil {
		return apiKeyScope{}, fmt.Errorf("resolve api key scope: %w", err)
	}
	workspace, err := s.queries.GatewayGetWorkspace(
		ctx,
		gatewaydb.GatewayGetWorkspaceParams{
			ID:             scope.WorkspaceID,
			OrganizationID: scope.OrganizationID,
		},
	)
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
	return apiKeyScope{
		GatewayGetAPIKeyScopeByKeyRow: scope,
		TenantNamespace:               workspace.Namespace,
	}, nil
}

func (s *Service) resolveAPIKeyTargets(ctx context.Context, key gatewaydb.GatewayGetAPIKeyByHashRow, targetType gatewaydb.ApiKeyTargetType) (apiKeyScope, []gatewaydb.GatewayListAPIKeyTargetsRow, error) {
	scope, err := s.apiKeyScope(ctx, key)
	if err != nil {
		return apiKeyScope{}, nil, err
	}
	targets, err := s.queries.GatewayListAPIKeyTargets(ctx, key.ID)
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
	claims := gatewayClaims{
		OrganizationID: scope.OrganizationID,
		ScopeType:      gatewayScopeWorkspace,
		ScopeID:        scope.WorkspaceID,
		UserID:         scope.CreatorUserID,
		WorkspaceID:    scope.WorkspaceID,
	}
	effective, err := authorization.New(s.queries).Resolve(
		ctx,
		authorization.Subject{
			UserID:         scope.CreatorUserID,
			OrganizationID: scope.OrganizationID,
		},
	)
	if err != nil {
		return fmt.Errorf("resolve api key creator permissions: %w", err)
	}
	access := resourceAccess{
		claims:      claims,
		effective:   effective,
		workspaceID: scope.WorkspaceID,
	}
	validatedAgents := make(map[string]struct{}, len(targets))
	workflows := workflowdb.New(s.db)
	for _, target := range targets {
		if _, ok := validatedAgents[target.AgentName]; !ok {
			_, err := s.queries.GatewayGetAgentOwner(
				ctx,
				gatewaydb.GatewayGetAgentOwnerParams{
					OrganizationID: scope.OrganizationID,
					WorkspaceID:    scope.WorkspaceID,
					AgentName:      target.AgentName,
				},
			)
			if err != nil {
				if !errors.Is(err, pgx.ErrNoRows) {
					return fmt.Errorf("resolve api key Agent target: %w", err)
				}
				reason := "Target Agent " + target.AgentName + " no longer exists."
				if err := s.revokeAPIKeyScope(ctx, scope, reason); err != nil {
					return err
				}
				return errors.New(reason)
			}
			allowed, err := s.agentOperationAllowed(
				ctx,
				access,
				target.AgentName,
				authorization.OperationUseSharedAgent,
			)
			if err != nil {
				return err
			}
			if !allowed {
				reason := "Creator no longer has access to Agent " + target.AgentName + "."
				if err := s.revokeAPIKeyScope(ctx, scope, reason); err != nil {
					return err
				}
				return errors.New(reason)
			}
			validatedAgents[target.AgentName] = struct{}{}
		}

		if target.TargetType != gatewaydb.ApiKeyTargetTypeWorkflow {
			continue
		}
		_, err := workflows.WorkflowGet(
			ctx,
			workflowdb.WorkflowGetParams{
				TenantNamespace: scope.TenantNamespace,
				AgentName:       target.AgentName,
				WorkflowName:    target.WorkflowName,
			},
		)
		if err == nil {
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("resolve api key workflow target: %w", err)
		}
		reason := "Target Workflow " + target.AgentName + "/" + target.WorkflowName + " no longer exists."
		if err := s.revokeAPIKeyScope(ctx, scope, reason); err != nil {
			return err
		}
		return errors.New(reason)
	}
	return nil
}

func (s *Service) revokeAPIKeyScope(ctx context.Context, scope apiKeyScope, reason string) error {
	now := pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
	_, err := s.queries.GatewayRevokeScopedAPIKey(
		ctx,
		gatewaydb.GatewayRevokeScopedAPIKeyParams{
			ApiKeyID:       scope.ApiKeyID,
			EventTrailID:   "event-trail-" + uuid.NewString(),
			OrganizationID: scope.OrganizationID,
			WorkspaceID:    scope.WorkspaceID,
			RevokedAt:      now,
			RevokedReason:  pgtype.Text{String: reason, Valid: true},
			UpdatedAt:      pgtype.Timestamp{Time: now.Time, Valid: true},
		},
	)
	if err != nil {
		return fmt.Errorf("revoke api key scope: %w", err)
	}
	return nil
}

func invalidAPIKeyAuthError(err error) *apiutil.APIError {
	return apiutil.NewError(
		http.StatusUnauthorized,
		"unauthorized",
		"missing or invalid credentials",
		err,
	)
}
