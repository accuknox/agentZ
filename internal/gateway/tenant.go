package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"
	jwtrequest "github.com/golang-jwt/jwt/v5/request"
	"github.com/jackc/pgx/v5"
	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const internalTenantNamespaceHeader = "X-AgentZ-Tenant-Namespace"

type authContextKey struct{}

type tenantContextKey struct{}

type requestActorType = gatewayapi.EventTrailActorType

const (
	requestActorUser   = gatewayapi.EventTrailActorTypeUser
	requestActorAPIKey = gatewayapi.EventTrailActorTypeApiKey
	requestActorSystem = gatewayapi.EventTrailActorTypeSystem
)

type requestAuth struct {
	claims          *gatewayClaims
	apiKeyID        string
	userID          string
	userName        string
	actorType       requestActorType
	actorID         string
	actorName       string
	organizationID  string
	workspaceID     string
	workspaceType   agentzv1alpha1.WorkspaceType
	tenantName      string
	tenantNamespace string
}

type tenantRequest struct {
	tenant *agentzv1alpha1.Tenant
}

// GetTenant handles GET /api/tenant.
func (s *Service) GetTenant(w http.ResponseWriter, r *http.Request) {
	auth, ok := requestAuthState(r.Context())
	if !ok || auth.claims == nil {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusUnauthorized,
			"unauthorized",
			"missing bearer claims",
			errors.New("missing bearer claims"),
		))
		return
	}

	tenant, err := s.findTenant(r.Context(), auth)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get tenant", err))
		return
	}

	view, err := s.tenantView(r.Context(), *auth.claims, tenant)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

// EnsureTenant handles PUT /api/tenant.
func (s *Service) EnsureTenant(w http.ResponseWriter, r *http.Request) {
	auth, ok := requestAuthState(r.Context())
	if !ok || auth.claims == nil {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusUnauthorized,
			"unauthorized",
			"missing bearer claims",
			errors.New("missing bearer claims"),
		))
		return
	}

	tenant, err := s.findTenant(r.Context(), auth)
	if err == nil {
		view, err := s.tenantView(r.Context(), *auth.claims, tenant)
		if err != nil {
			apiutil.WriteInternalError(w, r, err)
			return
		}
		apiutil.WriteJSON(w, http.StatusOK, view)
		return
	}
	if !apierrors.IsNotFound(err) {
		apiutil.WriteError(w, r, mapKubeHTTPError("get tenant", err))
		return
	}

	tenantName := agentzv1alpha1.ScopeNamespace(
		agentzv1alpha1.ResourceScopeOrganisation,
		auth.claims.OrganizationID,
	)
	created := agentzv1alpha1.Tenant{
		ObjectMeta: metav1.ObjectMeta{
			Name: tenantName,
			Labels: map[string]string{
				agentzv1alpha1.TenantOrganizationIDLabel: tenantName,
			},
		},
		Spec: agentzv1alpha1.TenantSpec{
			OrganizationID: auth.claims.OrganizationID,
		},
	}
	err = s.k8sClient.Create(r.Context(), &created)
	if err != nil && !apierrors.IsAlreadyExists(err) {
		apiutil.WriteError(w, r, mapKubeHTTPError("create tenant", err))
		return
	}
	if apierrors.IsAlreadyExists(err) {
		createdKey := ctrlclient.ObjectKey{Name: tenantName}
		err = s.k8sClient.Get(
			r.Context(),
			createdKey,
			&created,
		)
		if err != nil {
			apiutil.WriteError(w, r, mapKubeHTTPError("get tenant", err))
			return
		}
	}

	if created.Spec.OrganizationID != auth.claims.OrganizationID {
		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusConflict,
			"conflict",
			"tenant identity conflicts with current state",
			errors.New("tenant identity conflict"),
		))
		return
	}

	view, err := s.tenantView(r.Context(), *auth.claims, &created)
	if err != nil {
		apiutil.WriteInternalError(w, r, err)
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) tenantView(ctx context.Context, claims gatewayClaims, tenant *agentzv1alpha1.Tenant) (gatewayapi.Tenant, error) {
	conditions := make([]gatewayapi.TenantCondition, 0, len(tenant.Status.Conditions))
	var ready, degraded bool
	for _, cond := range tenant.Status.Conditions {
		conditions = append(
			conditions,
			gatewayapi.TenantCondition{
				Message: cond.Message,
				Reason:  cond.Reason,
				Status:  gatewayapi.TenantConditionStatus(cond.Status),
				Type:    cond.Type,
			},
		)
		if cond.Type == agentzv1alpha1.TenantConditionReady && cond.Status == metav1.ConditionTrue {
			ready = true
		}
		if cond.Type == agentzv1alpha1.TenantConditionDegraded && cond.Status == metav1.ConditionTrue {
			degraded = true
		}
	}

	phase := gatewayapi.BOOTSTRAPPING
	if ready {
		phase = gatewayapi.READY
	}
	if !ready && degraded {
		phase = gatewayapi.FAILED
	}

	capabilities, err := s.resolveResourceCapabilities(ctx, claims, "")
	if err != nil {
		return gatewayapi.Tenant{}, err
	}
	return gatewayapi.Tenant{
		AllowClaudeSubscription:         new(tenant.Spec.AllowClaudeSubscription),
		Conditions:                      conditions,
		SkillCapabilities:               capabilities.skill,
		McpConnectionCapabilities:       capabilities.mcp,
		SandboxCapabilities:             capabilities.sandbox,
		InferenceProviderCapabilities:   capabilities.inferenceProvider,
		GuardrailConnectionCapabilities: capabilities.guardrailConnection,
		GuardrailPolicyCapabilities:     capabilities.guardrailPolicy,
		GuardrailEventCapabilities:      capabilities.guardrailEvent,
		InferencePoolCapabilities:       capabilities.inferencePool,
		Namespace:                       tenant.Status.Namespace,
		Phase:                           phase,
		Ready:                           ready,
		OrganizationId:                  tenant.Spec.OrganizationID,
	}, nil
}

