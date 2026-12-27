package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/singleflight"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"

	"github.com/accuknox/agentz/internal/authorization"
	"github.com/accuknox/agentz/internal/gateway/apiutil"
	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
	gatewayapi "github.com/accuknox/agentz/internal/gateway/openapi"
	"github.com/accuknox/agentz/internal/runtime"
	"github.com/accuknox/agentz/internal/runtime/configuration"
	pb "github.com/accuknox/agentz/internal/runtime/runtimepb"
	agentzv1alpha1 "github.com/accuknox/agentz/pkg/apis/agentz/v1alpha1"
)

const (
	agentConfiguration = "Agent"
	// agentWriteTimeout is well under the minute after which an unresolved
	// creation is given up on, so a late write cannot follow its cleanup.
	agentWriteTimeout = 20 * time.Second
	agentCallTimeout  = 10 * time.Second
	agentListTimeout  = 3 * time.Second

	placedAgentPoll     = 10 * time.Second
	placedAgentWakePoll = 2 * time.Second
)

type agentTarget struct {
	list    func(context.Context, *pb.ListAgentsRequest) (*pb.AgentPage, error)
	stage   func(context.Context, *pb.AgentWrite) (*pb.AgentRecord, error)
	save    func(context.Context, *pb.AgentWrite) (*pb.AgentRecord, error)
	resolve func(context.Context, *pb.ConfigurationChange) (*pb.AgentRecord, error)
	remove  func(context.Context, *pb.AgentRef) (*pb.AgentDeletion, error)
}

func (s *Service) agentTarget(a resourceAccess) (agentTarget, error) {
	if a.installationID == "" {
		target := configuration.Target{Reader: s.kube.authorityReader(), Writer: s.kube.client}
		local := runtime.HostedAgents(target, a.namespace, a.owner)
		stage := func(ctx context.Context, write *pb.AgentWrite) (*pb.AgentRecord, error) {
			// Hosted tiers are known only to admission, which counts without a
			// lock. Admit one agent of an organization at a time.
			_, release, err := lockGatewayResource(ctx, s.db.locks, "agent-slots/"+a.organizationID, false)
			if err != nil {
				return nil, err
			}
			defer release()
			return local.Stage(ctx, write)
		}
		return agentTarget{local.List, stage, local.Save, local.Resolve, local.Delete}, nil
	}
	remote, err := s.placedAgentClient(a)
	if err != nil {
		return agentTarget{}, err
	}
	return agentTarget{
		list:    remoteCall(remote.List),
		stage:   remoteCall(remote.Stage),
		save:    remoteCall(remote.Save),
		resolve: remoteCall(remote.Resolve),
		remove:  remoteCall(remote.Delete),
	}, nil
}

func (s *Service) placedAgentClient(a resourceAccess) (pb.AgentLifecycleClient, error) {
	conn, err := s.clusterConn(a.installationID)
	if err != nil {
		return nil, err
	}
	return pb.NewAgentLifecycleClient(conn), nil
}

func decodeAgent(item *pb.AgentRecord, namespace string) (*agentzv1alpha1.Agent, error) {
	agt := &agentzv1alpha1.Agent{}
	if err := decodeConfiguration(item, namespace, &agt.ObjectMeta, &agt.Spec, &agt.Status); err != nil {
		return nil, fmt.Errorf("decode agent %s: %w", item.Name, err)
	}
	if len(item.ToolsJson) == 0 {
		return agt, nil
	}
	if err := json.Unmarshal(item.ToolsJson, &agt.Spec.Tools); err != nil {
		return nil, fmt.Errorf("decode tools of agent %s: %w", item.Name, err)
	}
	return agt, nil
}

// explained reports whether a condition's message is written for everyone who
// can see the agent. Others may carry internal errors.
func explained(condition metav1.Condition) bool {
	switch condition.Reason {
	case agentzv1alpha1.ReasonWakeFailed, agentzv1alpha1.ReasonHomeUnavailable, agentzv1alpha1.ReasonHomeRegressed:
		return true
	}
	return false
}

