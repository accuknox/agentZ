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
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlclient "sigs.k8s.io/controller-runtime/pkg/client"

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
	workerAgent  *agentzv1alpha1.Agent
	authority    *streamAuthority
	claims       *gatewayClaims
	apiKeyID     string
	apiKeyAgent  string
	apiKeyExpiry time.Time
	// chatsURL is where people open the key's Agent's chats in AgentZ. A session ID completes it.
	chatsURL       string
	userID         string
	userName       string
	actorType      requestActorType
	actorID        string
	actorName      string
	organizationID string
	workspaceID    string
	workspaceType  agentzv1alpha1.WorkspaceType
	// installationID and workspaceUID are set once access to an agent on a
	// customer cluster is authorized.
	installationID string
	// targetID is the customer cluster an Organisation request selected.
	targetID        string
	workspaceUID    types.UID
	tenantName      string
	tenantNamespace string
}

// GetTenant handles GET /api/tenant.
func (s *Service) GetTenant(w http.ResponseWriter, r *http.Request) {
	auth, ok := requestAuthState(r.Context())
	if !ok || auth.claims == nil {
		apiutil.WriteError(w, r, apiutil.Unauthorized("missing bearer claims", errors.New("missing bearer claims")))
		return
	}

	tenant, err := s.findTenant(r.Context(), auth)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get tenant", err))
		return
	}

	view, err := s.tenantView(r.Context(), *auth.claims, tenant)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

// EnsureTenant handles PUT /api/tenant.
func (s *Service) EnsureTenant(w http.ResponseWriter, r *http.Request) {
	auth, ok := requestAuthState(r.Context())
	if !ok || auth.claims == nil {
		apiutil.WriteError(w, r, apiutil.Unauthorized("missing bearer claims", errors.New("missing bearer claims")))
		return
	}

	tenant, err := s.findTenant(r.Context(), auth)
	if apierrors.IsNotFound(err) {
		_, removalErr := s.db.queries.GatewayGetOrganizationRemoval(r.Context(), auth.claims.OrganizationID)
		if removalErr == nil {
			cause := errors.New("organization removal was requested")
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "organization_deleted", "This organization was deleted", cause))
			return
		}
		if !errors.Is(removalErr, pgx.ErrNoRows) {
			apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("read organization removal: %w", removalErr)))
			return
		}
		tenantName := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, auth.claims.OrganizationID)
		tenant = &agentzv1alpha1.Tenant{
			ObjectMeta: metav1.ObjectMeta{
				Name:   tenantName,
				Labels: map[string]string{agentzv1alpha1.TenantOrganizationIDLabel: tenantName},
			},
			Spec: agentzv1alpha1.TenantSpec{OrganizationID: auth.claims.OrganizationID},
		}
		err = s.kube.client.Create(r.Context(), tenant)
		if err != nil && !apierrors.IsAlreadyExists(err) {
			apiutil.WriteError(w, r, mapKubeHTTPError("create tenant", err))
			return
		}
		if err != nil {
			err = s.kube.authorityReader().Get(r.Context(), ctrlclient.ObjectKey{Name: tenantName}, tenant)
		}
		if err == nil && tenant.Spec.OrganizationID != auth.claims.OrganizationID {
			apiutil.WriteError(w, r, apiutil.Conflict("tenant identity conflicts with current state", errors.New("tenant identity conflict")))
			return
		}
	}
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get tenant", err))
		return
	}

	view, err := s.tenantView(r.Context(), *auth.claims, tenant)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, view)
}