func requireGatewayAuth(s *Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodOptions {
				next.ServeHTTP(w, r)
				return
			}

			auth, err := s.resolveRequestAuth(r)
			if err != nil {
				apiErr, ok := err.(*apiutil.APIError)
				if !ok {
					apiErr = apiutil.NewError(
						http.StatusUnauthorized,
						"unauthorized",
						"missing or invalid bearer token",
						err,
					)
				}
				apiutil.WriteError(w, r, apiErr)
				return
			}

			ctx := context.WithValue(r.Context(), authContextKey{}, auth)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func requireExplicitCapability(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bearer, bearerMapped := r.Context().Value(gatewayapi.GatewayBearerScopes).([]string)
		apiKey, apiKeyMapped := r.Context().Value(gatewayapi.GatewayAPIKeyScopes).([]string)
		bearerValid := bearerMapped && len(bearer) == 1 && bearer[0] != ""
		apiKeyValid := apiKeyMapped && len(apiKey) == 1 && apiKey[0] != ""
		if bearerValid != apiKeyValid {
			next.ServeHTTP(w, r)
			return
		}

		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusForbidden,
			"forbidden",
			"operation has no unambiguous capability mapping",
			fmt.Errorf("generated operation capability mapping is missing or ambiguous"),
		))
	})
}

func requireTenantRequest(s *Service) func(http.Handler) http.Handler {
	auth := requireGatewayAuth(s)
	tenant := loadTenant(s)
	return func(next http.Handler) http.Handler {
		return auth(s.requireWorkspaceFeatures(tenant(requireTenantReady(s, next))))
	}
}

func loadTenant(s *Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth, ok := requestAuthState(r.Context())
			if !ok {
				apiutil.WriteError(w, r, apiutil.NewError(
					http.StatusUnauthorized,
					"unauthorized",
					"missing request auth",
					fmt.Errorf("missing request auth"),
				))
				return
			}

			tenant, err := s.findTenant(r.Context(), auth)
			switch {
			case err == nil:
				ctx := context.WithValue(
					r.Context(),
					tenantContextKey{},
					tenantRequest{tenant: tenant},
				)
				next.ServeHTTP(w, r.WithContext(ctx))
			case apierrors.IsNotFound(err):
				cleanupNamespace := auth.tenantNamespace
				if cleanupNamespace == "" && auth.claims != nil {
					cleanupNamespace = agentzv1alpha1.ScopeNamespace(
						agentzv1alpha1.ResourceScopeOrganisation,
						auth.claims.OrganizationID,
					)
				}
				if cleanupNamespace != "" {
					cleanupErr := s.syncTenantAgentRows(
						r.Context(),
						cleanupNamespace,
					)
					if cleanupErr != nil {
						apiutil.WriteInternalError(w, r, cleanupErr)
						return
					}
				}
				if tenantRoute(r) {
					next.ServeHTTP(w, r)
					return
				}
				apiutil.WriteError(w, r, apiutil.NewError(
					http.StatusNotFound,
					"tenant_not_found",
					"tenant is not initialized",
					err,
				))
			default:
				if apiErr, ok := errors.AsType[*apiutil.APIError](err); ok {
					apiutil.WriteError(w, r, apiErr)
					return
				}
				apiutil.WriteInternalError(w, r, err)
			}
		})
	}
}

