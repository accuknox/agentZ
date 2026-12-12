package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	workflowstore "github.com/accuknox/agentz/internal/gateway/workflow"
	"github.com/accuknox/agentz/internal/scope"
	"github.com/accuknox/agentz/internal/tool"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

func (s *Service) resolveAgentAccess(ctx context.Context, name string, operation authorization.Operation) (resourceAccess, *apiutil.APIError) {
	access := resourceAccess{operation: operation}
	if _, ok := operation.BearerScope(); !ok {
		return access, resourceForbidden(fmt.Errorf("agent operation %q is unknown", operation))
	}
	auth, ok := requestAuthState(ctx)
	if ok && auth.actorType == requestActorSystem {
		access.userID = auth.userID
		access.organizationID = auth.organizationID
		access.workspaceID = auth.workspaceID
		access.namespace = auth.tenantNamespace
		access.authorized = true
		return access, nil
	}
	if ok && auth.apiKeyID != "" {
		if operation != authorization.OperationUseSharedAgent {
			return access, resourceForbidden(fmt.Errorf("agent API key does not permit operation %q", operation))
		}
		access.userID = auth.userID
		access.organizationID = auth.organizationID
		access.workspaceID = auth.workspaceID
		access.namespace = auth.tenantNamespace
		access.authorized = true
		return access, nil
	}
	claims, apiErr := externalWorkspaceClaims(ctx)
	if apiErr != nil {
		return access, apiErr
	}
	if claims.WorkspaceID == "" {
		return access, resourceForbidden(errors.New("agent operations require a Workspace scope"))
	}
	access.userID = claims.UserID
	access.organizationID = claims.OrganizationID
	access.workspaceID = claims.WorkspaceID

	effective, err := authorization.New(s.db.queries).Resolve(ctx, authorization.Subject{
		UserID:         claims.UserID,
		OrganizationID: claims.OrganizationID,
	})
	if err != nil {
		return access, apiutil.Internal("unexpected server error", fmt.Errorf("resolve Agent permissions: %w", err))
	}
	access.effective = effective

	allowed, err := s.agentOperationAllowed(ctx, access, name, operation)
	if err != nil {
		return access, apiutil.Internal("unexpected server error", fmt.Errorf("resolve Agent access: %w", err))
	}
	if !allowed {
		return access, resourceForbidden(errors.New("effective Agent permission is missing"))
	}

	namespace, owner, apiErr := s.resolveResourceScope(ctx, claims.OrganizationID, claims.WorkspaceID, "Agent")
	if apiErr != nil {
		return access, apiErr
	}
	access.namespace = namespace
	access.owner = owner
	access.authorized = true
	return access, nil
}

func requireAgentBoundAccess(s *Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			agentName := chi.URLParam(r, "agentName")
			if agentName == "" {
				next.ServeHTTP(w, r)
				return
			}

			operation := authorization.OperationUseSharedAgent
			if strings.HasPrefix(r.URL.Path, "/api/secret/") {
				switch {
				case strings.HasSuffix(r.URL.Path, "/delete"):
					operation = authorization.OperationDeleteSharedSecret
				case r.Method == http.MethodGet || strings.HasSuffix(r.URL.Path, "/watch"):
					operation = authorization.OperationReadSharedSecret
				default:
					operation = authorization.OperationWriteSharedSecret
				}
			}

			access, apiErr := s.resolveAgentAccess(r.Context(), agentName, operation)
			if apiErr != nil {
				apiutil.WriteError(w, r, apiErr)
				return
			}

			auth, ok := requestAuthState(r.Context())
			if !ok {
				apiutil.WriteError(w, r, apiutil.RequestFailed(errors.New("missing request authentication")))
				return
			}
			auth.workspaceID = access.workspaceID
			auth.tenantNamespace = access.namespace
			ctx := context.WithValue(r.Context(), authContextKey{}, auth)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func (s *Service) agentOperationAllowed(ctx context.Context, access resourceAccess, name string, operation authorization.Operation) (bool, error) {
	scope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	if operation == authorization.OperationCreateAgent {
		return access.effective.Allows(scope, operation), nil
	}
	switch operation {
	case authorization.OperationListAgents, authorization.OperationWatchAgents:
		return access.effective.HasAccess(scope), nil
	}
	if name == "" || !access.effective.HasAccess(scope) {
		return false, nil
	}
	if operation == authorization.OperationUseSharedAgent {
		return s.resolveAgentUseAccess(ctx, access, name)
	}
	capabilities, err := s.agentCapabilityProjections(ctx, access, name)
	if err != nil {
		return false, err
	}
	capability, ok := capabilities[name]
	if !ok {
		return false, nil
	}
	switch operation {
	case authorization.OperationUpdateAgent:
		return capability.Modify, nil
	case authorization.OperationDeleteAgent:
		return capability.Delete, nil
	case authorization.OperationShareAuthoredAgent,
		authorization.OperationShareNonAuthoredAgent:
		return capability.Share, nil
	case authorization.OperationReadSharedSecret:
		return capability.ReadSecrets, nil
	case authorization.OperationWriteSharedSecret:
		return capability.WriteSecrets, nil
	case authorization.OperationDeleteSharedSecret:
		return capability.DeleteSecrets, nil
	default:
		return false, nil
	}
}

func (s *Service) isAgentOwner(ctx context.Context, access resourceAccess, name string) (bool, error) {
	row, err := s.db.queries.GatewayGetAgentOwner(ctx, gatewaydb.GatewayGetAgentOwnerParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		AgentName:      name,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return row.OwnerUserID == access.userID, nil
}

// ListAgents handles GET /api/agent.
func (s *Service) ListAgents(w http.ResponseWriter, r *http.Request, params gatewayapi.ListAgentsParams) {
	access, apiErr := s.resolveAgentAccess(r.Context(), "", authorization.OperationListAgents)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	ns := access.namespace

	limit := pageLimit(params.Limit)

	offset, apiErr := decodeOffsetPageToken(params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	agentNames := []string{}
	if params.AgentName != nil {
		agentNames = make([]string, 0, len(*params.AgentName))
		for _, name := range *params.AgentName {
			agentName, apiErr := validAgentName(name, "agent_name")
			if apiErr != nil {
				apiutil.WriteError(w, r, apiErr)
				return
			}
			agentNames = append(agentNames, agentName)
		}
	}

	capabilities, err := s.agentCapabilityProjections(r.Context(), access, "")
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	agentNames = usableAgentNames(agentNames, capabilities)
	if len(agentNames) == 0 {
		apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListAgentsResponse{
			Agents:        []gatewayapi.Agent{},
			NextPageToken: "",
		})
		return
	}
	sortBy := gatewayapi.ListAgentsParamsSortByResourceSortCreatedAt
	if params.SortBy != nil {
		sortBy = *params.SortBy
	}
	sortOrder := gatewayapi.ListAgentsParamsSortOrderDesc
	if params.SortOrder != nil {
		sortOrder = *params.SortOrder
	}

	items, next, err := s.listAgentItems(
		r.Context(),
		gatewaydb.GatewayListAgentsByNameParams{
			TenantNamespace: ns,
			Column2:         agentNames,
			SortBy:          string(sortBy),
			SortDesc:        sortOrder == gatewayapi.ListAgentsParamsSortOrderDesc,
			PageSize:        int32(limit + 1),
			PageOffset:      int32(offset),
		},
		capabilities,
		offset,
	)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListAgentsResponse{Agents: items, NextPageToken: next})
}

// CreateAgent handles POST /api/agent.
func (s *Service) CreateAgent(w http.ResponseWriter, r *http.Request) {
	access, apiErr := s.resolveAgentAccess(r.Context(), "", authorization.OperationCreateAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	ns := access.namespace

	var req gatewayapi.CreateAgentRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	auth, _ := requestAuthState(r.Context())
	codingMemoryEnabled := auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding &&
		req.Memory != nil &&
		req.Memory.Enabled
	if codingMemoryEnabled {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusForbidden, "feature_disabled", "memory is disabled in coding workspaces", nil))
		return
	}

	name, fields := validateCreateAgentRequest(req)
	envFields, serr := s.validateAgentSandbox(r.Context(), ns, req.Sandbox)
	fields = append(fields, envFields...)
	if serr != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(serr))
		return
	}
	var rawSkills []gatewayapi.ResourceReference
	if req.Skills != nil {
		rawSkills = *req.Skills
	}
	skills, skillFields, err := s.validateSkillRefs(r.Context(), ns, rawSkills)
	fields = append(fields, skillFields...)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}

	tx, err := s.db.pool.Begin(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("begin Agent creation: %w", err)))
		return
	}
	defer tx.Rollback(r.Context())

	q := gatewaydb.New(tx)
	_, err = q.GatewayLockOrganization(r.Context(), access.organizationID)
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("lock Agent quota", err))
		return
	}
	_, err = q.GatewayLockActiveWorkspace(r.Context(), gatewaydb.GatewayLockActiveWorkspaceParams{
		ID:             access.workspaceID,
		OrganizationID: access.organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("agent creation requires an active Workspace")))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("lock Agent Workspace: %w", err)))
		return
	}
	_, err = q.GatewayLockActiveOrganizationMember(r.Context(), gatewaydb.GatewayLockActiveOrganizationMemberParams{
		UserID:         access.userID,
		OrganizationID: access.organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("agent creation requires active membership")))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("lock Agent creator membership: %w", err)))
		return
	}
	effective, err := authorization.New(q).Resolve(r.Context(), authorization.Subject{
		UserID:         access.userID,
		OrganizationID: access.organizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("recheck Agent creation authority: %w", err)))
		return
	}
	scope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	if !effective.Allows(scope, authorization.OperationCreateAgent) {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("agent creation authority was revoked")))
		return
	}

	agt := s.agentFromCreateRequest(req, ns, access.owner, name)
	row, err := q.GatewayCreateAgent(r.Context(), gatewaydb.GatewayCreateAgentParams{TenantNamespace: ns, AgentName: name})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("create agent", err))
		return
	}

	_, err = q.GatewayCreateAgentOwner(r.Context(), gatewaydb.GatewayCreateAgentOwnerParams{
		AgentName:      name,
		CreatorUserID:  access.userID,
		OwnerUserID:    access.userID,
		WorkspaceID:    access.workspaceID,
		OrganizationID: access.organizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("create agent owner", err))
		return
	}

	agt.Spec.ResourceAudit = agentzv1alpha1.ResourceAudit{
		CreatedByUserID:      access.userID,
		LastModifiedByUserID: access.userID,
	}
	err = s.kube.client.Create(r.Context(), agt)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("create agent", err))
		return
	}
	err = createAgentEventTrail(r.Context(), q, agentEvent{
		access: access,
		name:   name,
		action: "agent.create",
		after: []gatewayapi.EventTrailField{
			{Field: gatewayapi.EventTrailFieldName, Value: name},
			{Field: gatewayapi.EventTrailFieldUserID, Value: access.userID},
		},
	})
	if err != nil {
		deleteErr := s.kube.client.Delete(r.Context(), agt)
		if deleteErr != nil && !apierrors.IsNotFound(deleteErr) {
			err = fmt.Errorf("%w; rollback Kubernetes Agent: %v", err, deleteErr)
		}
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if commitErr := tx.Commit(r.Context()); commitErr != nil {
		deleteErr := s.kube.client.Delete(r.Context(), agt)
		err = fmt.Errorf("commit Agent creation: %w", commitErr)
		if deleteErr != nil && !apierrors.IsNotFound(deleteErr) {
			err = fmt.Errorf("commit Agent creation: %w; rollback Kubernetes Agent: %v", commitErr, deleteErr)
		}
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}

	actors, err := s.resourceActors(r.Context(), agt.Spec.CreatedByUserID, agt.Spec.LastModifiedByUserID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusCreated, gatewayapi.Agent{
		Appearance:       agt.Spec.Appearance,
		Name:             row.AgentName,
		Sandbox:          req.Sandbox,
		Opencode:         &gatewayapi.AgentOpencodeConfig{Instruction: &agt.Spec.Instruction},
		AutoArchiveHours: agt.Spec.AutoArchiveHours,
		Browser:          gatewayapi.AgentBrowserConfig{Enabled: agt.Spec.Browser.Enabled},
		Memory:           gatewayapi.AgentMemoryConfig{Enabled: agt.Spec.Memory.Enabled},
		Skills:           skills,
		CreatedAt:        row.CreatedAt,
		ModifiedAt:       row.UpdatedAt,
		LastActivity:     row.UpdatedAt,
		Status:           gatewayapi.PROGRESSING,
		CreatedBy:        actors[agt.Spec.CreatedByUserID],
		LastModifiedBy:   actors[agt.Spec.LastModifiedByUserID],
	})
}