// agentSummary is all the control plane keeps of an agent's configuration.
func agentSummary(agt *agentzv1alpha1.Agent) ([]byte, error) {
	conditions := slices.Clone(agt.Status.Conditions)
	for i := range conditions {
		if !explained(conditions[i]) {
			conditions[i].Message = ""
		}
	}
	return json.Marshal(agentzv1alpha1.Agent{
		Spec: agentzv1alpha1.AgentSpec{
			ResourceAudit:    agt.Spec.ResourceAudit,
			AutoArchiveHours: agt.Spec.AutoArchiveHours,
			Appearance:       agt.Spec.Appearance,
			Browser:          agt.Spec.Browser,
			Memory:           agt.Spec.Memory,
			SandboxRef:       agt.Spec.SandboxRef,
			Skills:           agt.Spec.Skills,
		},
		Status: agentzv1alpha1.AgentStatus{Conditions: conditions},
	})
}

// agentView describes an agent from its row and what its target reported. A
// nil agt falls back to the summary its target last confirmed.
func agentView(row gatewaydb.Agent, agt *agentzv1alpha1.Agent) (gatewayapi.Agent, error) {
	view := gatewayapi.Agent{
		Name:         row.AgentName,
		CreatedAt:    row.CreatedAt,
		ModifiedAt:   row.UpdatedAt,
		LastActivity: row.UpdatedAt,
	}
	if agt == nil {
		agt = &agentzv1alpha1.Agent{}
		if err := json.Unmarshal(row.Observation, agt); err != nil {
			return view, fmt.Errorf("decode summary of agent %q: %w", row.AgentName, err)
		}
		// An agent that is still being created has nothing to be out of date.
		if row.KubernetesUid != "" {
			view.ObservedAt = &row.ObservedAt.Time
		}
	} else {
		view.Opencode = &gatewayapi.AgentOpencodeConfig{
			Instruction:              &agt.Spec.Instruction,
			OverrideBaseInstructions: &agt.Spec.OverrideBaseInstructions,
		}
		view.Revision = new(configuration.Revision(agt))
	}
	view.Appearance = agt.Spec.Appearance
	view.Sandbox = resourceReferenceFromCRD(agt.Spec.SandboxRef)
	view.AutoArchiveHours = agt.Spec.AutoArchiveHours
	view.Browser.Enabled = agt.Spec.Browser.Enabled
	view.Memory.Enabled = agt.Spec.Memory.Enabled
	view.Skills = resourceReferencesFromCRD(agt.Spec.Skills)
	view.Status = agentStatus(agt)
	view.StatusSince, view.WakeStage = agentStatusDetail(agt, view.Status)
	degraded := apimeta.FindStatusCondition(agt.Status.Conditions, agentzv1alpha1.ConditionTypeDegraded.String())
	if view.Status == gatewayapi.DEGRADED && explained(*degraded) {
		view.StatusMessage = &degraded.Message
	}
	view.CreatedBy.Id = agt.Spec.CreatedByUserID
	view.LastModifiedBy.Id = agt.Spec.LastModifiedByUserID
	return view, nil
}

func (s *Service) nameAgentActors(ctx context.Context, views []gatewayapi.Agent) error {
	ids := make([]string, 0, len(views)*2)
	for _, view := range views {
		ids = append(ids, view.CreatedBy.Id, view.LastModifiedBy.Id)
	}
	actors, err := s.resourceActors(ctx, ids...)
	if err != nil {
		return err
	}
	for i := range views {
		views[i].CreatedBy = actors[views[i].CreatedBy.Id]
		views[i].LastModifiedBy = actors[views[i].LastModifiedBy.Id]
	}
	return nil
}

func (s *Service) writeAgent(w http.ResponseWriter, r *http.Request, access resourceAccess, code int, row gatewaydb.Agent, agt *agentzv1alpha1.Agent) {
	view, err := agentView(row, agt)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	views := []gatewayapi.Agent{view}
	if err := s.nameAgentActors(r.Context(), views); err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	capabilities, err := s.agentCapabilityProjections(r.Context(), access, view.Name)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	views[0].Capabilities = capabilities[view.Name]
	apiutil.WriteJSON(w, code, views[0])
}