func requireTenantReady(s *Service, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions || tenantRoute(r) {
			next.ServeHTTP(w, r)
			return
		}

		req, ok := tenantState(r.Context())
		if !ok || req.tenant == nil {
			apiutil.WriteError(w, r, apiutil.NewError(
				http.StatusNotFound,
				"tenant_not_found",
				"tenant is not initialized",
				fmt.Errorf("missing tenant context"),
			))
			return
		}

		if tenantReady(req.tenant) {
			ns, err := tenantNamespace(r.Context())
			if err != nil {
				apiutil.WriteInternalError(w, r, err)
				return
			}
			err = s.syncTenantAgentRows(r.Context(), ns)
			if err != nil {
				apiutil.WriteInternalError(w, r, err)
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		apiutil.WriteError(w, r, apiutil.NewError(
			http.StatusConflict,
			"tenant_not_ready",
			"tenant is not ready",
			fmt.Errorf("tenant %q is not ready", req.tenant.Name),
		))
	})
}

func (s *Service) syncTenantAgentRows(ctx context.Context, namespace string) error {
	if s == nil || s.queries == nil || s.k8sClient == nil {
		return nil
	}
	if strings.TrimSpace(namespace) == "" {
		return nil
	}

	list := &agentzv1alpha1.AgentList{}
	err := s.k8sClient.List(ctx, list, ctrlclient.InNamespace(namespace))
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("list tenant agents: %w", err)
	}

	live := make(map[string]struct{}, len(list.Items))
	for i := range list.Items {
		live[list.Items[i].Name] = struct{}{}
	}

	rows, err := s.queries.GatewayListAgents(
		ctx,
		gatewaydb.GatewayListAgentsParams{
			TenantNamespace: namespace,
			SortBy:          "name",
			SortDesc:        false,
			PageSize:        1 << 30,
			PageOffset:      0,
		},
	)
	if err != nil {
		return fmt.Errorf("list tenant agent rows: %w", err)
	}

	for i := range rows {
		if _, ok := live[rows[i].AgentName]; ok {
			continue
		}
		_, err := s.queries.GatewayDeleteAgent(
			ctx,
			gatewaydb.GatewayDeleteAgentParams{
				TenantNamespace: namespace,
				AgentName:       rows[i].AgentName,
			},
		)
		if err != nil {
			return fmt.Errorf(
				"delete stale agent row %q: %w",
				rows[i].AgentName,
				err,
			)
		}
	}

	return nil
}

func (s *Service) resolveRequestAuth(r *http.Request) (requestAuth, error) {
	if _, ok := r.Context().Value(gatewayapi.GatewayAPIKeyScopes).([]string); ok {
		return s.resolveWebhookAPIKeyAuth(r)
	}
	if _, ok := r.Context().Value(gatewayapi.GatewayBearerScopes).([]string); !ok {
		authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(authHeader), "basic ") {
			return s.resolveOpenCodeAPIKeyAuth(r)
		}
	}

	token, err := jwtrequest.BearerExtractor{}.ExtractToken(r)
	if err != nil {
		return requestAuth{}, apiutil.NewError(
			http.StatusUnauthorized,
			"unauthorized",
			"missing or invalid bearer token",
			fmt.Errorf("missing bearer token"),
		)
	}

	tenantNamespace := strings.TrimSpace(r.Header.Get(internalTenantNamespaceHeader))
	if tenantNamespace != "" {
		return s.resolveTenantRequestAuth(r.Context(), token, tenantNamespace)
	}

	claims, err := s.parseGatewayClaims(token)
	if err == nil {
		effective, resolveErr := authorization.New(s.queries).Resolve(
			r.Context(),
			authorization.Subject{
				UserID:         claims.UserID,
				OrganizationID: claims.OrganizationID,
			},
		)
		if resolveErr != nil {
			return requestAuth{}, apiutil.NewError(
				http.StatusInternalServerError,
				"internal_error",
				"unexpected server error",
				fmt.Errorf("resolve bearer Membership: %w", resolveErr),
			)
		}
		if !effective.Active() {
			return requestAuth{}, apiutil.NewError(
				http.StatusForbidden,
				"forbidden",
				"Organisation Membership is not active",
				errors.New("bearer subject has no active Organisation Membership"),
			)
		}
		return requestAuth{
			claims:    &claims,
			userID:    claims.UserID,
			userName:  claims.UserName,
			actorType: requestActorUser,
			actorID:   claims.UserID,
			actorName: claims.UserName,
		}, nil
	}

	auth, reviewErr := s.resolveAgentRequestAuth(r, token)
	if reviewErr == nil {
		return auth, nil
	}
	if apiErr, ok := reviewErr.(*apiutil.APIError); ok {
		return requestAuth{}, apiErr
	}

	return requestAuth{}, apiutil.NewError(
		http.StatusUnauthorized,
		"unauthorized",
		"missing or invalid bearer token",
		err,
	)
}