func (s *Service) tenantView(ctx context.Context, claims gatewayClaims, tenant *agentzv1alpha1.Tenant) (gatewayapi.Tenant, error) {
	ready := apimeta.IsStatusConditionTrue(tenant.Status.Conditions, agentzv1alpha1.TenantConditionReady)
	degraded := apimeta.IsStatusConditionTrue(tenant.Status.Conditions, agentzv1alpha1.TenantConditionDegraded)
	phase := gatewayapi.BOOTSTRAPPING
	switch {
	case ready:
		phase = gatewayapi.READY
	case degraded:
		phase = gatewayapi.FAILED
	}

	capabilities, err := s.resolveResourceCapabilities(ctx, claims, "")
	if err != nil {
		return gatewayapi.Tenant{}, err
	}
	var clusterAddresses *[]string
	if s.cfg.SPIFFEWorkloadAPI != "" {
		clusterAddresses = &[]string{s.cfg.Enrollment.PublicGatewayAddress, s.cfg.Enrollment.PublicSPIREAddress}
	}
	return gatewayapi.Tenant{
		ByocEnabled:                     tenant.Spec.Experimental.BYOC,
		ClusterAddresses:                clusterAddresses,
		AllowClaudeSubscription:         new(tenant.Spec.AllowClaudeSubscription),
		SkillCapabilities:               capabilities.skill,
		McpConnectionCapabilities:       capabilities.mcp,
		SandboxCapabilities:             capabilities.sandbox,
		InferenceProviderCapabilities:   capabilities.inferenceProvider,
		GuardrailConnectionCapabilities: capabilities.guardrailConnection,
		GuardrailPolicyCapabilities:     capabilities.guardrailPolicy,
		GuardrailEventCapabilities:      capabilities.guardrailEvent,
		InferencePoolCapabilities:       capabilities.inferencePool,
		Phase:                           phase,
		Ready:                           ready,
		OrganizationId:                  tenant.Spec.OrganizationID,
	}, nil
}

func requireTenantRequest(s *Service) func(http.Handler) http.Handler {
	return s.tenantRequestWithAuth(s.resolveRequestAuth)
}

func (s *Service) tenantRequestWithAuth(resolve func(*http.Request) (requestAuth, error)) func(http.Handler) http.Handler {
	tenant := loadTenant(s)
	return func(next http.Handler) http.Handler {
		next = s.refuseRetired(s.requireWorkspaceFeatures(tenant(requireTenantReady(next))))
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodOptions {
				next.ServeHTTP(w, r)
				return
			}

			authority := s.streams.authority.Load()
			auth, err := resolve(r)
			auth.authority = authority
			if err != nil {
				apiErr, ok := err.(*apiutil.APIError)
				if !ok {
					apiErr = apiutil.Unauthorized("missing or invalid bearer token", err)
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

		cause := errors.New("generated operation capability mapping is missing or ambiguous")
		apiutil.WriteError(w, r, apiutil.Forbidden("operation has no unambiguous capability mapping", cause))
	})
}

func loadTenant(s *Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			auth, ok := requestAuthState(r.Context())
			if !ok {
				apiutil.WriteError(w, r, apiutil.Unauthorized("missing request auth", errors.New("missing request auth")))
				return
			}

			tenant, err := s.findTenant(r.Context(), auth)
			switch {
			case err == nil:
				ctx := context.WithValue(r.Context(), tenantContextKey{}, tenant)
				next.ServeHTTP(w, r.WithContext(ctx))
			case apierrors.IsNotFound(err):
				if tenantRoute(r) {
					next.ServeHTTP(w, r)
					return
				}
				apiutil.WriteError(w, r, apiutil.NewError(http.StatusNotFound, "tenant_not_found", "tenant is not initialized", err))
			default:
				if apiErr, ok := errors.AsType[*apiutil.APIError](err); ok {
					apiutil.WriteError(w, r, apiErr)
					return
				}
				apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			}
		})
	}
}

func requireTenantReady(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions || tenantRoute(r) {
			next.ServeHTTP(w, r)
			return
		}

		tenant, err := tenantObject(r.Context())
		if err != nil {
			apiutil.WriteError(w, r, apiutil.NewError(http.StatusNotFound, "tenant_not_found", "tenant is not initialized", err))
			return
		}
		ready := apimeta.IsStatusConditionTrue(tenant.Status.Conditions, agentzv1alpha1.TenantConditionReady)
		if ready {
			next.ServeHTTP(w, r)
			return
		}
		cause := fmt.Errorf("tenant %q is not ready", tenant.Name)
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "tenant_not_ready", "tenant is not ready", cause))
	})
}

func (s *Service) runAgentRowRepair(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	repair := func() {
		if err := s.repairAgentRows(ctx); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "repair agent rows", "error", err)
		}
	}
	repair()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			repair()
		case key := <-s.kube.resolver.deletedAgents:
			err := s.deleteMissingAgent(ctx, key.Namespace, key.Name)
			if err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "clean deleted agent", "agent", key, "error", err)
			}
		}
	}
}