// UpdateAgent handles PUT /api/agent/{agentName}.
func (s *Service) UpdateAgent(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	var req gatewayapi.UpdateAgentRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	name, apiErr := validAgentName(agentName, "agentName")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	access, apiErr := s.resolveAgentAccess(r.Context(), name, authorization.OperationUpdateAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	ns := access.namespace

	auth, _ := requestAuthState(r.Context())
	codingMemoryEnabled := auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding &&
		req.Memory != nil &&
		req.Memory.Enabled
	if codingMemoryEnabled {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusForbidden, "feature_disabled", "memory is disabled in coding workspaces", nil))
		return
	}

	if req.Sandbox != nil {
		envFields, err := s.validateAgentSandbox(r.Context(), ns, *req.Sandbox)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if len(envFields) > 0 {
			apiutil.WriteError(w, r, invalidRequest(envFields...))
			return
		}
	}
	if req.Skills != nil {
		var skillFields []gatewayapi.FieldError
		_, skillFields, err := s.validateSkillRefs(r.Context(), ns, *req.Skills)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		if len(skillFields) > 0 {
			apiutil.WriteError(w, r, invalidRequest(skillFields...))
			return
		}
	}
	empty := req.Appearance == nil && req.Env == nil &&
		req.Sandbox == nil && req.Opencode == nil &&
		req.Memory == nil && req.Browser == nil && req.Skills == nil && req.AutoArchiveHours == nil
	if empty {
		apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{Field: "body", Message: "must include at least one mutable field"}))
		return
	}

	updated, row, apiErr := s.applyAgentUpdate(r.Context(), access, name, req)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	// SQL settings can commit after the Kubernetes informer event.
	s.kube.resolver.agents.publish(updated, false)

	status, _ := agentStatus(updated)
	since, stage := agentStatusDetail(updated, status)
	actors, err := s.resourceActors(r.Context(), updated.Spec.CreatedByUserID, updated.Spec.LastModifiedByUserID)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.Agent{
		Appearance:       updated.Spec.Appearance,
		Name:             row.AgentName,
		Sandbox:          resourceReferenceFromCRD(updated.Spec.SandboxRef),
		Opencode:         &gatewayapi.AgentOpencodeConfig{Instruction: &updated.Spec.Instruction},
		AutoArchiveHours: updated.Spec.AutoArchiveHours,
		Browser:          gatewayapi.AgentBrowserConfig{Enabled: updated.Spec.Browser.Enabled},
		Memory:           gatewayapi.AgentMemoryConfig{Enabled: updated.Spec.Memory.Enabled},
		CreatedAt:        row.CreatedAt,
		ModifiedAt:       row.UpdatedAt,
		LastActivity:     row.UpdatedAt,
		Status:           status,
		StatusSince:      since,
		WakeStage:        stage,
		Skills:           resourceReferencesFromCRD(updated.Spec.Skills),
		CreatedBy:        actors[updated.Spec.CreatedByUserID],
		LastModifiedBy:   actors[updated.Spec.LastModifiedByUserID],
	})
}

// applyAgentUpdate holds the Agent row across the Kubernetes write, so only a
// failure after that write needs compensation.
func (s *Service) applyAgentUpdate(ctx context.Context, access resourceAccess, name string, req gatewayapi.UpdateAgentRequest) (*agentzv1alpha1.Agent, gatewaydb.Agent, *apiutil.APIError) {
	tx, err := s.db.workflows.Begin(ctx)
	if err != nil {
		return nil, gatewaydb.Agent{}, apiutil.RequestFailed(fmt.Errorf("begin Agent update: %w", err))
	}
	defer tx.Rollback(context.WithoutCancel(ctx))

	row, err := gatewaydb.New(tx).GatewayTouchAgent(ctx, gatewaydb.GatewayTouchAgentParams{
		TenantNamespace: access.namespace,
		AgentName:       name,
		UpdatedAt:       time.Now().UTC(),
	})
	if err != nil {
		return nil, row, mapGatewayStoreError("update agent", err)
	}

	var before, updated *agentzv1alpha1.Agent
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		agt := &agentzv1alpha1.Agent{}
		err := s.kube.authorityReader().Get(ctx, types.NamespacedName{Namespace: access.namespace, Name: name}, agt)
		if err != nil {
			return err
		}
		before = agt.DeepCopy()
		applyUpdateAgentRequest(agt, req)
		agt.Spec.LastModifiedByUserID = access.userID
		updated = agt
		return s.kube.client.Update(ctx, agt)
	})
	if err != nil {
		return nil, row, mapKubeHTTPError("update agent", err)
	}

	err = commitAgentUpdate(ctx, tx, agentEvent{
		access: access,
		name:   name,
		action: "agent.modify",
		before: agentConfigurationEventTrailFields(name, before),
		after:  agentConfigurationEventTrailFields(name, updated),
	}, req.AutoArchiveHours != nil)
	if err != nil {
		s.restoreAgentSpec(ctx, before, updated)
		return nil, row, apiutil.RequestFailed(err)
	}
	return updated, row, nil
}

func commitAgentUpdate(ctx context.Context, tx pgx.Tx, event agentEvent, policyChanged bool) error {
	q := gatewaydb.New(tx)
	if policyChanged {
		if err := q.GatewayNotifyChatSessionPolicy(ctx); err != nil {
			return fmt.Errorf("notify session policy: %w", err)
		}
	}
	if err := createAgentEventTrail(ctx, q, event); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit Agent update: %w", err)
	}
	return nil
}

// restoreAgentSpec compensates an Agent update whose SQL record failed. It
// outlives the request, and leaves the Agent alone once another writer changed
// its spec. Generation, unlike resourceVersion, ignores controller status writes.
func (s *Service) restoreAgentSpec(ctx context.Context, before, updated *agentzv1alpha1.Agent) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	key := client.ObjectKeyFromObject(updated)
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		current := &agentzv1alpha1.Agent{}
		if err := s.kube.authorityReader().Get(ctx, key, current); err != nil {
			return err
		}
		if current.Generation != updated.Generation {
			slog.WarnContext(ctx, "Agent changed after a failed update, keeping the newer spec", "agent", key)
			return nil
		}
		current.Spec = before.Spec
		return s.kube.client.Update(ctx, current)
	})
	if err != nil {
		slog.ErrorContext(ctx, "failed to restore Agent after a failed update", "agent", key, "err", err)
	}
}