func (s *Service) parseGatewayClaims(token string) (gatewayClaims, error) {
	claims := gatewayClaims{}
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodES256.Alg()}),
		jwt.WithIssuer(s.cfg.ExternalJWTIssuer),
		jwt.WithAudience(s.cfg.ExternalJWTAudience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
	)

	_, err := parser.ParseWithClaims(token, &claims, s.externalJWTKeyfunc)
	if err != nil {
		return gatewayClaims{}, fmt.Errorf("verify external bearer: %w", err)
	}
	if strings.TrimSpace(claims.OrganizationID) == "" {
		return gatewayClaims{}, fmt.Errorf("missing organization_id claim")
	}
	if strings.TrimSpace(claims.UserID) == "" {
		return gatewayClaims{}, fmt.Errorf("missing user_id claim")
	}
	if strings.TrimSpace(claims.ScopeID) == "" {
		return gatewayClaims{}, fmt.Errorf("missing scope_id claim")
	}
	if claims.Capabilities == nil {
		return gatewayClaims{}, fmt.Errorf("missing capabilities claim")
	}
	if claims.AdministrativeBypass == nil {
		return gatewayClaims{}, fmt.Errorf("missing administrative_bypass claim")
	}
	if claims.AgentACL == nil {
		return gatewayClaims{}, fmt.Errorf("missing agent_acl claim")
	}

	switch claims.ScopeType {
	case gatewayScopeOrganization:
		if claims.ScopeID != claims.OrganizationID {
			return gatewayClaims{}, fmt.Errorf("organization scope does not match organization_id")
		}
		if len(*claims.AgentACL) != 0 {
			return gatewayClaims{}, fmt.Errorf("organization scope cannot contain an Agent ACL")
		}
	case gatewayScopeWorkspace:
		claims.WorkspaceID = claims.ScopeID
	default:
		return gatewayClaims{}, fmt.Errorf("invalid scope_type claim")
	}
	return claims, nil
}

func (s *Service) resolveTenantRequestAuth(ctx context.Context, token, namespace string) (requestAuth, error) {
	review, err := s.reviewServiceAccountToken(ctx, token)
	if err != nil {
		return requestAuth{}, err
	}

	tenant, workspaceID, err := s.tenantScopeForNamespace(ctx, namespace)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return requestAuth{}, apiutil.NewError(
				http.StatusNotFound,
				"tenant_not_found",
				"tenant is not initialized",
				err,
			)
		}
		return requestAuth{}, err
	}

	err = s.authorizeServiceAccount(
		ctx,
		review.Status.User,
		authorizationv1.ResourceAttributes{
			Verb:     "use",
			Group:    agentzv1alpha1.SchemeGroupVersion.Group,
			Resource: "tenants",
			Name:     tenant.Name,
		},
		"tenant",
	)
	if err != nil {
		return requestAuth{}, err
	}

	return requestAuth{
		organizationID:  tenant.Spec.OrganizationID,
		tenantName:      tenant.Name,
		tenantNamespace: namespace,
		workspaceID:     workspaceID,
		actorType:       requestActorSystem,
	}, nil
}