// CreateAgent handles POST /api/agent.
func (s *Service) CreateAgent(w http.ResponseWriter, r *http.Request, params gatewayapi.CreateAgentParams) {
	ctx := r.Context()
	access, apiErr := s.resolveAgentAccess(ctx, "", authorization.OperationCreateAgent)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	var req gatewayapi.CreateAgentRequest
	if apiErr := apiutil.DecodeJSONBody(r, &req, false); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	settings := gatewayapi.UpdateAgentRequest{
		Appearance:       req.Appearance,
		AutoArchiveHours: req.AutoArchiveHours,
		Browser:          req.Browser,
		Env:              req.Env,
		Memory:           req.Memory,
		Opencode:         req.Opencode,
		Sandbox:          &req.Sandbox,
		Skills:           req.Skills,
	}
	name, fields := validateCreateAgentRequest(req)
	if apiErr := s.validateAgentSettings(ctx, access, settings, fields); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	data, err := json.Marshal(settings)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	write := &pb.AgentWrite{SettingsJson: data}
	if access.installationID != "" {
		// Do not reserve anything on a cluster that cannot answer.
		_, apiErr := s.readAgent(ctx, access, name)
		if apiErr != nil && apiErr.Status != http.StatusNotFound {
			apiutil.WriteError(w, r, apiErr)
			return
		}
	}
	id := ptr.Deref(params.IdempotencyKey, uuid.New())
	change, fresh, apiErr := s.reserveAgent(ctx, access, id, name, settings, write)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	row, agt, apiErr := s.submitAgent(ctx, access, change, fresh, write, nil)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	s.writeAgent(w, r, access, http.StatusCreated, row, agt)
}

// validateAgentSettings checks what the control plane knows. A customer
// cluster checks references itself.
func (s *Service) validateAgentSettings(ctx context.Context, access resourceAccess, req gatewayapi.UpdateAgentRequest, fields []gatewayapi.FieldError) *apiutil.APIError {
	auth, _ := requestAuthState(ctx)
	if auth.workspaceType == agentzv1alpha1.WorkspaceTypeCoding && req.Memory != nil && req.Memory.Enabled {
		return apiutil.NewError(http.StatusForbidden, "feature_disabled", "memory is disabled in coding workspaces", nil)
	}
	if access.installationID == "" {
		if req.Sandbox != nil {
			invalid, err := s.validateAgentSandbox(ctx, access.namespace, *req.Sandbox)
			if err != nil {
				return apiutil.RequestFailed(err)
			}
			fields = append(fields, invalid...)
		}
		if req.Skills != nil {
			invalid, err := s.validateSkillRefs(ctx, access.namespace, *req.Skills)
			if err != nil {
				return apiutil.RequestFailed(err)
			}
			fields = append(fields, invalid...)
		}
	}
	if len(fields) > 0 {
		return invalidRequest(fields...)
	}
	return nil
}

// reserveAgent takes the name, the owner and, on a customer cluster, one of its
// agent slots in a single transaction. Repeating it returns the same attempt.
func (s *Service) reserveAgent(ctx context.Context, a resourceAccess, id uuid.UUID, name string, settings gatewayapi.UpdateAgentRequest, write *pb.AgentWrite) (gatewaydb.ConfigurationChange, bool, *apiutil.APIError) {
	var change gatewaydb.ConfigurationChange
	var fresh bool
	planned := &agentzv1alpha1.Agent{
		Spec: agentzv1alpha1.AgentSpec{
			ResourceAudit: agentzv1alpha1.ResourceAudit{
				CreatedByUserID:      a.userID,
				LastModifiedByUserID: a.userID,
			},
			Appearance:       settings.Appearance,
			AutoArchiveHours: ptr.Deref(settings.AutoArchiveHours, 0),
			Skills:           resourceReferencesToCRD(ptr.Deref(settings.Skills, nil)),
		},
	}
	if settings.Sandbox != nil {
		planned.Spec.SandboxRef = resourceReferencesToCRD([]gatewayapi.ResourceReference{*settings.Sandbox})[0]
	}
	if settings.Browser != nil {
		planned.Spec.Browser.Enabled = settings.Browser.Enabled
	}
	if settings.Memory != nil {
		planned.Spec.Memory.Enabled = settings.Memory.Enabled
	}
	observation, err := agentSummary(planned)
	if err != nil {
		return change, false, apiutil.RequestFailed(err)
	}
	err = pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		// Lock the organization before the reservation trigger locks the workspace.
		if apiErr := authorizeAgentCreation(ctx, q, a); apiErr != nil {
			return apiErr
		}
		var apiErr *apiutil.APIError
		change, fresh, apiErr = reserveConfiguration(ctx, q, a, agentConfiguration, name, "create", id, "", write)
		if apiErr != nil {
			return apiErr
		}
		if !fresh {
			return nil
		}
		if a.installationID != "" {
			if apiErr := requireAgentSlot(ctx, q, a.installationID); apiErr != nil {
				return apiErr
			}
		}
		_, err := q.GatewayCreateAgent(ctx, gatewaydb.GatewayCreateAgentParams{
			TenantNamespace: a.namespace,
			AgentName:       name,
			ResourceID:      change.ResourceID,
			Observation:     observation,
		})
		if err != nil {
			return err
		}
		_, err = q.GatewayCreateAgentOwner(ctx, gatewaydb.GatewayCreateAgentOwnerParams{
			AgentName:      name,
			CreatorUserID:  a.userID,
			OwnerUserID:    a.userID,
			WorkspaceID:    a.workspaceID,
			OrganizationID: a.organizationID,
		})
		return err
	})
	if err != nil {
		return change, false, mapGatewayStoreError("create agent", err)
	}
	return change, fresh, nil
}