// DeleteAgent handles DELETE /api/agent/{agentName}.
func (s *Service) DeleteAgent(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	agentName, apiErr := validAgentName(agentName, "agentName")
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationDeleteAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	ns := access.namespace

	tx, err := s.db.workflows.Begin(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("begin Agent deletion: %w", err)))
		return
	}
	defer tx.Rollback(r.Context())

	workflows, err := workflowstore.LockDefinitions(r.Context(), tx, ns, agentName, nil)
	if err != nil {
		apiutil.WriteError(w, r, workflowstore.MapMutationError(err))
		return
	}
	if err := workflowstore.RequireUnlocked(workflows); err != nil {
		apiutil.WriteError(w, r, workflowstore.MapMutationError(err))
		return
	}

	q := gatewaydb.New(tx)
	threads, err := q.GatewayLockAgentChatSessions(r.Context(), gatewaydb.GatewayLockAgentChatSessionsParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agentName,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if slices.Contains(threads, true) {
		apiutil.WriteError(w, r, apiutil.NewError(http.StatusConflict, "thread_locked", "Unlock this agent's chats before deleting it", nil))
		return
	}
	_, err = q.GatewayLockAgentRow(r.Context(), gatewaydb.GatewayLockAgentRowParams{TenantNamespace: ns, AgentName: agentName})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("get agent", err))
		return
	}
	owner, err := q.GatewayLockAgentOwner(r.Context(), gatewaydb.GatewayLockAgentOwnerParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		AgentName:      agentName,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, agentNotFound(agentName))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("lock Agent owner: %w", err)))
		return
	}
	agt := &agentzv1alpha1.Agent{}
	agt.Namespace, agt.Name = ns, agentName
	err = s.kube.client.Delete(r.Context(), agt, client.PropagationPolicy(metav1.DeletePropagationBackground))
	if err != nil && !apierrors.IsNotFound(err) {
		apiutil.WriteError(w, r, mapKubeHTTPError("delete agent", err))
		return
	}

	if err := s.deleteAgentSecretResources(r.Context(), ns, agentName); err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("delete agent secrets", err))
		return
	}

	ownerRows, err := q.GatewayDeleteAgentOwner(r.Context(), gatewaydb.GatewayDeleteAgentOwnerParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		AgentName:      agentName,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("delete agent owner", err))
		return
	}
	if ownerRows != 1 {
		apiutil.WriteError(w, r, agentNotFound(agentName))
		return
	}

	rows, err := q.GatewayDeleteAgent(r.Context(), gatewaydb.GatewayDeleteAgentParams{
		TenantNamespace: ns,
		AgentName:       agentName,
	})
	if err != nil {
		apiutil.WriteError(w, r, mapGatewayStoreError("delete agent", err))
		return
	}
	if rows == 0 {
		apiutil.WriteError(w, r, apiutil.NotFound("agent not found", errAgentNotFound))
		return
	}
	err = q.GatewayDeleteAgentChatSessions(r.Context(), gatewaydb.GatewayDeleteAgentChatSessionsParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agentName,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("delete Agent chat sessions: %w", err)))
		return
	}
	err = q.GatewayClearAgentChatPreferences(r.Context(), gatewaydb.GatewayClearAgentChatPreferencesParams{
		WorkspaceID: access.workspaceID,
		AgentName:   agentName,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("clear Agent chat preferences: %w", err)))
		return
	}
	err = createAgentEventTrail(r.Context(), q, agentEvent{
		access: access,
		name:   agentName,
		action: "agent.delete",
		before: []gatewayapi.EventTrailField{
			{Field: gatewayapi.EventTrailFieldName, Value: agentName},
			{Field: gatewayapi.EventTrailFieldUserID, Value: owner.OwnerUserID},
		},
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("commit Agent deletion: %w", err)))
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// GetAgentOwner handles GET /api/agent/{agentName}/owner.
func (s *Service) GetAgentOwner(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	agentName, access, apiErr := s.resolveNamedAgent(r.Context(), agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	row, err := s.db.queries.GatewayGetAgentOwner(r.Context(), gatewaydb.GatewayGetAgentOwnerParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		AgentName:      agentName,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, agentNotFound(agentName))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("get Agent owner: %w", err)))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, agentOwnerResponse(row))
}

// TransferAgentOwner handles PUT /api/agent/{agentName}/owner.
func (s *Service) TransferAgentOwner(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	agentName, access, apiErr := s.resolveNamedAgent(r.Context(), agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	var req gatewayapi.TransferAgentOwnerRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if strings.TrimSpace(req.OwnerUserId) == "" {
		apiutil.WriteError(w, r, invalidRequest(gatewayapi.FieldError{Field: "owner_user_id", Message: "required"}))
		return
	}

	scope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	owner, err := s.isAgentOwner(r.Context(), access, agentName)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("resolve Agent owner: %w", err)))
		return
	}
	if !owner && !access.effective.CanAdminister(scope) {
		denied := errors.New("agent ownership transfer requires owner or administrator authority")
		apiutil.WriteError(w, r, resourceForbidden(denied))
		return
	}
	tx, err := s.db.pool.Begin(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("begin Agent owner transfer: %w", err)))
		return
	}
	defer tx.Rollback(r.Context())

	q := gatewaydb.New(tx)
	_, err = q.GatewayLockActiveWorkspace(r.Context(), gatewaydb.GatewayLockActiveWorkspaceParams{
		ID:             access.workspaceID,
		OrganizationID: access.organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("agent ownership transfer requires an active Workspace")))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("lock Agent Workspace: %w", err)))
		return
	}
	_, err = q.GatewayLockActiveOrganizationMember(r.Context(), gatewaydb.GatewayLockActiveOrganizationMemberParams{
		UserID:         req.OwnerUserId,
		OrganizationID: access.organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("new owner requires active membership")))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("lock new Agent owner membership: %w", err)))
		return
	}

	effective, err := authorization.New(q).Resolve(r.Context(), authorization.Subject{
		UserID:         req.OwnerUserId,
		OrganizationID: access.organizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("resolve new Agent owner permissions: %w", err)))
		return
	}
	hasWorkspace := effective.HasAccess(scope)
	canCreate := effective.Allows(scope, authorization.OperationCreateAgent)
	if !hasWorkspace || !canCreate {
		denied := errors.New("new owner requires independent Workspace access and Agent Author")
		apiutil.WriteError(w, r, resourceForbidden(denied))
		return
	}

	previous, err := q.GatewayLockAgentOwner(r.Context(), gatewaydb.GatewayLockAgentOwnerParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		AgentName:      agentName,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, agentNotFound(agentName))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("get Agent owner before transfer: %w", err)))
		return
	}
	if previous.OwnerUserID != access.userID && !access.effective.CanAdminister(scope) {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("agent ownership changed before transfer")))
		return
	}

	row, err := q.GatewayTransferAgentOwner(r.Context(), gatewaydb.GatewayTransferAgentOwnerParams{
		UpdatedAt:      pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
		WorkspaceID:    access.workspaceID,
		AgentName:      agentName,
		OrganizationID: access.organizationID,
		OwnerUserID:    req.OwnerUserId,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, agentNotFound(agentName))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("transfer Agent owner: %w", err)))
		return
	}
	err = createAgentEventTrail(r.Context(), q, agentEvent{
		access: access,
		name:   agentName,
		action: "agent.owner.transfer",
		before: []gatewayapi.EventTrailField{
			{Field: gatewayapi.EventTrailFieldName, Value: agentName},
			{Field: gatewayapi.EventTrailFieldUserID, Value: previous.OwnerUserID},
		},
		after: []gatewayapi.EventTrailField{
			{Field: gatewayapi.EventTrailFieldName, Value: agentName},
			{Field: gatewayapi.EventTrailFieldUserID, Value: row.OwnerUserID},
		},
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("commit Agent owner transfer: %w", err)))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, agentOwnerResponse(row))
}

// ListAgentShares handles GET /api/agent/{agentName}/share.
type agentShareAuthority uint8

const (
	agentShareDenied agentShareAuthority = iota
	agentShareOwn
	agentShareAll
)

// ListAgentShares lists grants and their capabilities for an agent.
func (s *Service) ListAgentShares(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.ListAgentSharesParams) {
	agentName, access, apiErr := s.resolveNamedAgent(r.Context(), agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	authority, err := s.resolveAgentShareAuthority(r.Context(), access, agentName)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if authority == agentShareDenied {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("agent Share authority is missing")))
		return
	}
	limit := pageLimit(params.Limit)
	cursor, cursorSet, apiErr := decodeCursorPageToken[agentSharePageCursor](params.PageToken)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	shares, next, err := s.agentShares(r.Context(), agentShareQuery{
		access:    access,
		agentName: agentName,
		manageAll: authority == agentShareAll,
		cursor:    cursor,
		cursorSet: cursorSet,
		limit:     limit,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListAgentSharesResponse{NextPageToken: next, Shares: shares})
}

// ListAgentAccessTargets handles GET /api/agent/{agentName}/access-targets.
func (s *Service) ListAgentAccessTargets(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	agentName, access, apiErr := s.resolveNamedAgent(r.Context(), agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	projections, err := s.agentCapabilityProjections(r.Context(), access, agentName)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	capabilities, ok := projections[agentName]
	if !ok || (!capabilities.Share && !capabilities.ManageOwnership) {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("agent access management authority is missing")))
		return
	}
	owner, err := s.db.queries.GatewayGetAgentOwner(r.Context(), gatewaydb.GatewayGetAgentOwnerParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		AgentName:      agentName,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("resolve Agent Share exclusions: %w", err)))
		return
	}

	workspaceID := pgtype.Text{String: access.workspaceID, Valid: true}
	rows, err := s.db.queries.GatewayListAgentAccessTargets(r.Context(), gatewaydb.GatewayListAgentAccessTargetsParams{
		WorkspaceID:    workspaceID,
		OrganizationID: access.organizationID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("list Agent Share targets: %w", err)))
		return
	}

	targetRows := make(map[string]gatewaydb.GatewayListAgentAccessTargetsRow, len(rows))
	targetActions := make(map[string][]gatewaydb.PermissionAction, len(rows))
	for _, row := range rows {
		key := row.Kind + "\x00" + row.ID
		targetRows[key] = row
		if row.Action.Valid {
			targetActions[key] = append(targetActions[key], row.Action.PermissionAction)
		}
	}
	shareCapabilities := []gatewaydb.AgentShareCapability{
		gatewaydb.AgentShareCapabilityUseShared,
		gatewaydb.AgentShareCapabilityShareNonAuthored,
		gatewaydb.AgentShareCapabilityReadSharedSecret,
		gatewaydb.AgentShareCapabilityWriteSharedSecret,
		gatewaydb.AgentShareCapabilityDeleteSharedSecret,
	}
	targets := make([]gatewayapi.AgentAccessTarget, 0, len(targetRows))
	for key, row := range targetRows {
		var kind gatewayapi.AgentAccessTargetKind
		switch row.Kind {
		case "user":
			kind = gatewayapi.AgentAccessTargetKindUser
		case "team":
			kind = gatewayapi.AgentAccessTargetKindTeam
		default:
			apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("unknown Agent Share target kind %q", row.Kind)))
			return
		}
		capabilities := make([]gatewayapi.AgentShareCapability, 0, len(shareCapabilities))
		excludedFromSharing := kind == gatewayapi.AgentAccessTargetKindUser &&
			(row.ID == access.userID || row.ID == owner.OwnerUserID)
		for _, capability := range shareCapabilities {
			if excludedFromSharing {
				break
			}
			eligible, err := authorization.CanReceiveAgentShare(
				access.workspaceID,
				targetActions[key],
				row.Administrator,
				[]gatewaydb.AgentShareCapability{capability},
			)
			if err != nil {
				apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("resolve Agent Share target capabilities: %w", err)))
				return
			}
			if eligible {
				apiCapability, known := agentShareAPICapability(capability)
				if !known {
					apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("unknown Agent Share capability %q", capability)))
					return
				}
				capabilities = append(capabilities, apiCapability)
			}
		}
		canOwn := kind == gatewayapi.AgentAccessTargetKindUser &&
			(row.Administrator || slices.Contains(targetActions[key], gatewaydb.PermissionActionAuthor))
		target := gatewayapi.AgentAccessTarget{
			CanOwn:       canOwn,
			Capabilities: capabilities,
			Id:           row.ID,
			Kind:         kind,
			Label:        row.Label,
		}
		if kind == gatewayapi.AgentAccessTargetKindUser {
			target.Email = &row.Email
		}
		if row.Image.Valid {
			target.Image = &row.Image.String
		}
		targets = append(targets, target)
	}
	slices.SortFunc(targets, func(a, b gatewayapi.AgentAccessTarget) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), strings.Compare(a.Label, b.Label), strings.Compare(a.Id, b.Id))
	})
	apiutil.WriteJSON(w, http.StatusOK, gatewayapi.ListAgentAccessTargetsResponse{Targets: targets})
}