func (s *Service) resolveAgentRequestAuth(r *http.Request, token string) (requestAuth, error) {
	review, err := s.reviewServiceAccountToken(r.Context(), token)
	if err != nil {
		return requestAuth{}, err
	}

	agentName, verb, ok := agentRequestAccess(r)
	if !ok {
		return requestAuth{}, apiutil.NewError(
			http.StatusForbidden,
			"forbidden",
			"internal caller is not authorized for route",
			fmt.Errorf("internal caller is not authorized for route %s %s", r.Method, r.URL.Path),
		)
	}

	user, err := serviceAccountUser(review.Status.User.Username)
	if err != nil {
		return requestAuth{}, apiutil.NewError(
			http.StatusUnauthorized,
			"unauthorized",
			"missing or invalid bearer token",
			err,
		)
	}
	if user.name != agentName {
		return requestAuth{}, apiutil.NewError(
			http.StatusForbidden,
			"forbidden",
			"internal caller is not authorized for agent",
			fmt.Errorf("serviceaccount %q cannot access agent %q", user.name, agentName),
		)
	}

	agt := &agentzv1alpha1.Agent{}
	agtKey := ctrlclient.ObjectKey{
		Name:      agentName,
		Namespace: user.namespace,
	}
	err = s.k8sClient.Get(
		r.Context(),
		agtKey,
		agt,
	)
	if err != nil {
		return requestAuth{}, apiutil.NewError(
			http.StatusForbidden,
			"forbidden",
			"internal caller is not authorized for agent",
			err,
		)
	}

	err = s.authorizeServiceAccount(
		r.Context(),
		review.Status.User,
		authorizationv1.ResourceAttributes{
			Verb:      verb,
			Group:     agentzv1alpha1.SchemeGroupVersion.Group,
			Resource:  "agents",
			Namespace: agt.Namespace,
			Name:      agt.Name,
		},
		"agent",
	)
	if err != nil {
		return requestAuth{}, err
	}

	tenant, workspaceID, err := s.tenantScopeForNamespace(r.Context(), agt.Namespace)
	if err != nil {
		return requestAuth{}, apiutil.NewError(
			http.StatusForbidden,
			"forbidden",
			"internal caller is not authorized for agent",
			err,
		)
	}

	return requestAuth{
		organizationID:  tenant.Spec.OrganizationID,
		tenantName:      tenant.Name,
		tenantNamespace: agt.Namespace,
		workspaceID:     workspaceID,
		actorType:       requestActorSystem,
		actorID:         user.namespace + ":" + user.name,
		actorName:       user.name,
	}, nil
}

func (s *Service) reviewServiceAccountToken(ctx context.Context, token string) (*authenticationv1.TokenReview, error) {
	review, err := s.k8s.AuthenticationV1().TokenReviews().Create(
		ctx,
		&authenticationv1.TokenReview{
			Spec: authenticationv1.TokenReviewSpec{
				Token:     token,
				Audiences: []string{s.cfg.InternalK8sTokenAudience},
			},
		},
		metav1.CreateOptions{},
	)
	if err != nil {
		return nil, fmt.Errorf("review internal bearer token: %w", err)
	}
	if !review.Status.Authenticated {
		return nil, apiutil.NewError(
			http.StatusUnauthorized,
			"unauthorized",
			"missing or invalid bearer token",
			fmt.Errorf("internal bearer token is not authenticated"),
		)
	}
	if !slices.Contains(review.Status.Audiences, s.cfg.InternalK8sTokenAudience) {
		return nil, apiutil.NewError(
			http.StatusUnauthorized,
			"unauthorized",
			"missing or invalid bearer token",
			fmt.Errorf("internal bearer token audience mismatch"),
		)
	}
	_, err = serviceAccountUser(review.Status.User.Username)
	if err != nil {
		return nil, apiutil.NewError(
			http.StatusUnauthorized,
			"unauthorized",
			"missing or invalid bearer token",
			err,
		)
	}
	return review, nil
}