func requireAgentSlot(ctx context.Context, q *gatewaydb.Queries, installationID string) *apiutil.APIError {
	id, err := uuid.Parse(installationID)
	if err != nil {
		return apiutil.RequestFailed(err)
	}
	slots, err := q.GatewayAgentSlots(ctx, id)
	if err != nil {
		return apiutil.RequestFailed(fmt.Errorf("count agent slots: %w", err))
	}
	if slots.SlotLimit == 0 {
		err := errors.New("cluster has not confirmed its agent limit")
		return apiutil.NewError(
			http.StatusServiceUnavailable, "cluster_unavailable",
			"This cluster has not confirmed its agent limit yet. Try again shortly.", err,
		)
	}
	if slots.Used >= slots.SlotLimit {
		return agentSlotsExhausted(runtime.AgentsFull(int(slots.SlotLimit)), errors.New("agent slots are reserved"))
	}
	return nil
}

func agentSlotsExhausted(message string, err error) *apiutil.APIError {
	return apiutil.NewError(http.StatusConflict, "quota_exceeded", message, err)
}

// authorizeAgentCreation locks what authorizes a creation until it commits.
func authorizeAgentCreation(ctx context.Context, q *gatewaydb.Queries, a resourceAccess) *apiutil.APIError {
	if _, err := q.GatewayLockAgentQuota(ctx, a.organizationID); err != nil {
		return mapGatewayStoreError("lock Agent quota", err)
	}
	_, err := q.GatewayLockActiveWorkspace(ctx, gatewaydb.GatewayLockActiveWorkspaceParams{
		ID:             a.workspaceID,
		OrganizationID: a.organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return resourceForbidden(errors.New("agent creation requires an active Workspace"))
	}
	if err != nil {
		return apiutil.RequestFailed(fmt.Errorf("lock Agent Workspace: %w", err))
	}
	_, err = q.GatewayLockActiveOrganizationMember(ctx, gatewaydb.GatewayLockActiveOrganizationMemberParams{
		UserID:         a.userID,
		OrganizationID: a.organizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return resourceForbidden(errors.New("agent creation requires active membership"))
	}
	if err != nil {
		return apiutil.RequestFailed(fmt.Errorf("lock Agent creator membership: %w", err))
	}
	effective, err := authorization.New(q).Resolve(ctx, authorization.Subject{
		UserID:         a.userID,
		OrganizationID: a.organizationID,
	})
	if err != nil {
		return apiutil.RequestFailed(fmt.Errorf("recheck Agent creation authority: %w", err))
	}
	if !effective.Allows(a.scope(), authorization.OperationCreateAgent) {
		return resourceForbidden(errors.New("agent creation authority was revoked"))
	}
	return nil
}

// readAgent reads an agent's configuration from the target that owns it.
func (s *Service) readAgent(ctx context.Context, a resourceAccess, name string) (*agentzv1alpha1.Agent, *apiutil.APIError) {
	target, err := s.agentTarget(a)
	if err != nil {
		return nil, configurationError(err)
	}
	ctx, cancel := context.WithTimeout(ctx, agentCallTimeout)
	defer cancel()
	page, err := target.list(ctx, &pb.ListAgentsRequest{Scope: a.configurationScope(), Name: name})
	if err != nil {
		return nil, configurationError(err)
	}
	if len(page.Items) != 1 || page.Items[0].Name != name {
		return nil, agentNotFound(name)
	}
	agt, err := decodeAgent(page.Items[0], a.namespace)
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	return agt, nil
}

// readAgentTools also reads the agent's uploaded tools, which records leave out.
func (s *Service) readAgentTools(ctx context.Context, a resourceAccess, name string) (*agentzv1alpha1.Agent, *apiutil.APIError) {
	ctx, cancel := context.WithTimeout(ctx, agentCallTimeout)
	defer cancel()
	if a.installationID == "" {
		agt := &agentzv1alpha1.Agent{}
		err := s.kube.authorityReader().Get(ctx, types.NamespacedName{Namespace: a.namespace, Name: name}, agt)
		if err != nil {
			return nil, mapKubeHTTPError("get agent", err)
		}
		if !configuration.Live(agt) {
			return nil, apiutil.Conflict("agent is not available", nil)
		}
		return agt, nil
	}
	conn, err := s.clusterConn(a.installationID)
	if err != nil {
		return nil, configurationError(err)
	}
	record, err := runtime.ReadRemoteAgent(ctx, conn, &pb.ReadAgentRequest{Scope: a.configurationScope(), Name: name})
	if err != nil {
		return nil, configurationError(err)
	}
	if record.Name != name {
		return nil, agentNotFound(name)
	}
	agt, err := decodeAgent(record, a.namespace)
	if err != nil {
		return nil, apiutil.RequestFailed(err)
	}
	return agt, nil
}

// UpdateAgent handles PUT /api/agent/{agentName}.
func (s *Service) UpdateAgent(w http.ResponseWriter, r *http.Request, agentName gatewayapi.AgentNamePath, params gatewayapi.UpdateAgentParams) {
	ctx := r.Context()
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
	access, apiErr := s.resolveAgentAccess(ctx, name, authorization.OperationUpdateAgent)
	if apiErr != nil {
		s.rejectResource(w, r, access, name, apiErr)
		return
	}
	var fields []gatewayapi.FieldError
	if req == (gatewayapi.UpdateAgentRequest{}) {
		fields = append(fields, gatewayapi.FieldError{
			Field:   "body",
			Message: "must include at least one mutable field",
		})
	}
	if apiErr := s.validateAgentSettings(ctx, access, req, fields); apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	data, err := json.Marshal(req)
	if err != nil {
		apiutil.WriteError(w, r, apiutil.RequestFailed(err))
		return
	}
	before, apiErr := s.readAgent(ctx, access, name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	id := uuid.New()
	revision := configuration.Revision(before)
	if params.IdempotencyKey != nil {
		id = *params.IdempotencyKey
		attempted, err := s.attemptedRevision(ctx, id)
		if err != nil {
			apiutil.WriteError(w, r, apiutil.RequestFailed(err))
			return
		}
		revision = cmp.Or(attempted, revision)
	}
	if params.IfMatch != nil {
		revision = *params.IfMatch
	}
	write := &pb.AgentWrite{SettingsJson: data}
	change, fresh, apiErr := s.reserveConfiguration(ctx, access, agentConfiguration, name, "edit", id, revision, write)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	row, agt, apiErr := s.submitAgent(ctx, access, change, fresh, write, before)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	if access.installationID == "" {
		// SQL settings can commit after the Kubernetes informer event.
		s.kube.resolver.agents.publish(agt, false)
	}
	s.writeAgent(w, r, access, http.StatusOK, row, agt)
}

func (s *Service) submitAgent(ctx context.Context, a resourceAccess, change gatewaydb.ConfigurationChange, fresh bool, write *pb.AgentWrite, before *agentzv1alpha1.Agent) (gatewaydb.Agent, *agentzv1alpha1.Agent, *apiutil.APIError) {
	target, err := s.agentTarget(a)
	if err != nil {
		return gatewaydb.Agent{}, nil, configurationError(err)
	}
	ctx, cancel := context.WithTimeout(ctx, agentWriteTimeout)
	defer cancel()
	change, item, apiErr := submitConfiguration(ctx, s, a, change, fresh, configurationWriter[*pb.AgentRecord]{
		stage:   withChange(write, &write.Change, target.stage),
		save:    withChange(write, &write.Change, target.save),
		resolve: target.resolve,
	})
	if apiErr != nil {
		if change.Action == "create" {
			s.releaseRejectedAgent(ctx, a, change)
		}
		return gatewaydb.Agent{}, nil, apiErr
	}
	return s.savedAgent(ctx, a, change, item, before, write.Tool)
}

// savedAgent records a decision its target has confirmed.
func (s *Service) savedAgent(ctx context.Context, a resourceAccess, change gatewaydb.ConfigurationChange, item *pb.AgentRecord, before *agentzv1alpha1.Agent, tool *pb.AgentToolChange) (gatewaydb.Agent, *agentzv1alpha1.Agent, *apiutil.APIError) {
	var row gatewaydb.Agent
	if !confirms(item, change) {
		return row, nil, configurationConflict()
	}
	agt, err := decodeAgent(item, a.namespace)
	if err != nil {
		return row, nil, apiutil.RequestFailed(err)
	}
	observation, err := agentSummary(agt)
	if err != nil {
		return row, nil, apiutil.RequestFailed(err)
	}
	err = pgx.BeginFunc(ctx, s.db.pool, func(tx pgx.Tx) error {
		q := gatewaydb.New(tx)
		_, err := q.CompleteConfiguration(ctx, gatewaydb.CompleteConfigurationParams{
			OperationID: change.OperationID,
			Uid:         change.Uid,
			Outcome:     "saved",
			Revision:    configuration.Revision(agt),
			State:       string(agentStatus(agt)),
		})
		repeated := errors.Is(err, pgx.ErrNoRows)
		if err != nil && !repeated {
			return err
		}
		if repeated {
			current, err := q.ConfigurationAttempt(ctx, change.OperationID)
			if err != nil {
				return err
			}
			if current.Outcome != "saved" {
				return configurationConflict()
			}
		}
		row, err = q.GatewayBindAgent(ctx, gatewaydb.GatewayBindAgentParams{
			TenantNamespace: a.namespace,
			AgentName:       change.Name,
			ResourceID:      change.ResourceID,
			Uid:             change.Uid,
			Observation:     observation,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return agentNotFound(change.Name)
		}
		if err != nil || repeated {
			return err
		}
		event := agentEvent{
			access: a,
			name:   change.Name,
			action: "agent.create",
			after: []gatewayapi.EventTrailField{
				{Field: gatewayapi.EventTrailFieldName, Value: change.Name},
				{Field: gatewayapi.EventTrailFieldUserID, Value: a.userID},
			},
		}
		if change.Action == "edit" {
			if err := q.GatewayNotifyChatSessionPolicy(ctx); err != nil {
				return fmt.Errorf("notify session policy: %w", err)
			}
			event.action = "agent.modify"
			event.before = agentConfigurationEventTrailFields(change.Name, before)
			event.after = agentConfigurationEventTrailFields(change.Name, agt)
			if tool != nil {
				event.action, event.before, event.after = agentToolEvent(tool, configuration.Revision(before), configuration.Revision(agt))
			}
		}
		event.after = append(event.after, agentIdentity(row))
		return createAgentEventTrail(ctx, q, event)
	})
	if err != nil {
		return row, nil, mapGatewayStoreError("save agent", err)
	}
	s.placedAgents.forget(a.workspaceID)
	return row, agt, nil
}

func agentToolEvent(tool *pb.AgentToolChange, before, after string) (string, []gatewayapi.EventTrailField, []gatewayapi.EventTrailField) {
	action := "agent.tool.replace"
	switch {
	case tool.Create:
		action = "agent.tool.create"
	case len(tool.ToolJson) == 0:
		action = "agent.tool.delete"
	}
	fields := func(revision string) []gatewayapi.EventTrailField {
		return []gatewayapi.EventTrailField{
			{Field: gatewayapi.EventTrailFieldName, Value: tool.Name},
			{Field: gatewayapi.EventTrailFieldState, Value: revision},
		}
	}
	return action, fields(before), fields(after)
}

// releaseRejectedAgent frees the name and slot of a creation its target
// refused, once nothing of it is left there.
func (s *Service) releaseRejectedAgent(ctx context.Context, a resourceAccess, change gatewaydb.ConfigurationChange) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentCallTimeout)
	defer cancel()
	release := func() error {
		current, err := s.db.queries.ConfigurationAttempt(ctx, change.OperationID)
		if err != nil || current.Outcome != "rejected" {
			return err
		}
		target, err := s.agentTarget(a)
		if err != nil {
			return err
		}
		deletion, err := target.remove(ctx, &pb.AgentRef{
			Scope:      a.configurationScope(),
			Name:       change.Name,
			ResourceId: change.ResourceID,
		})
		if err != nil || !deletion.Complete {
			return errors.Join(err, s.abandonAgent(ctx, a, change))
		}
		return s.db.queries.GatewayReleaseAgent(ctx, gatewaydb.GatewayReleaseAgentParams{
			OrganizationID:  a.organizationID,
			WorkspaceID:     a.workspaceID,
			TenantNamespace: a.namespace,
			AgentName:       change.Name,
			ResourceID:      change.ResourceID,
		})
	}
	if err := release(); err != nil {
		slog.WarnContext(ctx, "release refused agent", "namespace", a.namespace, "agent", change.Name, "err", err)
	}
}

// abandonAgent queues the removal of an agent that never became active.
func (s *Service) abandonAgent(ctx context.Context, a resourceAccess, change gatewaydb.ConfigurationChange) error {
	row, err := s.db.queries.GatewayGetAgentForDeletion(ctx, gatewaydb.GatewayGetAgentForDeletionParams{
		TenantNamespace: a.namespace,
		AgentName:       change.Name,
	})
	if errors.Is(err, pgx.ErrNoRows) || err == nil && row.ResourceID != change.ResourceID {
		return nil
	}
	if err != nil {
		return err
	}
	row.KubernetesUid = cmp.Or(row.KubernetesUid, change.Uid)
	return s.queueAgentCleanup(ctx, row)
}

// repairAgent settles a write whose response was lost.
func (s *Service) repairAgent(ctx context.Context, a resourceAccess, change gatewaydb.ConfigurationChange) *apiutil.APIError {
	if change.Uid == "" {
		// Queueing the cleanup also rejects the change, which contends with a
		// request that is still binding its stage.
		if err := s.abandonAgent(ctx, a, change); err != nil {
			return apiutil.RequestFailed(err)
		}
		return s.completeConfiguration(ctx, change, "rejected", "")
	}
	target, err := s.agentTarget(a)
	if err != nil {
		return configurationError(err)
	}
	item, err := target.resolve(ctx, configurationChange(a, change))
	if err != nil {
		failure := s.failedConfiguration(ctx, change, err)
		if failure.Status < http.StatusInternalServerError && change.Action == "create" {
			if err := s.abandonAgent(ctx, a, change); err != nil {
				return apiutil.RequestFailed(err)
			}
		}
		return failure
	}
	_, _, apiErr := s.savedAgent(ctx, a, change, item, nil, nil)
	return apiErr
}

// wakePlacedAgent asks a customer cluster to start an agent. A lost reply is
// safe to repeat.
func (s *Service) wakePlacedAgent(ctx context.Context, a resourceAccess, name string) *apiutil.APIError {
	ref, apiErr := s.agentRef(ctx, a, name)
	if apiErr != nil {
		return apiErr
	}
	client, err := s.placedAgentClient(a)
	if err != nil {
		return configurationError(err)
	}
	ctx, cancel := context.WithTimeout(ctx, agentCallTimeout)
	defer cancel()
	if _, err := client.Wake(ctx, &pb.WakeAgentRequest{Agent: ref, RetryFailed: true}); err != nil {
		return configurationError(err)
	}
	s.placedAgents.forget(a.workspaceID)
	return nil
}

func (s *Service) placedAgentModels(w http.ResponseWriter, r *http.Request, a resourceAccess, name string) {
	ref, apiErr := s.agentRef(r.Context(), a, name)
	if apiErr != nil {
		apiutil.WriteError(w, r, apiErr)
		return
	}
	client, err := s.placedAgentClient(a)
	if err != nil {
		apiutil.WriteError(w, r, configurationError(err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), agentCallTimeout)
	defer cancel()
	models, err := client.Models(ctx, ref)
	if err != nil {
		apiutil.WriteError(w, r, configurationError(err))
		return
	}
	catalog := make([]gatewayapi.AgentModelCatalogEntry, 0, len(models.Models))
	for _, model := range models.Models {
		catalog = append(catalog, gatewayapi.AgentModelCatalogEntry{
			ProviderId: model.ProviderId,
			ModelId:    model.ModelId,
			Providers:  append([]string{}, model.Providers...),
		})
	}
	apiutil.WriteJSON(w, http.StatusOK, catalog)
}

// placedAgentViews shares one read of a workspace's agents among its viewers.
type placedAgentViews struct {
	loads  singleflight.Group
	mu     sync.Mutex
	recent map[string]placedAgentView
}

type placedAgentView struct {
	expires time.Time
	agents  map[string]*agentzv1alpha1.Agent
}

const placedAgentsFresh = time.Second

func (v *placedAgentViews) forget(workspaceID string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.recent, workspaceID)
}

func (v *placedAgentViews) get(workspaceID string) (map[string]*agentzv1alpha1.Agent, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	view, ok := v.recent[workspaceID]
	return view.agents, ok && time.Now().Before(view.expires)
}

func (v *placedAgentViews) put(workspaceID string, agents map[string]*agentzv1alpha1.Agent) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	if v.recent == nil {
		v.recent = map[string]placedAgentView{}
	}
	for id, view := range v.recent {
		if now.After(view.expires) {
			delete(v.recent, id)
		}
	}
	v.recent[workspaceID] = placedAgentView{expires: now.Add(placedAgentsFresh), agents: agents}
}

// livePlacedAgents reads the agents of a workspace on a customer cluster by
// UID, and keeps their summaries for when the cluster cannot be reached.
func (s *Service) livePlacedAgents(ctx context.Context, a resourceAccess) (map[string]*agentzv1alpha1.Agent, error) {
	if agents, ok := s.placedAgents.get(a.workspaceID); ok {
		return agents, nil
	}
	result := s.placedAgents.loads.DoChan(a.workspaceID, func() (any, error) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), agentListTimeout)
		defer cancel()
		readAt := time.Now()
		agents, err := s.readPlacedAgents(ctx, a)
		if err != nil {
			return nil, err
		}
		observed := gatewaydb.GatewayObserveAgentsParams{
			TenantNamespace: a.namespace,
			ObservedAt:      readAt,
		}
		for uid, agt := range agents {
			summary, err := agentSummary(agt)
			if err != nil {
				return nil, err
			}
			observed.Uids = append(observed.Uids, uid)
			observed.Observations = append(observed.Observations, string(summary))
		}
		if len(agents) > 0 {
			if err := s.db.queries.GatewayObserveAgents(ctx, observed); err != nil {
				slog.WarnContext(ctx, "keep agent summaries", "workspace", a.workspaceID, "err", err)
			}
		}
		s.placedAgents.put(a.workspaceID, agents)
		return agents, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case loaded := <-result:
		if loaded.Err != nil {
			return nil, loaded.Err
		}
		return loaded.Val.(map[string]*agentzv1alpha1.Agent), nil
	}
}