// UpsertAgentShare handles POST /api/agent/{agentName}/share.
func (s *Service) UpsertAgentShare(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath) {
	agentName, access, apiErr := s.resolveNamedAgent(r.Context(), agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}

	var req gatewayapi.UpsertAgentShareRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	targetUser, targetTeam, fields := validateAgentShareTarget(req, access.userID)
	caps, capFields := agentShareCapabilities(req.Capabilities)
	fields = append(fields, capFields...)
	if len(fields) > 0 {
		apiutil.WriteError(w, r, invalidRequest(fields...))
		return
	}

	authority, err := s.resolveAgentShareAuthority(r.Context(), access, agentName)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if authority == agentShareDenied {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("agent Share authority is missing")))
		return
	}
	if targetTeam.Valid {
		exists, err := s.db.queries.GatewayTeamExists(r.Context(), gatewaydb.GatewayTeamExistsParams{
			TeamID:         targetTeam.String,
			OrganizationID: access.organizationID,
		})
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("resolve Agent Share Team: %w", err)))
			return
		}
		if !exists {
			denied := errors.New("agent Share Team does not exist in this Organisation")
			apiutil.WriteError(w, r, resourceForbidden(denied))
			return
		}
	}
	eligible, err := s.recipientCanUseAgent(r.Context(), agentShareRecipient{
		organizationID: access.organizationID,
		workspaceID:    access.workspaceID,
		user:           targetUser,
		team:           targetTeam,
		capabilities:   caps,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if !eligible {
		message := "recipient is not eligible for requested Agent Share capabilities"
		if targetTeam.Valid {
			message = "team is not eligible for requested Agent Share capabilities"
		}
		cause := errors.New(message)
		apiutil.WriteError(w, r, resourceForbidden(cause))
		return
	}

	row, err := s.createAgentShare(r.Context(), agentShareMutation{
		access:       access,
		agentName:    agentName,
		targetUser:   targetUser,
		targetTeam:   targetTeam,
		capabilities: caps,
	})
	if err != nil {
		if errors.Is(err, errAgentShareOwnerTarget) {
			apiutil.WriteError(w, r, apiutil.BadRequest(
				err.Error(),
				errBadRequest,
				gatewayapi.FieldError{Field: "target_user_id", Message: err.Error()},
			))
			return
		}
		issuedByOther := errors.Is(err, errAgentShareIssuedByOther)
		authorityRevoked := errors.Is(err, errAgentShareAuthorityRevoked)
		if issuedByOther || authorityRevoked {
			apiutil.WriteError(w, r, resourceForbidden(err))
			return
		}
		apiutil.WriteError(w, r, mapGatewayStoreError("create Agent Share", err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, row)
}

// DeleteAgentShare handles DELETE /api/agent/{agentName}/share/{shareId}.
func (s *Service) DeleteAgentShare(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, shareID gatewayapi.AgentShareIDPath) {
	agentName, access, apiErr := s.resolveNamedAgent(r.Context(), agentName)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	shareID = strings.TrimSpace(shareID)
	if shareID == "" {
		apiutil.WriteError(w, r, apiutil.BadRequest("shareId is required", errBadRequest))
		return
	}

	share, err := s.db.queries.GatewayGetAgentShare(r.Context(), gatewaydb.GatewayGetAgentShareParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		AgentName:      agentName,
		ID:             shareID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		apiutil.WriteError(w, r, agentShareNotFound(shareID))
		return
	}
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("get Agent Share: %w", err)))
		return
	}
	authority, err := s.resolveAgentShareAuthority(r.Context(), access, agentName)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	denied := authority == agentShareDenied
	wrongOwner := authority == agentShareOwn && share.CreatedBy != access.userID
	if denied || wrongOwner {
		apiutil.WriteError(w, r, resourceForbidden(errors.New("agent Share delete authority is missing")))
		return
	}

	tx, err := s.db.pool.Begin(r.Context())
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("begin Agent Share delete: %w", err)))
		return
	}
	defer tx.Rollback(r.Context())

	q := gatewaydb.New(tx)
	rows, err := q.GatewayDeleteAgentShare(r.Context(), gatewaydb.GatewayDeleteAgentShareParams{
		ID:             shareID,
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("delete Agent Share: %w", err)))
		return
	}
	if rows == 0 {
		apiutil.WriteError(w, r, agentShareNotFound(shareID))
		return
	}
	err = createAgentEventTrail(r.Context(), q, agentEvent{
		access: access,
		name:   agentName,
		action: "agent.share.delete",
		before: agentShareEventTrailFields(agentName, share),
		after:  []gatewayapi.EventTrailField{{Field: gatewayapi.EventTrailFieldName, Value: agentName}},
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("commit Agent Share delete: %w", err)))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// WatchAgents handles POST /api/agent/watch.
func (s *Service) WatchAgents(w http.ResponseWriter, r *http.Request) {
	s.serveStream(w, r, func(r *http.Request, wake chan<- struct{}) (*stream, *apiutil.APIError) {
		access, apiErr := s.resolveAgentAccess(r.Context(), "", authorization.OperationWatchAgents)
		if apiErr != nil {
			return nil, apiErr
		}
		var req gatewayapi.WatchAgentsRequest
		if apiErr := apiutil.DecodeJSONBody(r, &req, true); apiErr != nil {
			return nil, apiErr
		}
		agentNames := []string{}
		for _, name := range ptr.Deref(req.AgentNames, nil) {
			agentName, apiErr := validAgentName(name, "agent_names")
			if apiErr != nil {
				return nil, apiErr
			}
			agentNames = append(agentNames, agentName)
		}
		agents := s.kube.resolver.agents.watch(r.Context(), access.namespace, func(agt *agentzv1alpha1.Agent) bool {
			return len(agentNames) == 0 || slices.Contains(agentNames, agt.Name)
		}, wake)
		sent := sentItems[gatewayapi.Agent]{}
		// A deletion alone does not relist: the Agent's row may outlive it
		// until the deleting transaction commits.
		relist := true
		return &stream{update: func(ctx context.Context, out sseWriter) (time.Duration, error) {
			var deleted []gatewayapi.Agent
			for _, c := range agents.take() {
				if !c.deleted {
					relist = true
				} else if item, ok := sent.forget(c.object.Name); ok {
					item.Status = gatewayapi.DELETED
					deleted = append(deleted, item)
				}
			}
			if len(deleted) > 0 {
				if err := out.send("DELETE", gatewayapi.WatchAgentsEvent{Agents: deleted}); err != nil {
					return 0, err
				}
			}
			if !relist {
				return 0, nil
			}
			relist = false
			capabilities, err := s.agentCapabilityProjections(ctx, access, "")
			if err != nil {
				return 0, err
			}
			names := usableAgentNames(slices.Clone(agentNames), capabilities)
			if len(names) == 0 {
				return 0, nil
			}
			items, _, err := s.listAgentItems(ctx, gatewaydb.GatewayListAgentsByNameParams{
				TenantNamespace: access.namespace,
				Column2:         names,
				SortBy:          string(gatewayapi.ListAgentsParamsSortByResourceSortCreatedAt),
				SortDesc:        true,
				PageSize:        201,
			}, capabilities, 0)
			if err != nil {
				return 0, err
			}
			changed, err := sent.changed(items, func(item gatewayapi.Agent) string { return item.Name })
			if err != nil || len(changed) == 0 {
				return 0, err
			}
			return 0, out.send("", gatewayapi.WatchAgentsEvent{Agents: changed})
		}}, nil
	})
}

func (s *Service) resolveAgentUseAccess(ctx context.Context, access resourceAccess, name string) (bool, error) {
	rows, err := s.agentRelationships(ctx, access, name)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	agent := authorization.Agent{Name: name, OwnerUserID: rows[0].OwnerUserID}
	for _, row := range rows {
		if row.AgentName != name || row.OwnerUserID != agent.OwnerUserID {
			return false, errors.New("inconsistent agent relationship")
		}
		if row.Capability.Valid {
			agent.ShareGrants = append(agent.ShareGrants, row.Capability.AgentShareCapability)
		}
	}
	return access.effective.CanUseAgent(authorization.Scope{OrganizationID: access.organizationID, WorkspaceID: access.workspaceID}, agent)
}

func (s *Service) agentRelationships(ctx context.Context, access resourceAccess, agentName string) ([]gatewaydb.GatewayListAgentRelationshipsRow, error) {
	rows, err := s.db.queries.GatewayListAgentRelationships(ctx, gatewaydb.GatewayListAgentRelationshipsParams{
		UserID:         pgtype.Text{String: access.userID, Valid: true},
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		AgentName:      pgtype.Text{String: agentName, Valid: agentName != ""},
	})
	if err != nil {
		return nil, fmt.Errorf("list Agent authorization relationships: %w", err)
	}
	return rows, nil
}