func (s *Service) authorizeServiceAccount(ctx context.Context, user authenticationv1.UserInfo, resource authorizationv1.ResourceAttributes, kind string) error {
	sar, err := s.k8s.AuthorizationV1().SubjectAccessReviews().Create(
		ctx,
		&authorizationv1.SubjectAccessReview{
			Spec: authorizationv1.SubjectAccessReviewSpec{
				User:               user.Username,
				UID:                user.UID,
				Groups:             user.Groups,
				ResourceAttributes: &resource,
			},
		},
		metav1.CreateOptions{},
	)
	if err != nil {
		return fmt.Errorf("authorize internal bearer: %w", err)
	}
	if !sar.Status.Allowed {
		return apiutil.NewError(
			http.StatusForbidden,
			"forbidden",
			"internal caller is not authorized",
			fmt.Errorf(
				"internal caller is not authorized for %s %q: %s %s",
				kind,
				resource.Name,
				sar.Status.Reason,
				sar.Status.EvaluationError,
			),
		)
	}
	return nil
}

type serviceAccountName struct {
	namespace string
	name      string
}

func serviceAccountUser(username string) (serviceAccountName, error) {
	const prefix = "system:serviceaccount:"

	rest, ok := strings.CutPrefix(username, prefix)
	if !ok {
		return serviceAccountName{}, fmt.Errorf("internal bearer token is not a service account token")
	}

	namespace, name, ok := strings.Cut(rest, ":")
	if !ok || strings.TrimSpace(namespace) == "" || strings.TrimSpace(name) == "" {
		return serviceAccountName{}, fmt.Errorf("internal bearer token is not a service account token")
	}

	return serviceAccountName{
		namespace: namespace,
		name:      name,
	}, nil
}

func agentRequestAccess(r *http.Request) (string, string, bool) {
	agentName := strings.TrimSpace(chi.URLParam(r, "agentName"))
	if agentName == "" {
		return "", "", false
	}

	switch chi.RouteContext(r.Context()).RoutePattern() {
	case "/api/agent/{agentName}/dashboard":
		switch r.Method {
		case http.MethodGet:
			return agentName, "list-dashboards", true
		case http.MethodPost:
			return agentName, "create-dashboard", true
		}
	case "/api/agent/{agentName}/dashboard/{dashboardName}":
		switch r.Method {
		case http.MethodGet:
			return agentName, "get-dashboard", true
		case http.MethodDelete:
			return agentName, "delete-dashboard", true
		}
	case "/api/agent/{agentName}/dashboard/{dashboardName}/widget/{widgetName}/data":
		if r.Method == http.MethodPost {
			return agentName, "publish-dashboard-data", true
		}
	case "/api/workflow/{agentName}":
		return workflowAgentAccessRoot(agentName, r.Method)
	case "/api/workflow/{agentName}/schedule":
		if r.Method == http.MethodGet {
			return agentName, "list-workflow-schedules", true
		}
	case "/api/workflow/{agentName}/{workflowName}":
		if r.Method == http.MethodGet {
			return agentName, "get-workflow", true
		}
	case "/api/workflow/{agentName}/{workflowName}/schedule":
		return workflowAgentAccessSchedule(agentName, r.Method)
	case "/api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}":
		return workflowAgentAccessScheduleItem(agentName, r.Method)
	case "/api/workflow/{agentName}/{workflowName}/run/{runName}/status":
		if r.Method == http.MethodPatch {
			return agentName, "set-workflowrun-status", true
		}
	case "/api/workflow/{agentName}/{workflowName}/run/{runName}/nodes/{nodeName}/status":
		if r.Method == http.MethodPatch {
			return agentName, "set-workflowrun-status", true
		}
	case "/api/workflow/{agentName}/{workflowName}/run/{runName}/batches":
		if r.Method == http.MethodPost {
			return agentName, "submit-steps", true
		}
	case "/api/workflow/{agentName}/{workflowName}/run/{runName}/batches/{batchId}/cancel":
		if r.Method == http.MethodPost {
			return agentName, "cancel-steps", true
		}
	case "/api/workflow/{agentName}/{workflowName}/run/{runName}/steps":
		if r.Method == http.MethodGet {
			return agentName, "get-steps", true
		}
	case "/api/workflow/{agentName}/{workflowName}/run/{runName}/steps/receive":
		if r.Method == http.MethodPost {
			return agentName, "receive-steps", true
		}
	case "/api/workflow/{agentName}/{workflowName}/run/{runName}/artifacts/download":
		if r.Method == http.MethodPost {
			return agentName, "get-artifact", true
		}
	case "/api/workflow/{agentName}/{workflowName}/run/{runName}/artifacts/upload":
		if r.Method == http.MethodPost {
			return agentName, "put-artifact", true
		}
	}

	return "", "", false
}