func (s *Service) readPlacedAgents(ctx context.Context, a resourceAccess) (map[string]*agentzv1alpha1.Agent, error) {
	target, err := s.agentTarget(a)
	if err != nil {
		return nil, err
	}
	agents := map[string]*agentzv1alpha1.Agent{}
	req := &pb.ListAgentsRequest{Scope: a.configurationScope()}
	for {
		page, err := target.list(ctx, req)
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			agt, err := decodeAgent(item, a.namespace)
			if err != nil {
				return nil, err
			}
			agents[item.Uid] = agt
		}
		if page.NextPageToken == "" {
			return agents, nil
		}
		req.PageToken = page.NextPageToken
	}
}

func placedAgentAccess(workspace gatewaydb.Workspace) resourceAccess {
	access := resourceAccess{
		organizationID: workspace.OrganizationID,
		workspaceID:    workspace.ID,
		namespace:      workspace.Namespace,
		userID:         "system",
		owner:          metav1.OwnerReference{UID: types.UID(workspace.WorkerUid.String)},
	}
	if workspace.InstallationID.Valid {
		access.installationID = uuid.UUID(workspace.InstallationID.Bytes).String()
	}
	return access
}

// syncPlacedAgentRows releases agents that were deleted on their cluster
// without the control plane.
func (s *Service) syncPlacedAgentRows(ctx context.Context) error {
	workspaces, err := s.db.queries.GatewayPlacedAgentWorkspaces(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, workspace := range workspaces {
		// Read the rows first. An agent bound after them is not missing.
		rows, err := s.db.queries.GatewayListCleanupAgents(ctx, workspace.Namespace)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		call, cancel := context.WithTimeout(ctx, agentCallTimeout)
		live, err := s.readPlacedAgents(call, placedAgentAccess(workspace))
		cancel()
		if err != nil {
			// An unreachable cluster says nothing about its agents.
			continue
		}
		for _, row := range rows {
			if row.Deleting || row.KubernetesUid == "" || live[row.KubernetesUid] != nil {
				continue
			}
			errs = append(errs, s.queueAgentCleanup(ctx, gatewaydb.Agent{
				TenantNamespace: workspace.Namespace,
				AgentName:       row.AgentName,
				CreatedAt:       row.CreatedAt,
				KubernetesUid:   row.KubernetesUid,
			}))
		}
	}
	return errors.Join(errs...)
}

func placedAgentsSettled(items []gatewayapi.Agent) bool {
	return !slices.ContainsFunc(items, func(item gatewayapi.Agent) bool {
		return item.Status == gatewayapi.WAKING || item.Status == gatewayapi.PROGRESSING
	})
}