func (s *Service) repairAgentRows(ctx context.Context) error {
	ctx, q, release, err := gatewayLocks(ctx, s.db.locks)
	if err != nil {
		return err
	}
	defer release()
	locked, err := q.GatewayTryLockResource(ctx, "agent-row-repair")
	if err != nil || !locked {
		return err
	}
	overdue, err := q.GatewayOverdueAgentDeletions(ctx)
	if err != nil {
		return err
	}
	for _, agent := range overdue {
		slog.WarnContext(ctx, "agent deletion overdue", "namespace", agent.TenantNamespace,
			"agent", agent.AgentName, "job_id", agent.DeletionJobID.Int64, "since", agent.DeletingAt.Time)
	}
	namespaces, err := q.GatewayAgentNamespaces(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, namespace := range namespaces {
		errs = append(errs, s.syncTenantAgentRows(ctx, namespace))
	}
	errs = append(errs, s.syncPlacedAgentRows(ctx))
	return errors.Join(errs...)
}

func (s *Service) deleteMissingAgent(ctx context.Context, namespace, name string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return s.requestAgentCleanup(ctx, namespace, name, true, time.Time{})
}

func (s *Service) syncTenantAgentRows(ctx context.Context, namespace string) error {
	if strings.TrimSpace(namespace) == "" {
		return nil
	}

	list := &agentzv1alpha1.AgentList{}
	err := s.kube.client.List(ctx, list, ctrlclient.InNamespace(namespace))
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("list tenant agents: %w", err)
	}

	live := make(map[string]struct{}, len(list.Items))
	for i := range list.Items {
		live[list.Items[i].Name] = struct{}{}
	}

	rows, err := s.db.queries.GatewayListCleanupAgents(ctx, namespace)
	if err != nil {
		return fmt.Errorf("list tenant agent rows: %w", err)
	}

	var errs []error
	for _, row := range rows {
		if _, ok := live[row.AgentName]; ok || row.Deleting {
			continue
		}
		err := s.deleteMissingAgent(ctx, namespace, row.AgentName)
		if err != nil {
			errs = append(errs, fmt.Errorf("delete stale agent row %q: %w", row.AgentName, err))
		}
	}
	return errors.Join(errs...)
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
		return requestAuth{}, apiutil.Unauthorized("missing or invalid bearer token", errors.New("missing bearer token"))
	}

	tenantNamespace := strings.TrimSpace(r.Header.Get(internalTenantNamespaceHeader))
	if tenantNamespace != "" {
		return s.resolveTenantRequestAuth(r.Context(), token, tenantNamespace)
	}

	claims, err := s.parseGatewayClaims(r.Context(), token)
	if err == nil {
		active, resolveErr := s.db.queries.GatewayIsActiveOrganizationMember(r.Context(), gatewaydb.GatewayIsActiveOrganizationMemberParams{
			UserID:         claims.UserID,
			OrganizationID: claims.OrganizationID,
		})
		if resolveErr != nil {
			return requestAuth{}, apiutil.Internal("unexpected server error", fmt.Errorf("resolve bearer Membership: %w", resolveErr))
		}
		if !active {
			return requestAuth{}, apiutil.Forbidden(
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

	return requestAuth{}, apiutil.Unauthorized("missing or invalid bearer token", err)
}

func (s *Service) parseGatewayClaims(ctx context.Context, token string) (gatewayClaims, error) {
	if s.externalJWTKeyfunc == nil {
		return gatewayClaims{}, errors.New("external JWT verification unavailable")
	}
	claims := gatewayClaims{}
	parser := jwt.NewParser(
		jwt.WithValidMethods([]string{jwt.SigningMethodES256.Alg()}),
		jwt.WithIssuer(s.cfg.ExternalJWTIssuer),
		jwt.WithAudience(s.cfg.ExternalJWTAudience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
	)

	_, err := parser.ParseWithClaims(token, &claims, s.externalJWTKeyfunc(ctx))
	if err != nil {
		return gatewayClaims{}, fmt.Errorf("verify external bearer: %w", err)
	}
	if strings.TrimSpace(claims.OrganizationID) == "" {
		return gatewayClaims{}, errors.New("missing organization_id claim")
	}
	if strings.TrimSpace(claims.UserID) == "" {
		return gatewayClaims{}, errors.New("missing user_id claim")
	}
	if strings.TrimSpace(claims.ScopeID) == "" {
		return gatewayClaims{}, errors.New("missing scope_id claim")
	}
	switch claims.ScopeType {
	case gatewayScopeOrganization:
		if claims.ScopeID != claims.OrganizationID {
			return gatewayClaims{}, errors.New("organization scope does not match organization_id")
		}
	case gatewayScopeWorkspace:
		claims.WorkspaceID = claims.ScopeID
	default:
		return gatewayClaims{}, errors.New("invalid scope_type claim")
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
			return requestAuth{}, apiutil.NewError(http.StatusNotFound, "tenant_not_found", "tenant is not initialized", err)
		}
		return requestAuth{}, err
	}

	attributes := authorizationv1.ResourceAttributes{
		Verb:     "use",
		Group:    agentzv1alpha1.SchemeGroupVersion.Group,
		Resource: "tenants",
		Name:     tenant.Name,
	}
	err = s.authorizeServiceAccount(ctx, review.Status.User, attributes, "tenant")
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
		return requestAuth{}, apiutil.Forbidden("internal caller is not authorized for route", fmt.Errorf(
			"internal caller is not authorized for route %s %s",
			r.Method,
			r.URL.Path,
		))
	}

	user, err := serviceAccountUser(review.Status.User.Username)
	if err != nil {
		return requestAuth{}, apiutil.Unauthorized("missing or invalid bearer token", err)
	}
	if user.name != agentName {
		return requestAuth{}, apiutil.Forbidden("internal caller is not authorized for agent", fmt.Errorf(
			"serviceaccount %q cannot access agent %q",
			user.name,
			agentName,
		))
	}

	agt := &agentzv1alpha1.Agent{}
	agtKey := ctrlclient.ObjectKey{Name: agentName, Namespace: user.namespace}
	err = s.kube.authorityReader().Get(r.Context(), agtKey, agt)
	if err != nil {
		return requestAuth{}, apiutil.Forbidden("internal caller is not authorized for agent", err)
	}

	attributes := authorizationv1.ResourceAttributes{
		Verb:      verb,
		Group:     agentzv1alpha1.SchemeGroupVersion.Group,
		Resource:  "agents",
		Namespace: agt.Namespace,
		Name:      agt.Name,
	}
	err = s.authorizeServiceAccount(r.Context(), review.Status.User, attributes, "agent")
	if err != nil {
		return requestAuth{}, err
	}

	if s.worker != nil {
		return s.workerIdentity(r.Context(), review.Status.User, agt)
	}
	active, err := s.db.queries.GatewayAgentExists(r.Context(), gatewaydb.GatewayAgentExistsParams{
		TenantNamespace: agt.Namespace,
		AgentName:       agt.Name,
	})
	if err != nil || !active {
		return requestAuth{}, apiutil.Forbidden("internal caller is not authorized for agent", err)
	}

	tenant, workspaceID, err := s.tenantScopeForNamespace(r.Context(), agt.Namespace)
	if err != nil {
		return requestAuth{}, apiutil.Forbidden("internal caller is not authorized for agent", err)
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
	request := &authenticationv1.TokenReview{
		Spec: authenticationv1.TokenReviewSpec{
			Token:     token,
			Audiences: []string{s.cfg.InternalK8sTokenAudience},
		},
	}
	review, err := s.kube.clientset.AuthenticationV1().TokenReviews().Create(ctx, request, metav1.CreateOptions{})
	if err != nil {
		return nil, fmt.Errorf("review internal bearer token: %w", err)
	}
	if !review.Status.Authenticated {
		return nil, apiutil.Unauthorized("missing or invalid bearer token", errors.New("internal bearer token is not authenticated"))
	}
	if !slices.Contains(review.Status.Audiences, s.cfg.InternalK8sTokenAudience) {
		return nil, apiutil.Unauthorized("missing or invalid bearer token", errors.New("internal bearer token audience mismatch"))
	}
	_, err = serviceAccountUser(review.Status.User.Username)
	if err != nil {
		return nil, apiutil.Unauthorized("missing or invalid bearer token", err)
	}
	return review, nil
}

func (s *Service) authorizeServiceAccount(ctx context.Context, user authenticationv1.UserInfo, resource authorizationv1.ResourceAttributes, kind string) error {
	request := &authorizationv1.SubjectAccessReview{
		Spec: authorizationv1.SubjectAccessReviewSpec{
			User:               user.Username,
			UID:                user.UID,
			Groups:             user.Groups,
			ResourceAttributes: &resource,
		},
	}
	sar, err := s.kube.clientset.AuthorizationV1().SubjectAccessReviews().Create(ctx, request, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("authorize internal bearer: %w", err)
	}
	if !sar.Status.Allowed {
		reason := sar.Status.Reason + " " + sar.Status.EvaluationError
		cause := fmt.Errorf("internal caller is not authorized for %s %q: %s", kind, resource.Name, reason)
		return apiutil.Forbidden("internal caller is not authorized", cause)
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
		return serviceAccountName{}, errors.New("internal bearer token is not a service account token")
	}

	namespace, name, ok := strings.Cut(rest, ":")
	if !ok || strings.TrimSpace(namespace) == "" || strings.TrimSpace(name) == "" {
		return serviceAccountName{}, errors.New("internal bearer token is not a service account token")
	}

	return serviceAccountName{namespace: namespace, name: name}, nil
}

// agentRouteVerbs maps each method and route an Agent's service account may
// call to the RBAC verb it needs on that Agent.
var agentRouteVerbs = map[string]string{
	"PUT /api/agent/{agentName}/dashboard/{dashboardName}":                                 "update-dashboard",
	"POST /api/agent/{agentName}/dashboard/{dashboardName}/query":                          "query-dashboard",
	"GET /api/agent/{agentName}/dashboard/{dashboardName}/widget/{widgetName}/rows":        "query-dashboard",
	"GET /api/agent/{agentName}/dashboard":                                                 "list-dashboards",
	"POST /api/agent/{agentName}/dashboard":                                                "create-dashboard",
	"GET /api/agent/{agentName}/dashboard/{dashboardName}":                                 "get-dashboard",
	"DELETE /api/agent/{agentName}/dashboard/{dashboardName}":                              "delete-dashboard",
	"POST /api/agent/{agentName}/dashboard/{dashboardName}/widget/{widgetName}/data":       "publish-dashboard-data",
	"GET /api/workflow/{agentName}":                                                        "list-workflows",
	"POST /api/workflow/{agentName}":                                                       "create-workflow",
	"DELETE /api/workflow/{agentName}":                                                     "delete-workflows",
	"GET /api/workflow/{agentName}/schedule":                                               "list-workflow-schedules",
	"GET /api/workflow/{agentName}/{workflowName}":                                         "get-workflow",
	"GET /api/workflow/{agentName}/{workflowName}/schedule":                                "list-workflow-schedules",
	"POST /api/workflow/{agentName}/{workflowName}/schedule":                               "create-workflow-schedule",
	"DELETE /api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}":              "delete-workflow-schedule",
	"PUT /api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}":                 "update-workflow-schedule",
	"POST /api/workflow/{agentName}/{workflowName}/schedule/{scheduleName}/run":            "start-workflow-run",
	"GET /api/workflow/{agentName}/{workflowName}/run":                                     "list-workflow-runs",
	"POST /api/workflow/{agentName}/{workflowName}/run":                                    "start-workflow-run",
	"GET /api/workflow/{agentName}/{workflowName}/run/{runName}":                           "get-workflow-run",
	"POST /api/workflow/{agentName}/{workflowName}/run/{runName}/cancel":                   "cancel-workflow-run",
	"PATCH /api/workflow/{agentName}/{workflowName}/run/{runName}/status":                  "set-workflowrun-status",
	"PATCH /api/workflow/{agentName}/{workflowName}/run/{runName}/nodes/{nodeName}/status": "set-workflowrun-status",
	"POST /api/agent/{agentName}/steps/{scope}/{scopeId}/batches":                          "submit-steps",
	"POST /api/agent/{agentName}/steps/{scope}/{scopeId}/batches/{batchId}/cancel":         "cancel-steps",
	"GET /api/agent/{agentName}/steps/{scope}/{scopeId}":                                   "get-steps",
	"POST /api/agent/{agentName}/steps/{scope}/{scopeId}/receive":                          "receive-steps",
	"POST /api/agent/{agentName}/steps/{scope}/{scopeId}/artifacts/download":               "get-artifact",
	"POST /api/agent/{agentName}/steps/{scope}/{scopeId}/artifacts/upload":                 "put-artifact",
}

func agentRequestAccess(r *http.Request) (string, string, bool) {
	agentName := strings.TrimSpace(chi.URLParam(r, "agentName"))
	if agentName == "" {
		return "", "", false
	}
	verb, ok := agentRouteVerbs[r.Method+" "+chi.RouteContext(r.Context()).RoutePattern()]
	if !ok {
		return "", "", false
	}
	return agentName, verb, true
}

func requestAuthState(ctx context.Context) (requestAuth, bool) {
	auth, ok := ctx.Value(authContextKey{}).(requestAuth)
	return auth, ok
}

func tenantNamespace(ctx context.Context) (string, error) {
	auth, ok := requestAuthState(ctx)
	if ok && strings.TrimSpace(auth.tenantNamespace) != "" {
		return auth.tenantNamespace, nil
	}

	tenant, err := tenantObject(ctx)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(tenant.Status.Namespace) == "" {
		return "", errors.New("tenant namespace is empty")
	}
	return tenant.Status.Namespace, nil
}

func tenantObject(ctx context.Context) (*agentzv1alpha1.Tenant, error) {
	tenant, ok := ctx.Value(tenantContextKey{}).(*agentzv1alpha1.Tenant)
	if !ok || tenant == nil {
		return nil, errors.New("missing tenant context")
	}
	return tenant, nil
}

func tenantRoute(r *http.Request) bool {
	return chi.RouteContext(r.Context()).RoutePattern() == "/api/tenant"
}

func (s *Service) findTenant(ctx context.Context, auth requestAuth) (*agentzv1alpha1.Tenant, error) {
	organizationID := auth.organizationID
	if auth.claims != nil {
		organizationID = auth.claims.OrganizationID
	}
	if organizationID != "" {
		list := &agentzv1alpha1.TenantList{}
		tenantName := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, organizationID)
		selector := ctrlclient.MatchingLabels{agentzv1alpha1.TenantOrganizationIDLabel: tenantName}
		if err := s.kube.client.List(ctx, list, selector); err != nil {
			return nil, fmt.Errorf("list tenants: %w", err)
		}
		var match *agentzv1alpha1.Tenant
		for i := range list.Items {
			tenant := &list.Items[i]
			if tenant.Spec.OrganizationID != organizationID {
				continue
			}
			if match != nil {
				cause := errors.New("duplicate tenant identity")
				return nil, apiutil.Conflict("multiple tenants represent the current Organisation", cause)
			}
			match = tenant
		}
		if match != nil {
			return match, nil
		}
		return nil, apierrors.NewNotFound(agentzv1alpha1.Resource("tenant"), organizationID)
	}

	if auth.tenantName != "" {
		tenant := &agentzv1alpha1.Tenant{}
		err := s.kube.client.Get(ctx, ctrlclient.ObjectKey{Name: auth.tenantName}, tenant)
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
	err := s.kube.client.Get(ctx, ctrlclient.ObjectKey{Name: namespace}, tenant)
	if err == nil {
		if tenant.Status.Namespace != namespace {
			return nil, "", apierrors.NewNotFound(agentzv1alpha1.Resource("tenant"), namespace)
		}
		return tenant, "", nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, "", err
	}

	workspace := &agentzv1alpha1.Workspace{}
	err = s.kube.client.Get(ctx, ctrlclient.ObjectKey{Name: namespace}, workspace)
	if err != nil {
		return nil, "", err
	}
	expectedWorkspace := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeWorkspace, workspace.Spec.WorkspaceID)
	if workspace.Name != expectedWorkspace || workspace.Status.Namespace != workspace.Name {
		return nil, "", apierrors.NewNotFound(agentzv1alpha1.Resource("workspace"), namespace)
	}

	tenantName := agentzv1alpha1.ScopeNamespace(agentzv1alpha1.ResourceScopeOrganisation, workspace.Spec.OrganizationID)
	err = s.kube.client.Get(ctx, ctrlclient.ObjectKey{Name: tenantName}, tenant)
	if err != nil {
		return nil, "", err
	}
	inconsistentTenant := tenant.Spec.OrganizationID != workspace.Spec.OrganizationID ||
		tenant.Status.Namespace != tenant.Name
	if inconsistentTenant {
		return nil, "", apierrors.NewNotFound(agentzv1alpha1.Resource("tenant"), tenantName)
	}
	return tenant, workspace.Spec.WorkspaceID, nil
}