func workflowAgentAccessRoot(agentName string, method string) (string, string, bool) {
	switch method {
	case http.MethodGet:
		return agentName, "list-workflows", true
	case http.MethodPost:
		return agentName, "create-workflow", true
	case http.MethodDelete:
		return agentName, "delete-workflows", true
	default:
		return "", "", false
	}
}

func workflowAgentAccessSchedule(agentName string, method string) (string, string, bool) {
	switch method {
	case http.MethodGet:
		return agentName, "list-workflow-schedules", true
	case http.MethodPost:
		return agentName, "create-workflow-schedule", true
	default:
		return "", "", false
	}
}

func workflowAgentAccessScheduleItem(agentName string, method string) (string, string, bool) {
	switch method {
	case http.MethodDelete:
		return agentName, "delete-workflow-schedule", true
	case http.MethodPut:
		return agentName, "update-workflow-schedule", true
	default:
		return "", "", false
	}
}

func requestAuthState(ctx context.Context) (requestAuth, bool) {
	auth, ok := ctx.Value(authContextKey{}).(requestAuth)
	return auth, ok
}

// authorizeStream binds browser streams to their live login session. Legacy
// bearers retain their expiry; authority changes reconnect all external streams.
func (s *Service) authorizeStream(ctx context.Context) (context.Context, context.CancelFunc, *apiutil.APIError) {
	auth, _ := requestAuthState(ctx)
	if auth.actorType == requestActorSystem {
		ctx, cancel := context.WithCancel(ctx)
		return ctx, cancel, nil
	}
	events, unsubscribe := s.streamAuthEvents.subscribe("")
	// The broker sends a subscription snapshot before subsequent changes.
	// Authorization below reads current grants after this checkpoint.
	<-events
	if !s.streamsReady.Load() {
		unsubscribe()
		return nil, nil, apiutil.NewError(http.StatusServiceUnavailable,
			"authorization_unavailable", "Stream authorization is unavailable", nil)
	}
	checkSession := func(ctx context.Context) (time.Time, error) {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return s.queries.GatewayGetBrowserSessionExpiry(ctx, gatewaydb.GatewayGetBrowserSessionExpiryParams{
			ID:     auth.claims.BrowserSessionID,
			UserID: auth.claims.UserID,
		})
	}
	var deadline time.Time
	if auth.claims != nil && auth.claims.ExpiresAt != nil {
		deadline = auth.claims.ExpiresAt.Time
	}
	browser := auth.claims != nil && auth.claims.BrowserSessionID != ""
	if browser {
		expiry, err := checkSession(ctx)
		if err != nil {
			unsubscribe()
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, nil, apiutil.NewError(http.StatusUnauthorized,
					"unauthorized", "Browser session has expired", err)
			}
			return nil, nil, apiutil.NewError(http.StatusServiceUnavailable,
				"authorization_unavailable", "Stream authorization is unavailable", err)
		}
		deadline = expiry
	}
	var cancel context.CancelFunc
	switch {
	case deadline.IsZero():
		ctx, cancel = context.WithCancel(ctx)
	default:
		ctx, cancel = context.WithDeadline(ctx, deadline)
	}
	go func() {
		defer unsubscribe()
		var ticks <-chan time.Time
		if browser {
			// Session deletion is not part of the authority notification feed.
			// Check it even on idle streams, and fail closed on store errors.
			ticker := time.NewTicker(15 * time.Second)
			defer ticker.Stop()
			ticks = ticker.C
		}
		for {
			select {
			case <-events:
				cancel()
				return
			case <-ctx.Done():
				return
			case <-ticks:
				_, err := checkSession(ctx)
				if err != nil {
					if !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil {
						slog.ErrorContext(ctx, "revalidate stream session", "error", err)
					}
					cancel()
					return
				}
			}
		}
	}()
	return ctx, cancel, nil
}

func tenantState(ctx context.Context) (tenantRequest, bool) {
	req, ok := ctx.Value(tenantContextKey{}).(tenantRequest)
	return req, ok
}

func tenantNamespace(ctx context.Context) (string, error) {
	auth, ok := requestAuthState(ctx)
	if ok && strings.TrimSpace(auth.tenantNamespace) != "" {
		return auth.tenantNamespace, nil
	}

	req, ok := tenantState(ctx)
	if !ok || req.tenant == nil {
		return "", fmt.Errorf("missing tenant context")
	}
	if strings.TrimSpace(req.tenant.Status.Namespace) == "" {
		return "", fmt.Errorf("tenant namespace is empty")
	}
	return req.tenant.Status.Namespace, nil
}