func (s *Service) agentCapabilityProjections(ctx context.Context, access resourceAccess, agentName string) (map[string]gatewayapi.AgentCapabilities, error) {
	scope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	rows, err := s.agentRelationships(ctx, access, agentName)
	if err != nil {
		return nil, err
	}
	relationships := make(map[string]authorization.Agent, len(rows))
	for _, row := range rows {
		relationship := relationships[row.AgentName]
		relationship.Name = row.AgentName
		relationship.OwnerUserID = row.OwnerUserID
		if row.Capability.Valid {
			relationship.ShareGrants = append(relationship.ShareGrants, row.Capability.AgentShareCapability)
		}
		relationships[row.AgentName] = relationship
	}
	projections := make(map[string]gatewayapi.AgentCapabilities, len(relationships))
	for name, relationship := range relationships {
		capabilities, err := access.effective.AgentCapabilities(scope, relationship)
		if err != nil {
			return nil, fmt.Errorf("resolve Agent %q capabilities: %w", name, err)
		}
		projections[name] = gatewayapi.AgentCapabilities{
			Delete:          capabilities.Delete,
			DeleteSecrets:   capabilities.DeleteSecrets,
			ManageOwnership: capabilities.ManageOwnership,
			Modify:          capabilities.Modify,
			ReadSecrets:     capabilities.ReadSecrets,
			Share:           capabilities.Share,
			Use:             capabilities.Use,
			WriteSecrets:    capabilities.WriteSecrets,
		}
	}
	return projections, nil
}