func tenantObject(ctx context.Context) (*agentzv1alpha1.Tenant, error) {
	req, ok := tenantState(ctx)
	if !ok || req.tenant == nil {
		return nil, fmt.Errorf("missing tenant context")
	}
	return req.tenant, nil
}

func tenantRoute(r *http.Request) bool {
	return chi.RouteContext(r.Context()).RoutePattern() == "/api/tenant"
}

func tenantReady(tenant *agentzv1alpha1.Tenant) bool {
	if tenant == nil {
		return false
	}
	for _, cond := range tenant.Status.Conditions {
		if cond.Type != agentzv1alpha1.TenantConditionReady {
			continue
		}
		return cond.Status == metav1.ConditionTrue
	}
	return false
}

func (s *Service) findTenant(ctx context.Context, auth requestAuth) (*agentzv1alpha1.Tenant, error) {
	organizationID := auth.organizationID
	if auth.claims != nil {
		organizationID = auth.claims.OrganizationID
	}
	if organizationID != "" {
		list := &agentzv1alpha1.TenantList{}
		selector := ctrlclient.MatchingLabels{
			agentzv1alpha1.TenantOrganizationIDLabel: agentzv1alpha1.ScopeNamespace(
				agentzv1alpha1.ResourceScopeOrganisation,
				organizationID,
			),
		}
		if err := s.k8sClient.List(ctx, list, selector); err != nil {
			return nil, fmt.Errorf("list tenants: %w", err)
		}
		var match *agentzv1alpha1.Tenant
		for i := range list.Items {
			tenant := &list.Items[i]
			if tenant.Spec.OrganizationID != organizationID {
				continue
			}
			if match != nil {
				return nil, apiutil.NewError(
					http.StatusConflict,
					"conflict",
					"multiple tenants represent the current Organisation",
					fmt.Errorf("duplicate tenant identity"),
				)
			}
			match = tenant
		}
		if match != nil {
			return match, nil
		}
		return nil, apierrors.NewNotFound(
			agentzv1alpha1.Resource("tenant"),
			organizationID,
		)
	}

	if auth.tenantName != "" {
		tenant := &agentzv1alpha1.Tenant{}
		err := s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Name: auth.tenantName}, tenant)
		if err != nil {
			return nil, err
		}
		return tenant, nil
	}

	tenant, _, err := s.tenantScopeForNamespace(ctx, auth.tenantNamespace)
	return tenant, err
}

func (s *Service) tenantScopeForNamespace(ctx context.Context, namespace string) (*agentzv1alpha1.Tenant, string, error) {
	tenant := &agentzv1alpha1.Tenant{}
	err := s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Name: namespace}, tenant)
	if err == nil {
		if tenant.Status.Namespace != namespace {
			return nil, "", apierrors.NewNotFound(
				agentzv1alpha1.Resource("tenant"),
				namespace,
			)
		}
		return tenant, "", nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, "", err
	}

	workspace := &agentzv1alpha1.Workspace{}
	err = s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Name: namespace}, workspace)
	if err != nil {
		return nil, "", err
	}
	expectedWorkspace := agentzv1alpha1.ScopeNamespace(
		agentzv1alpha1.ResourceScopeWorkspace,
		workspace.Spec.WorkspaceID,
	)
	if workspace.Name != expectedWorkspace || workspace.Status.Namespace != workspace.Name {
		return nil, "", apierrors.NewNotFound(
			agentzv1alpha1.Resource("workspace"),
			namespace,
		)
	}

	tenantName := agentzv1alpha1.ScopeNamespace(
		agentzv1alpha1.ResourceScopeOrganisation,
		workspace.Spec.OrganizationID,
	)
	err = s.k8sClient.Get(ctx, ctrlclient.ObjectKey{Name: tenantName}, tenant)
	if err != nil {
		return nil, "", err
	}
	inconsistentTenant := tenant.Spec.OrganizationID != workspace.Spec.OrganizationID ||
		tenant.Status.Namespace != tenant.Name
	if inconsistentTenant {
		return nil, "", apierrors.NewNotFound(
			agentzv1alpha1.Resource("tenant"),
			tenantName,
		)
	}
	return tenant, workspace.Spec.WorkspaceID, nil
}