func usableAgentNames(selected []string, capabilities map[string]gatewayapi.AgentCapabilities) []string {
	if len(selected) > 0 {
		return slices.DeleteFunc(selected, func(name string) bool {
			return !capabilities[name].Use
		})
	}

	names := make([]string, 0, len(capabilities))
	for name, capability := range capabilities {
		if capability.Use {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (s *Service) resolveNamedAgent(ctx context.Context, raw string) (string, resourceAccess, *apiutil.APIError) {
	name, apiErr := validAgentName(raw, "agentName")
	if apiErr != nil {
		return "", resourceAccess{}, apiErr
	}
	access, apiErr := s.resolveAgentAccess(ctx, name, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		return "", resourceAccess{}, apiErr
	}
	return name, access, nil
}

type agentShareRecipient struct {
	organizationID string
	workspaceID    string
	user           pgtype.Text
	team           pgtype.Text
	capabilities   []gatewaydb.AgentShareCapability
}

func (s *Service) recipientCanUseAgent(ctx context.Context, recipient agentShareRecipient) (bool, error) {
	if recipient.user.Valid {
		active, err := s.db.queries.GatewayIsActiveOrganizationMember(ctx, gatewaydb.GatewayIsActiveOrganizationMemberParams{
			UserID:         recipient.user.String,
			OrganizationID: recipient.organizationID,
		})
		if err != nil || !active {
			return false, err
		}
		effective, err := authorization.New(s.db.queries).Resolve(ctx, authorization.Subject{
			UserID:         recipient.user.String,
			OrganizationID: recipient.organizationID,
		})
		if err != nil {
			return false, fmt.Errorf("resolve Agent Share recipient access: %w", err)
		}
		scope := authorization.Scope{
			OrganizationID: recipient.organizationID,
			WorkspaceID:    recipient.workspaceID,
		}
		return effective.CanReceiveAgentShare(scope, recipient.capabilities)
	}

	granted, err := s.db.queries.GatewayListTeamAgentShareCapabilities(ctx, gatewaydb.GatewayListTeamAgentShareCapabilitiesParams{
		OrganizationID: recipient.organizationID,
		WorkspaceID:    pgtype.Text{String: recipient.workspaceID, Valid: true},
		TeamID:         recipient.team.String,
	})
	if err != nil {
		return false, fmt.Errorf("resolve Team Agent Share capabilities: %w", err)
	}

	return authorization.CanReceiveAgentShare(recipient.workspaceID, granted, false, recipient.capabilities)
}

func (s *Service) resolveAgentShareAuthority(ctx context.Context, access resourceAccess, agentName string) (agentShareAuthority, error) {
	scope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	if access.effective.CanAdminister(scope) {
		return agentShareAll, nil
	}
	owner, err := s.isAgentOwner(ctx, access, agentName)
	if err != nil {
		return agentShareDenied, fmt.Errorf("resolve Agent owner: %w", err)
	}
	if owner {
		if access.effective.Allows(scope, authorization.OperationShareAuthoredAgent) {
			return agentShareAll, nil
		}
		return agentShareDenied, nil
	}
	allowed, err := s.agentOperationAllowed(ctx, access, agentName, authorization.OperationShareNonAuthoredAgent)
	if err != nil || !allowed {
		return agentShareDenied, err
	}
	return agentShareOwn, nil
}

func validateAgentShareTarget(req gatewayapi.UpsertAgentShareRequest, actorUserID string) (pgtype.Text, pgtype.Text, []gatewayapi.FieldError) {
	fields := []gatewayapi.FieldError{}
	targetUser := pgtype.Text{}
	targetTeam := pgtype.Text{}
	if req.TargetUserId != nil {
		targetUser.String = strings.TrimSpace(*req.TargetUserId)
		targetUser.Valid = targetUser.String != ""
	}
	if req.TargetTeamId != nil {
		targetTeam.String = strings.TrimSpace(*req.TargetTeamId)
		targetTeam.Valid = targetTeam.String != ""
	}
	if targetUser.Valid == targetTeam.Valid {
		fields = append(fields, gatewayapi.FieldError{
			Field:   "target",
			Message: "provide exactly one of target_user_id or target_team_id",
		})
	}
	if targetUser.Valid && targetUser.String == actorUserID {
		fields = append(fields, gatewayapi.FieldError{
			Field:   "target_user_id",
			Message: "you cannot share an Agent with yourself",
		})
	}
	return targetUser, targetTeam, fields
}

func agentShareCapabilities(caps []gatewayapi.AgentShareCapability) ([]gatewaydb.AgentShareCapability, []gatewayapi.FieldError) {
	if len(caps) == 0 {
		return nil, []gatewayapi.FieldError{{Field: "capabilities", Message: "at least one capability is required"}}
	}

	out := make([]gatewaydb.AgentShareCapability, 0, len(caps))
	seen := map[gatewaydb.AgentShareCapability]struct{}{}
	for _, cap := range caps {
		dbCap, ok := agentShareDBCapability(cap)
		if !ok {
			return nil, []gatewayapi.FieldError{{Field: "capabilities", Message: "contains an unknown capability"}}
		}
		if _, ok := seen[dbCap]; ok {
			continue
		}
		seen[dbCap] = struct{}{}
		out = append(out, dbCap)
	}
	return out, nil
}

func agentShareDBCapability(cap gatewayapi.AgentShareCapability) (gatewaydb.AgentShareCapability, bool) {
	switch c := gatewaydb.AgentShareCapability(cap); c {
	case gatewaydb.AgentShareCapabilityUseShared,
		gatewaydb.AgentShareCapabilityShareNonAuthored,
		gatewaydb.AgentShareCapabilityReadSharedSecret,
		gatewaydb.AgentShareCapabilityWriteSharedSecret,
		gatewaydb.AgentShareCapabilityDeleteSharedSecret:
		return c, true
	}
	return "", false
}

func agentShareAPICapability(cap gatewaydb.AgentShareCapability) (gatewayapi.AgentShareCapability, bool) {
	c, ok := agentShareDBCapability(gatewayapi.AgentShareCapability(cap))
	return gatewayapi.AgentShareCapability(c), ok
}

var (
	errAgentShareAuthorityRevoked = errors.New("agent Share authority was revoked")
	errAgentShareIssuedByOther    = errors.New("delegated sharers cannot replace shares issued by another user")
	errAgentShareOwnerTarget      = errors.New("the Agent Owner cannot receive an Agent Share")
)

type agentShareMutation struct {
	access       resourceAccess
	agentName    string
	targetUser   pgtype.Text
	targetTeam   pgtype.Text
	capabilities []gatewaydb.AgentShareCapability
}

func (s *Service) createAgentShare(ctx context.Context, request agentShareMutation) (gatewayapi.AgentShare, error) {
	access := request.access
	agentName := request.agentName
	targetUser := request.targetUser
	targetTeam := request.targetTeam
	caps := request.capabilities

	tx, err := s.db.pool.Begin(ctx)
	if err != nil {
		return gatewayapi.AgentShare{}, fmt.Errorf("begin Agent Share transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	q := gatewaydb.New(tx)
	_, err = q.GatewayLockActiveWorkspace(ctx, gatewaydb.GatewayLockActiveWorkspaceParams{
		ID:             access.workspaceID,
		OrganizationID: access.organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gatewayapi.AgentShare{}, errAgentShareAuthorityRevoked
	}
	if err != nil {
		return gatewayapi.AgentShare{}, fmt.Errorf("lock Agent Share Workspace: %w", err)
	}
	if targetTeam.Valid {
		_, err = q.GatewayLockTeam(ctx, gatewaydb.GatewayLockTeamParams{
			TeamID:         targetTeam.String,
			OrganizationID: access.organizationID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return gatewayapi.AgentShare{}, errAgentShareAuthorityRevoked
		}
		if err != nil {
			return gatewayapi.AgentShare{}, fmt.Errorf("lock Agent Share Team: %w", err)
		}
	}
	_, err = q.GatewayLockActiveOrganizationMember(ctx, gatewaydb.GatewayLockActiveOrganizationMemberParams{
		UserID:         access.userID,
		OrganizationID: access.organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gatewayapi.AgentShare{}, errAgentShareAuthorityRevoked
	}
	if err != nil {
		return gatewayapi.AgentShare{}, fmt.Errorf("lock Agent Share actor: %w", err)
	}
	owner, err := q.GatewayLockAgentOwner(ctx, gatewaydb.GatewayLockAgentOwnerParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		AgentName:      agentName,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return gatewayapi.AgentShare{}, errAgentShareAuthorityRevoked
	}
	if err != nil {
		return gatewayapi.AgentShare{}, fmt.Errorf("lock Agent Share owner: %w", err)
	}
	if targetUser.Valid && targetUser.String == owner.OwnerUserID {
		return gatewayapi.AgentShare{}, errAgentShareOwnerTarget
	}
	shares, err := q.GatewayLockAgentShares(ctx, gatewaydb.GatewayLockAgentSharesParams{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		AgentName:      agentName,
	})
	if err != nil {
		return gatewayapi.AgentShare{}, fmt.Errorf("lock Agent Shares: %w", err)
	}
	effective, err := authorization.New(q).Resolve(ctx, authorization.Subject{
		UserID:         access.userID,
		OrganizationID: access.organizationID,
	})
	if err != nil {
		return gatewayapi.AgentShare{}, fmt.Errorf("recheck Agent Share authority: %w", err)
	}
	scope := authorization.Scope{
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	}
	relationships, err := q.GatewayListAgentRelationships(ctx, gatewaydb.GatewayListAgentRelationshipsParams{
		UserID:         pgtype.Text{String: access.userID, Valid: true},
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		AgentName:      pgtype.Text{String: agentName, Valid: true},
	})
	if err != nil {
		return gatewayapi.AgentShare{}, fmt.Errorf("recheck Agent Share relationships: %w", err)
	}
	relationship := authorization.Agent{Name: agentName, OwnerUserID: owner.OwnerUserID}
	for _, row := range relationships {
		if row.Capability.Valid {
			relationship.ShareGrants = append(relationship.ShareGrants, row.Capability.AgentShareCapability)
		}
	}
	actorCapabilities, err := effective.AgentCapabilities(scope, relationship)
	if err != nil {
		return gatewayapi.AgentShare{}, fmt.Errorf("recheck Agent Share policy: %w", err)
	}
	if !actorCapabilities.Share || !actorCapabilities.CoversShare(caps) {
		return gatewayapi.AgentShare{}, errAgentShareAuthorityRevoked
	}
	manageAll := effective.CanAdminister(scope) || owner.OwnerUserID == access.userID
	for _, share := range shares {
		sameUser := targetUser.Valid && share.TargetUserID.Valid && targetUser.String == share.TargetUserID.String
		sameTeam := targetTeam.Valid && share.TargetTeamID.Valid && targetTeam.String == share.TargetTeamID.String
		if !sameUser && !sameTeam {
			continue
		}
		if !manageAll && share.CreatedBy != access.userID {
			return gatewayapi.AgentShare{}, errAgentShareIssuedByOther
		}
		deleteShareParams := gatewaydb.GatewayDeleteAgentShareParams{
			ID:             share.ID,
			OrganizationID: access.organizationID,
			WorkspaceID:    access.workspaceID,
		}
		if _, err := q.GatewayDeleteAgentShare(ctx, deleteShareParams); err != nil {
			return gatewayapi.AgentShare{}, fmt.Errorf("replace Agent Share: %w", err)
		}
	}

	row, err := q.GatewayCreateAgentShare(ctx, gatewaydb.GatewayCreateAgentShareParams{
		ID:             "agent-share-" + uuid.NewString(),
		CreatedBy:      access.userID,
		TargetUserID:   targetUser,
		TargetTeamID:   targetTeam,
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
		AgentName:      agentName,
	})
	if err != nil {
		return gatewayapi.AgentShare{}, fmt.Errorf("create Agent Share: %w", err)
	}
	for _, cap := range caps {
		grantParams := gatewaydb.GatewayAddAgentShareGrantParams{
			Capability:     cap,
			ShareID:        row.ID,
			OrganizationID: access.organizationID,
			WorkspaceID:    access.workspaceID,
		}
		if _, err := q.GatewayAddAgentShareGrant(ctx, grantParams); err != nil {
			return gatewayapi.AgentShare{}, fmt.Errorf("add Agent Share grant: %w", err)
		}
	}
	err = createAgentEventTrail(ctx, q, agentEvent{
		access: access,
		name:   agentName,
		action: "agent.share.upsert",
		after:  agentShareEventTrailFields(agentName, row),
	})
	if err != nil {
		return gatewayapi.AgentShare{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return gatewayapi.AgentShare{}, fmt.Errorf("commit Agent Share: %w", err)
	}
	items, err := s.agentShareResponses(ctx, access, []gatewaydb.AgentShare{row})
	if err != nil {
		return gatewayapi.AgentShare{}, err
	}
	return items[0], nil
}

type agentShareQuery struct {
	access    resourceAccess
	agentName string
	manageAll bool
	cursor    agentSharePageCursor
	cursorSet bool
	limit     int
}

func (s *Service) agentShares(ctx context.Context, query agentShareQuery) ([]gatewayapi.AgentShare, string, error) {
	rows, err := s.db.queries.GatewayListAgentShares(ctx, gatewaydb.GatewayListAgentSharesParams{
		OrganizationID:  query.access.organizationID,
		WorkspaceID:     query.access.workspaceID,
		AgentName:       query.agentName,
		ManageAll:       query.manageAll,
		UserID:          query.access.userID,
		CursorSet:       query.cursorSet,
		CursorCreatedAt: pgtype.Timestamptz{Time: query.cursor.CreatedAt, Valid: query.cursorSet},
		CursorID:        query.cursor.ID,
		PageSize:        int32(query.limit + 1),
	})
	if err != nil {
		return nil, "", fmt.Errorf("list Agent Shares: %w", err)
	}
	var next string
	if len(rows) > query.limit {
		rows = rows[:query.limit]
		last := rows[len(rows)-1]
		next = encodeCursorPageToken(agentSharePageCursor{CreatedAt: last.CreatedAt.Time, ID: last.ID})
	}
	items, err := s.agentShareResponses(ctx, query.access, rows)
	return items, next, err
}

func (s *Service) agentShareResponses(ctx context.Context, access resourceAccess, rows []gatewaydb.AgentShare) ([]gatewayapi.AgentShare, error) {
	out := make([]gatewayapi.AgentShare, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	grants, err := s.db.queries.GatewayListAgentShareGrants(ctx, gatewaydb.GatewayListAgentShareGrantsParams{
		ShareIds:       ids,
		OrganizationID: access.organizationID,
		WorkspaceID:    access.workspaceID,
	})
	if err != nil {
		return nil, fmt.Errorf("list Agent Share grants: %w", err)
	}
	byID := make(map[string][]gatewayapi.AgentShareCapability, len(rows))
	for _, grant := range grants {
		cap, ok := agentShareAPICapability(grant.Capability)
		if !ok {
			return nil, fmt.Errorf("unknown Agent Share capability %q", grant.Capability)
		}
		byID[grant.ShareID] = append(byID[grant.ShareID], cap)
	}
	for i := range rows {
		row := &rows[i]
		caps := byID[row.ID]
		if caps == nil {
			caps = []gatewayapi.AgentShareCapability{}
		}
		item := gatewayapi.AgentShare{
			Id:           row.ID,
			AgentName:    row.AgentName,
			CreatedBy:    row.CreatedBy,
			Capabilities: caps,
			CreatedAt:    row.CreatedAt.Time,
		}
		if row.TargetUserID.Valid {
			item.TargetUserId = &row.TargetUserID.String
		}
		if row.TargetTeamID.Valid {
			item.TargetTeamId = &row.TargetTeamID.String
		}
		out[i] = item
	}
	return out, nil
}

type agentEvent struct {
	access resourceAccess
	name   string
	action string
	before []gatewayapi.EventTrailField
	after  []gatewayapi.EventTrailField
}

func createAgentEventTrail(ctx context.Context, q gatewaydb.Querier, event agentEvent) error {
	if event.before == nil {
		event.before = []gatewayapi.EventTrailField{}
	}
	if event.after == nil {
		event.after = []gatewayapi.EventTrailField{}
	}
	params := gatewaydb.GatewayCreateEventTrailEventParams{
		OrganizationID: event.access.organizationID,
		WorkspaceID: pgtype.Text{
			String: event.access.workspaceID,
			Valid:  event.access.workspaceID != "",
		},
		ActorType:  gatewaydb.EventTrailActorUser,
		ActorID:    pgtype.Text{String: event.access.userID, Valid: true},
		TargetType: gatewaydb.EventTrailTargetAgent,
		TargetID:   event.name,
		Category:   "agent",
		Action:     event.action,
		Result:     gatewaydb.EventTrailResultSucceeded,
	}
	return recordChange(ctx, q, params, event.before, event.after)
}

func agentConfigurationEventTrailFields(agentName string, agent *agentzv1alpha1.Agent) []gatewayapi.EventTrailField {
	if agent == nil {
		return []gatewayapi.EventTrailField{{Field: gatewayapi.EventTrailFieldName, Value: agentName}}
	}

	skills := make([]string, 0, len(agent.Spec.Skills))
	for _, skill := range agent.Spec.Skills {
		skills = append(skills, string(skill.Scope)+"/"+skill.Name)
	}
	slices.Sort(skills)
	state := fmt.Sprintf(
		"sandbox=%s/%s; memory=%t; skills=%s",
		agent.Spec.SandboxRef.Scope,
		agent.Spec.SandboxRef.Name,
		agent.Spec.Memory.Enabled,
		strings.Join(skills, ","),
	)
	return []gatewayapi.EventTrailField{
		{Field: gatewayapi.EventTrailFieldName, Value: agentName},
		{Field: gatewayapi.EventTrailFieldState, Value: state},
	}
}

func agentShareEventTrailFields(agentName string, share gatewaydb.AgentShare) []gatewayapi.EventTrailField {
	fields := []gatewayapi.EventTrailField{{Field: gatewayapi.EventTrailFieldName, Value: agentName}}
	if share.TargetUserID.Valid {
		fields = append(fields, gatewayapi.EventTrailField{
			Field: gatewayapi.EventTrailFieldUserID,
			Value: share.TargetUserID.String,
		})
	}
	if share.TargetTeamID.Valid {
		fields = append(fields, gatewayapi.EventTrailField{
			Field: gatewayapi.EventTrailFieldName,
			Value: "team:" + share.TargetTeamID.String,
		})
	}
	return fields
}

func agentOwnerResponse(row gatewaydb.AgentOwner) gatewayapi.AgentOwner {
	return gatewayapi.AgentOwner{
		AgentName:     row.AgentName,
		CreatorUserId: row.CreatorUserID,
		OwnerUserId:   row.OwnerUserID,
		CreatedAt:     row.CreatedAt.Time,
		UpdatedAt:     row.UpdatedAt.Time,
	}
}

func agentNotFound(name string) *apiutil.APIError {
	return apiutil.NotFound("agent not found", fmt.Errorf("agent %q not found", name))
}

func agentShareNotFound(id string) *apiutil.APIError {
	return apiutil.NotFound("Agent Share not found", fmt.Errorf("agent Share %q not found", id))
}

func (s *Service) listAgentItems(ctx context.Context, q gatewaydb.GatewayListAgentsByNameParams, caps map[string]gatewayapi.AgentCapabilities, offset int) ([]gatewayapi.Agent, string, error) {
	rows, err := s.db.queries.GatewayListAgentsByName(ctx, q)
	if err != nil {
		return nil, "", err
	}

	limit := int(q.PageSize) - 1
	var next string
	if len(rows) > limit {
		next = encodeOffsetToken(offset + limit)
		rows = rows[:limit]
	}

	agents := make(map[string]*agentzv1alpha1.Agent, len(rows))
	userIDs := make([]string, 0, len(rows)*2)
	for _, row := range rows {
		agt, err := s.kube.resolver.getAgent(ctx, q.TenantNamespace, row.AgentName)
		if err != nil {
			return nil, "", fmt.Errorf("resolve agent %q: %w", row.AgentName, err)
		}
		agents[row.AgentName] = agt
		userIDs = append(userIDs, agt.Spec.CreatedByUserID, agt.Spec.LastModifiedByUserID)
	}
	actors, err := s.resourceActors(ctx, userIDs...)
	if err != nil {
		return nil, "", err
	}

	items := make([]gatewayapi.Agent, 0, len(rows))
	for _, row := range rows {
		agt := agents[row.AgentName]
		status, _ := agentStatus(agt)
		since, stage := agentStatusDetail(agt, status)
		items = append(items, gatewayapi.Agent{
			Appearance:       agt.Spec.Appearance,
			Name:             row.AgentName,
			Sandbox:          resourceReferenceFromCRD(agt.Spec.SandboxRef),
			Opencode:         &gatewayapi.AgentOpencodeConfig{Instruction: &agt.Spec.Instruction},
			Capabilities:     caps[row.AgentName],
			AutoArchiveHours: agt.Spec.AutoArchiveHours,
			Browser:          gatewayapi.AgentBrowserConfig{Enabled: agt.Spec.Browser.Enabled},
			Memory:           gatewayapi.AgentMemoryConfig{Enabled: agt.Spec.Memory.Enabled},
			LastActivity:     row.UpdatedAt,
			CreatedAt:        row.CreatedAt,
			ModifiedAt:       row.UpdatedAt,
			Status:           status,
			StatusSince:      since,
			WakeStage:        stage,
			Skills:           resourceReferencesFromCRD(agt.Spec.Skills),
			CreatedBy:        actors[agt.Spec.CreatedByUserID],
			LastModifiedBy:   actors[agt.Spec.LastModifiedByUserID],
		})
	}
	return items, next, nil
}

func validateCreateAgentRequest(req gatewayapi.CreateAgentRequest) (string, []gatewayapi.FieldError) {
	fields := []gatewayapi.FieldError{}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		fields = append(fields, gatewayapi.FieldError{Field: "name", Message: "required"})
	}
	if len(name) > 32 {
		fields = append(fields, gatewayapi.FieldError{Field: "name", Message: "must be at most 32 characters"})
	}
	if errs := validation.IsDNS1123Label(name); name != "" && len(errs) > 0 {
		fields = append(fields, gatewayapi.FieldError{Field: "name", Message: "must be a valid DNS label"})
	}
	if name == agentzv1alpha1.AgentNameMCPConnection {
		fields = append(fields, gatewayapi.FieldError{Field: "name", Message: "reserved agent name"})
	}

	return name, fields
}

func validateAgentSandboxField(fields []gatewayapi.FieldError, ref gatewayapi.ResourceReference) []gatewayapi.FieldError {
	name := ref.Name
	if name == "" {
		return append(fields, gatewayapi.FieldError{Field: "sandbox", Message: "required"})
	}
	if len(name) > 32 {
		fields = append(fields, gatewayapi.FieldError{
			Field:   "sandbox",
			Message: "must be at most 32 characters",
		})
	}
	if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
		fields = append(fields, gatewayapi.FieldError{Field: "sandbox", Message: "must be a valid DNS label"})
	}
	return fields
}

func (s *Service) validateAgentSandbox(ctx context.Context, namespace string, ref gatewayapi.ResourceReference) ([]gatewayapi.FieldError, error) {
	fields := validateAgentSandboxField(nil, ref)
	if len(fields) > 0 {
		return fields, nil
	}

	resourceNamespace, err := scope.SelectedNamespace(ctx, s.kube.client, namespace, scope.Selection{
		Scope: agentzv1alpha1.ResourceScope(ref.Scope),
		Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
		Name:  ref.Name,
	})
	if err != nil {
		return []gatewayapi.FieldError{{
			Field:   "sandbox.scope",
			Message: "scope cannot be resolved from the active Workspace",
		}}, nil
	}

	var sandbox agentzv1alpha1.Sandbox
	key := types.NamespacedName{Namespace: resourceNamespace, Name: ref.Name}
	if err := s.kube.client.Get(ctx, key, &sandbox); err != nil {
		if apierrors.IsNotFound(err) {
			return []gatewayapi.FieldError{{Field: "sandbox", Message: "sandbox not found"}}, nil
		}
		return nil, fmt.Errorf("get sandbox %q: %w", ref.Name, err)
	}
	return nil, nil
}

func (s *Service) agentFromCreateRequest(req gatewayapi.CreateAgentRequest, namespace string, owner metav1.OwnerReference, name string) *agentzv1alpha1.Agent {
	env := []corev1.EnvVar{}
	if req.Env != nil {
		env = envVarsFromMap(*req.Env)
	}
	agt := &agentzv1alpha1.Agent{
		TypeMeta: metav1.TypeMeta{
			APIVersion: agentzv1alpha1.SchemeGroupVersion.String(),
			Kind:       "Agent",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       namespace,
			Labels:          map[string]string{labelManagedBy: "agentz-agent-gateway"},
			OwnerReferences: []metav1.OwnerReference{owner},
		},
		Spec: agentzv1alpha1.AgentSpec{
			Appearance: req.Appearance,
			Env:        env,
			Telemetry: agentzv1alpha1.TelemetryConfig{
				Enabled:       true,
				TraceEndpoint: s.cfg.AgentTraceEndpoint,
			},
			SandboxRef: agentzv1alpha1.ResourceReference{
				Scope: agentzv1alpha1.ResourceScope(req.Sandbox.Scope),
				Name:  req.Sandbox.Name,
			},
		},
	}
	if req.AutoArchiveHours != nil {
		agt.Spec.AutoArchiveHours = *req.AutoArchiveHours
	}
	if req.Skills != nil {
		agt.Spec.Skills = resourceReferencesToCRD(*req.Skills)
	}
	if req.Browser != nil {
		agt.Spec.Browser.Enabled = req.Browser.Enabled
	}
	if req.Memory != nil {
		agt.Spec.Memory.Enabled = req.Memory.Enabled
	}
	applyOpencodeRequest(&agt.Spec, req.Opencode)
	return agt
}

func applyUpdateAgentRequest(agt *agentzv1alpha1.Agent, req gatewayapi.UpdateAgentRequest) {
	if req.Appearance != nil {
		agt.Spec.Appearance = req.Appearance
	}
	if req.Env != nil {
		agt.Spec.Env = envVarsFromMap(*req.Env)
	}
	if req.Sandbox != nil {
		agt.Spec.SandboxRef = agentzv1alpha1.ResourceReference{
			Scope: agentzv1alpha1.ResourceScope(req.Sandbox.Scope),
			Name:  req.Sandbox.Name,
		}
	}
	if req.AutoArchiveHours != nil {
		agt.Spec.AutoArchiveHours = *req.AutoArchiveHours
	}
	if req.Skills != nil {
		agt.Spec.Skills = resourceReferencesToCRD(*req.Skills)
	}
	if req.Browser != nil {
		agt.Spec.Browser.Enabled = req.Browser.Enabled
	}
	if req.Memory != nil {
		agt.Spec.Memory.Enabled = req.Memory.Enabled
	}
	applyOpencodeRequest(&agt.Spec, req.Opencode)
}

func resourceReferenceFromCRD(ref agentzv1alpha1.ResourceReference) gatewayapi.ResourceReference {
	return gatewayapi.ResourceReference{
		Scope: gatewayapi.ResourceScope(ref.Scope),
		Name:  ref.Name,
	}
}

func resourceReferencesFromCRD(refs []agentzv1alpha1.ResourceReference) []gatewayapi.ResourceReference {
	out := make([]gatewayapi.ResourceReference, 0, len(refs))
	for _, ref := range refs {
		out = append(out, resourceReferenceFromCRD(ref))
	}
	return out
}

func resourceReferencesToCRD(refs []gatewayapi.ResourceReference) []agentzv1alpha1.ResourceReference {
	out := make([]agentzv1alpha1.ResourceReference, 0, len(refs))
	for _, ref := range refs {
		out = append(out, agentzv1alpha1.ResourceReference{
			Scope: agentzv1alpha1.ResourceScope(ref.Scope),
			Name:  ref.Name,
		})
	}
	return out
}

func envVarsFromMap(items map[string]string) []corev1.EnvVar {
	keys := make([]string, 0, len(items))
	for key := range items {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	sandbox := make([]corev1.EnvVar, 0, len(keys))
	for _, key := range keys {
		sandbox = append(sandbox, corev1.EnvVar{Name: key, Value: items[key]})
	}
	return sandbox
}

func applyOpencodeRequest(spec *agentzv1alpha1.AgentSpec, cfg *gatewayapi.AgentOpencodeConfig) {
	if cfg == nil {
		return
	}

	if cfg.Instruction != nil {
		spec.Instruction = *cfg.Instruction
	}
}

// ListAgentModelCatalog exposes branding for models available through the agent,
// without requiring permission to list or administer their providers.
func (s *Service) ListAgentModelCatalog(w http.ResponseWriter, r *http.Request, agentName string) {
	access, apiErr := s.resolveAgentAccess(r.Context(), agentName, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	agt, err := s.kube.resolver.getAgent(r.Context(), access.namespace, agentName)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	ref := agt.Spec.SandboxRef
	namespace, err := scope.SelectedNamespace(r.Context(), s.kube.client, access.namespace, scope.Selection{
		Scope: ref.Scope,
		Kind:  agentzv1alpha1.OrganizationResourceKindSandbox,
		Name:  ref.Name,
	})
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	var sandbox agentzv1alpha1.Sandbox
	key := client.ObjectKey{Namespace: namespace, Name: ref.Name}
	err = s.kube.client.Get(r.Context(), key, &sandbox)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	catalog, err := agentModelCatalog(r.Context(), s.kube.client, &sandbox)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	apiutil.WriteJSON(w, http.StatusOK, catalog)
}

func agentModelCatalog(ctx context.Context, reader client.Reader, sandbox *agentzv1alpha1.Sandbox) ([]gatewayapi.AgentModelCatalogEntry, error) {
	catalog := make([]gatewayapi.AgentModelCatalogEntry, 0, len(sandbox.Spec.Inference.Models))
	providers := make(map[client.ObjectKey]string)
	for _, model := range sandbox.Spec.Inference.Models {
		members := []agentzv1alpha1.InferencePoolMember{{
			Scope:    model.Scope,
			Provider: model.Provider,
			Model:    model.Model,
		}}
		memberNamespace := sandbox.Namespace
		if model.Provider == agentzv1alpha1.InferencePoolProvider {
			namespace, err := scope.Namespace(ctx, reader, sandbox.Namespace, model.Scope)
			if err != nil {
				return nil, err
			}
			var pool agentzv1alpha1.InferencePool
			key := client.ObjectKey{Namespace: namespace, Name: model.Model}
			if err := reader.Get(ctx, key, &pool); err != nil {
				return nil, err
			}
			members = pool.Spec.Members
			memberNamespace = pool.Namespace
		}
		entry := gatewayapi.AgentModelCatalogEntry{
			ProviderId: model.Provider,
			ModelId:    model.Model,
			Providers:  []string{},
		}
		for _, member := range members {
			namespace, err := scope.SelectedNamespace(ctx, reader, memberNamespace, scope.Selection{
				Scope: member.Scope,
				Kind:  agentzv1alpha1.OrganizationResourceKindInferenceProvider,
				Name:  member.Provider,
			})
			if err != nil {
				return nil, err
			}
			key := client.ObjectKey{Namespace: namespace, Name: member.Provider}
			brand, found := providers[key]
			if !found {
				var provider agentzv1alpha1.InferenceProvider
				if err := reader.Get(ctx, key, &provider); err != nil {
					return nil, err
				}
				switch provider.Spec.Kind {
				case agentzv1alpha1.InferenceProviderKindOpenAICodex:
					brand = "codex"
				case agentzv1alpha1.InferenceProviderKindClaudeSubscription:
					brand = "claude"
				default:
					brand = provider.Spec.CatalogProvider
				}
				providers[key] = brand
			}
			if !slices.Contains(entry.Providers, brand) {
				entry.Providers = append(entry.Providers, brand)
			}
		}
		catalog = append(catalog, entry)
	}
	return catalog, nil
}

// ListAgentTools reads live definitions and rollout state so pending tool
// changes remain visible before the agent summary catches up.
func (s *Service) ListAgentTools(w http.ResponseWriter, r *http.Request, agentName string) {
	s.agentTools(w, r, agentName, "", "")
}

// GetAgentTool reads an uploaded definition for users who can use its agent.
func (s *Service) GetAgentTool(w http.ResponseWriter, r *http.Request, agentName, toolName string) {
	s.agentTools(w, r, agentName, toolName, "")
}

// CreateAgentTool adds a trusted script using the agent's use permission.
func (s *Service) CreateAgentTool(w http.ResponseWriter, r *http.Request, agentName string) {
	s.agentTools(w, r, agentName, "", "")
}

// UpdateAgentTool replaces source or metadata using the caller's resource version.
func (s *Service) UpdateAgentTool(w http.ResponseWriter, r *http.Request, agentName, toolName string) {
	s.agentTools(w, r, agentName, toolName, "")
}

// DeleteAgentTool removes only the definition the caller reviewed.
func (s *Service) DeleteAgentTool(w http.ResponseWriter, r *http.Request, agentName, toolName string, params gatewayapi.DeleteAgentToolParams) {
	s.agentTools(w, r, agentName, toolName, params.ResourceVersion)
}

func (s *Service) agentTools(w http.ResponseWriter, r *http.Request, name, toolName, version string) {
	ctx := r.Context()
	// Agent API keys and system actors can invoke tools, but only human claims
	// authorize uploading executable source. Reuse the same use grant as chat.
	if _, apiErr := externalWorkspaceClaims(ctx); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	access, apiErr := s.resolveAgentAccess(ctx, name, authorization.OperationUseSharedAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	agt := &agentzv1alpha1.Agent{}
	err := s.kube.authorityReader().Get(ctx, types.NamespacedName{Namespace: access.namespace, Name: name}, agt)
	if err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("get agent", err))
		return
	}
	if !agt.DeletionTimestamp.IsZero() {
		apiutil.WriteError(w, r, apiutil.Conflict("agent is being deleted", nil))
		return
	}
	idx := slices.IndexFunc(agt.Spec.Tools, func(t agentzv1alpha1.AgentTool) bool {
		return t.Name == toolName
	})
	if r.Method != http.MethodPost && toolName != "" && idx < 0 {
		apiutil.WriteError(w, r, apiutil.NotFound("tool not found", nil))
		return
	}
	if r.Method == http.MethodGet {
		if toolName != "" {
			apiutil.WriteJSON(w, http.StatusOK, agt.Spec.Tools[idx])
			return
		}
		apiutil.WriteJSON(w, http.StatusOK, agentToolsResponse(agt))
		return
	}

	before := agt.DeepCopy()
	action := "agent.tool.delete"
	switch r.Method {
	case http.MethodDelete:
		agt.Spec.Tools = slices.Delete(agt.Spec.Tools, idx, idx+1)
	default:
		var req gatewayapi.WriteAgentToolRequest
		if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
			apiutil.WriteError(w, r, apiErr)
			return
		}
		version = req.ResourceVersion
		switch r.Method {
		case http.MethodPost:
			toolName = req.Tool.Name
			duplicate := slices.ContainsFunc(agt.Spec.Tools, func(t agentzv1alpha1.AgentTool) bool {
				return t.Name == toolName
			})
			if duplicate {
				apiutil.WriteError(w, r, apiutil.Conflict("tool name is already in use", nil))
				return
			}
			agt.Spec.Tools = append(agt.Spec.Tools, req.Tool)
			action = "agent.tool.create"
		default:
			if req.Tool.Name != toolName {
				apiutil.WriteError(w, r, apiutil.BadRequest("tool names cannot be changed", nil))
				return
			}
			agt.Spec.Tools[idx] = req.Tool
			action = "agent.tool.replace"
		}
		validation := tool.Validate(agt.Spec.Tools, field.NewPath("tools"))
		if len(validation) > 0 {
			fields := make([]gatewayapi.FieldError, 0, len(validation))
			for _, e := range validation {
				fields = append(fields, gatewayapi.FieldError{Field: e.Field, Message: e.Detail})
			}
			apiutil.WriteError(w, r, apiutil.BadRequest("tool validation failed", nil, fields...))
			return
		}
	}
	if version == "" || version != agt.ResourceVersion {
		apiutil.WriteError(w, r, apiutil.Conflict("agent changed. Refresh the tools before saving again", nil))
		return
	}

	tx, err := s.db.pool.Begin(ctx)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(fmt.Errorf("begin tool update: %w", err)))
		return
	}
	defer tx.Rollback(ctx)
	q := gatewaydb.New(tx)
	agt.Spec.LastModifiedByUserID = access.userID
	updated := agt
	if err := s.kube.client.Update(ctx, updated); err != nil {
		apiutil.WriteError(w, r, mapKubeHTTPError("update tool", err))
		return
	}
	_, err = q.GatewayTouchAgent(ctx, gatewaydb.GatewayTouchAgentParams{
		TenantNamespace: access.namespace,
		AgentName:       name,
		UpdatedAt:       time.Now().UTC(),
	})
	if err == nil {
		err = createAgentEventTrail(ctx, q, agentEvent{
			access: access,
			name:   name,
			action: action,
			before: []gatewayapi.EventTrailField{
				{Field: gatewayapi.EventTrailFieldName, Value: toolName},
				{Field: gatewayapi.EventTrailFieldState, Value: before.ResourceVersion},
			},
			after: []gatewayapi.EventTrailField{
				{Field: gatewayapi.EventTrailFieldName, Value: toolName},
				{Field: gatewayapi.EventTrailFieldState, Value: updated.ResourceVersion},
			},
		})
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		// Roll back only our version. A concurrent edit or controller status
		// write must never be overwritten to compensate for an audit failure.
		before.ResourceVersion = updated.ResourceVersion
		rollbackErr := s.kube.client.Update(ctx, before)
		if rollbackErr != nil {
			slog.ErrorContext(ctx, "tool update rollback failed", "agent", name, "error", rollbackErr)
		}
		apiutil.WriteError(w, r, apiutil.RequestFailed(errors.Join(err, rollbackErr)))
		return
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		status = http.StatusCreated
	}
	apiutil.WriteJSON(w, status, agentToolsResponse(updated))
}

func agentToolsResponse(agt *agentzv1alpha1.Agent) gatewayapi.AgentTools {
	status, message := agentStatus(agt)
	applied := agt.Status.ObservedGeneration == agt.Generation
	if !applied && status != gatewayapi.DEGRADED {
		status = gatewayapi.PROGRESSING
	}
	tools := agt.Spec.Tools
	if tools == nil {
		tools = []agentzv1alpha1.AgentTool{}
	}
	// A sleeping Agent's Deployment already carries the tools for its next start.
	return gatewayapi.AgentTools{
		Tools:           tools,
		ResourceVersion: agt.ResourceVersion,
		Applied:         status == gatewayapi.IDLE || status == gatewayapi.SLEEPING,
		Status:          status,
		Message:         message,
	}
}
