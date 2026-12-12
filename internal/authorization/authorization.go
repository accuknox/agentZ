/*
Copyright 2026 AccuKnox Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package authorization resolves product permissions from stable Role identities.
package authorization

import (
	"context"
	_ "embed"
	"fmt"

	cedar "github.com/cedar-policy/cedar-go"

	gatewaydb "github.com/accuknox/agentz/internal/gateway/db"
)

//go:embed agent.cedar
var agentPolicy []byte

var agentPolicies = func() *cedar.PolicySet {
	policies, err := cedar.NewPolicySetFromBytes("agent.cedar", agentPolicy)
	if err != nil {
		panic(fmt.Sprintf("compile Agent authorization policy: %v", err))
	}
	return policies
}()

// Operation identifies a generated gateway operation.
type Operation string

const (
	// OperationListGuardrailConnections manages scoped prompt safeguards.
	OperationListGuardrailConnections Operation = "listGuardrailConnections"
	// OperationGetGuardrailConnection manages scoped prompt safeguards.
	OperationGetGuardrailConnection Operation = "getGuardrailConnection"
	// OperationDiscoverGuardrailConnectionResources browses resources using a saved connection.
	OperationDiscoverGuardrailConnectionResources Operation = "discoverGuardrailConnectionResources"
	// OperationCreateGuardrailConnection manages scoped prompt safeguards.
	OperationCreateGuardrailConnection Operation = "createGuardrailConnection"
	// OperationUpdateGuardrailConnection manages scoped prompt safeguards.
	OperationUpdateGuardrailConnection Operation = "updateGuardrailConnection"
	// OperationDeleteGuardrailConnection manages scoped prompt safeguards.
	OperationDeleteGuardrailConnection Operation = "deleteGuardrailConnection"
	// OperationListGuardrailPolicies manages scoped prompt safeguards.
	OperationListGuardrailPolicies Operation = "listGuardrailPolicies"
	// OperationGetGuardrailPolicy manages scoped prompt safeguards.
	OperationGetGuardrailPolicy Operation = "getGuardrailPolicy"
	// OperationCreateGuardrailPolicy manages scoped prompt safeguards.
	OperationCreateGuardrailPolicy Operation = "createGuardrailPolicy"
	// OperationUpdateGuardrailPolicy manages scoped prompt safeguards.
	OperationUpdateGuardrailPolicy Operation = "updateGuardrailPolicy"
	// OperationDeleteGuardrailPolicy manages scoped prompt safeguards.
	OperationDeleteGuardrailPolicy Operation = "deleteGuardrailPolicy"
	// OperationGetGuardrailSettings reads organization guardrail settings.
	OperationGetGuardrailSettings Operation = "getGuardrailSettings"
	// OperationGetEffectiveGuardrails resolves mandatory and optional guardrail checks.
	OperationGetEffectiveGuardrails Operation = "getEffectiveGuardrails"
	// OperationUpdateGuardrailSettings changes the organization baseline.
	OperationUpdateGuardrailSettings Operation = "updateGuardrailSettings"
	// OperationListGuardrailEvents reads scoped guardrail audit history.
	OperationListGuardrailEvents Operation = "listGuardrailEvents"
	// OperationGetGuardrailEvent reads a retained evaluation and captured content.
	OperationGetGuardrailEvent Operation = "getGuardrailEvent"
	// OperationListSkills lists immutable Skill resources.
	OperationListSkills Operation = "listSkills"
	// OperationCreateSkill creates an immutable Skill resource.
	OperationCreateSkill Operation = "createSkill"
	// OperationUpdateSkill modifies an immutable Skill resource.
	OperationUpdateSkill Operation = "updateSkill"
	// OperationDeleteSkill deletes an immutable Skill resource.
	OperationDeleteSkill Operation = "deleteSkill"
	// OperationListSandboxes lists Sandbox resources.
	OperationListSandboxes Operation = "listSandboxes"
	// OperationCreateSandbox creates a Sandbox resource.
	OperationCreateSandbox Operation = "createSandbox"
	// OperationUpdateSandbox modifies a Sandbox resource.
	OperationUpdateSandbox Operation = "updateSandbox"
	// OperationDeleteSandbox deletes a Sandbox resource.
	OperationDeleteSandbox Operation = "deleteSandbox"
	// OperationListMCPConnections lists MCP Connection resources.
	OperationListMCPConnections Operation = "listMCPConnections"
	// OperationWatchMCPConnections watches MCP Connection resources.
	OperationWatchMCPConnections Operation = "watchMCPConnections"
	// OperationGetMCPConnection reads one MCP Connection resource.
	OperationGetMCPConnection Operation = "getMCPConnection"
	// OperationCreateMCPConnection creates an MCP Connection resource.
	OperationCreateMCPConnection Operation = "createMCPConnection"
	// OperationReauthenticateMCPConnection replaces MCP credentials.
	OperationReauthenticateMCPConnection Operation = "reauthenticateMCPConnection"

	// OperationDeleteMCPConnection deletes an MCP Connection resource.
	OperationDeleteMCPConnection Operation = "deleteMCPConnection"
	// OperationListInferenceProviders lists Inference Provider resources.
	OperationListInferenceProviders Operation = "listInferenceProviders"
	// OperationWatchInferenceProviders watches Inference Provider resources.
	OperationWatchInferenceProviders Operation = "watchInferenceProviders"
	// OperationGetInferenceProvider reads one Inference Provider resource.
	OperationGetInferenceProvider Operation = "getInferenceProvider"
	// OperationGetInferenceProviderUsage reads Inference Provider usage.
	OperationGetInferenceProviderUsage Operation = "getInferenceProviderUsage"
	// OperationRefreshInferenceProviderModels reads current Provider models.
	OperationRefreshInferenceProviderModels Operation = "refreshInferenceProviderModels"
	// OperationListInferenceProviderCatalog reads the Provider catalog.
	OperationListInferenceProviderCatalog Operation = "listInferenceProviderCatalog"
	// OperationListInferenceModelSuggestions reads catalog model suggestions.
	OperationListInferenceModelSuggestions Operation = "listInferenceModelSuggestions"
	// OperationCreateInferenceProvider creates an Inference Provider resource.
	OperationCreateInferenceProvider Operation = "createInferenceProvider"
	// OperationCreateInferenceProviderOAuthTicket creates Provider credentials.
	OperationCreateInferenceProviderOAuthTicket Operation = "createInferenceProviderOAuthTicket"
	// OperationReauthenticateInferenceProviderOAuthTicket authorizes
	// subscription replacement sign-in.
	OperationReauthenticateInferenceProviderOAuthTicket Operation = "reauthenticateInferenceProviderOAuthTicket"

	// OperationUpdateInferenceProvider modifies an Inference Provider resource.
	OperationUpdateInferenceProvider Operation = "updateInferenceProvider"
	// OperationDeleteInferenceProvider deletes an Inference Provider resource.
	OperationDeleteInferenceProvider Operation = "deleteInferenceProvider"
	// OperationListInferencePools lists Inference Pool resources.
	OperationListInferencePools Operation = "listInferencePools"
	// OperationWatchInferencePools watches Inference Pool resources.
	OperationWatchInferencePools Operation = "watchInferencePools"
	// OperationGetInferencePool reads one Inference Pool resource.
	OperationGetInferencePool Operation = "getInferencePool"
	// OperationGetInferencePoolUsage reads Inference Pool usage.
	OperationGetInferencePoolUsage Operation = "getInferencePoolUsage"
	// OperationCreateInferencePool creates an Inference Pool resource.
	OperationCreateInferencePool Operation = "createInferencePool"
	// OperationUpdateInferencePool modifies an Inference Pool resource.
	OperationUpdateInferencePool Operation = "updateInferencePool"
	// OperationDeleteInferencePool deletes an Inference Pool resource.
	OperationDeleteInferencePool Operation = "deleteInferencePool"
	// OperationListAgents lists Agent resources.
	OperationListAgents Operation = "listAgents"
	// OperationWatchAgents watches Agent resources.
	OperationWatchAgents Operation = "watchAgents"
	// OperationCreateAgent creates an Agent resource.
	OperationCreateAgent Operation = "createAgent"
	// OperationUpdateAgent modifies an Agent resource.
	OperationUpdateAgent Operation = "updateAgent"
	// OperationDeleteAgent deletes an Agent resource.
	OperationDeleteAgent Operation = "deleteAgent"
	// OperationShareAuthoredAgent shares an Agent owned by the caller.
	OperationShareAuthoredAgent Operation = "shareAuthoredAgent"
	// OperationShareNonAuthoredAgent shares an Agent through delegation.
	OperationShareNonAuthoredAgent Operation = "shareNonAuthoredAgent"
	// OperationUseSharedAgent uses a shared Agent.
	OperationUseSharedAgent Operation = "useSharedAgent"
	// OperationReadSharedSecret reads shared Agent secret metadata.
	OperationReadSharedSecret Operation = "readSharedSecret"
	// OperationWriteSharedSecret writes a shared Agent secret.
	OperationWriteSharedSecret Operation = "writeSharedSecret"
	// OperationDeleteSharedSecret deletes a shared Agent secret.
	OperationDeleteSharedSecret Operation = "deleteSharedSecret"
	// OperationListAPIKeys lists Workspace API key metadata.
	OperationListAPIKeys Operation = "listAPIKeys"
	// OperationCreateAPIKey creates a Workspace API key.
	OperationCreateAPIKey Operation = "createAPIKey"
	// OperationDeleteAPIKey deletes a Workspace API key.
	OperationDeleteAPIKey Operation = "deleteAPIKey"
	// OperationReadObservability reads Workspace observability.
	OperationReadObservability Operation = "readObservability"
)

// BearerScope returns the generated bearer scope for the operation.
func (o Operation) BearerScope() (string, bool) {
	resource, action, ok := o.Permission()
	if !ok {
		return "", false
	}
	return string(resource) + "." + string(action), true
}

// Subject identifies a User within one Organisation.
type Subject struct {
	UserID         string
	OrganizationID string
}

// Scope identifies an Organisation or one of its Workspaces.
type Scope struct {
	OrganizationID string
	WorkspaceID    string
}

// Queries is the generated persistence used to resolve assigned Role grants.
type Queries interface {
	GatewayResolvePermissions(ctx context.Context, arg gatewaydb.GatewayResolvePermissionsParams) ([]gatewaydb.GatewayResolvePermissionsRow, error)
}

// Resolver resolves direct and Team Role grants for one active Organisation Membership.
type Resolver struct {
	queries Queries
}

// New returns a Resolver backed by generated sqlc queries.
func New(queries Queries) *Resolver {
	return &Resolver{queries: queries}
}

// Effective is an immutable snapshot of one Subject's effective permissions.
type Effective struct {
	userID          string
	organizationID  string
	active          bool
	superadmin      bool
	workspaceAdmins map[string]struct{}
	grants          map[grantKey]struct{}
}

type grantKey struct {
	workspaceID string
	resource    gatewaydb.PermissionResource
	action      gatewaydb.PermissionAction
}

type agentCapabilityCheck struct {
	name    string
	allowed *bool
}

// Resolve returns a fresh union of direct and Team Roles assigned to an active member.
// Missing and disabled Memberships resolve to no permissions.
func (r *Resolver) Resolve(ctx context.Context, subject Subject) (Effective, error) {
	effective := Effective{
		userID:          subject.UserID,
		organizationID:  subject.OrganizationID,
		workspaceAdmins: map[string]struct{}{},
		grants:          map[grantKey]struct{}{},
	}

	rows, err := r.queries.GatewayResolvePermissions(ctx, gatewaydb.GatewayResolvePermissionsParams{
		UserID:         subject.UserID,
		OrganizationID: subject.OrganizationID,
	})
	if err != nil {
		return Effective{}, fmt.Errorf("resolve Role permissions: %w", err)
	}
	if len(rows) == 0 || !rows[0].Active {
		return effective, nil
	}

	effective.active = true
	effective.superadmin = rows[0].Superadmin
	if effective.superadmin {
		return effective, nil
	}

	for _, row := range rows {
		if row.WorkspaceAdmin && row.WorkspaceID.Valid {
			effective.workspaceAdmins[row.WorkspaceID.String] = struct{}{}
		}
		if !row.Resource.Valid || !row.Action.Valid {
			continue
		}
		key := grantKey{
			workspaceID: row.WorkspaceID.String,
			resource:    row.Resource.PermissionResource,
			action:      row.Action.PermissionAction,
		}
		effective.grants[key] = struct{}{}
	}

	return effective, nil
}

// Agent describes the relationship facts used to authorize one Agent.
type Agent struct {
	Name        string
	OwnerUserID string
	ShareGrants []gatewaydb.AgentShareCapability
}

// AgentCapabilities is the complete action projection for one Agent.
type AgentCapabilities struct {
	Use             bool
	Modify          bool
	Delete          bool
	Share           bool
	ManageOwnership bool
	ReadSecrets     bool
	WriteSecrets    bool
	DeleteSecrets   bool
}

// CoversShare reports whether these effective capabilities contain every action
// represented by the proposed Agent Share grants.
func (c AgentCapabilities) CoversShare(grants []gatewaydb.AgentShareCapability) bool {
	if !c.Use {
		return false
	}
	for _, grant := range grants {
		switch grant {
		case gatewaydb.AgentShareCapabilityUseShared:
		case gatewaydb.AgentShareCapabilityShareNonAuthored:
			if !c.Share {
				return false
			}
		case gatewaydb.AgentShareCapabilityReadSharedSecret:
			if !c.ReadSecrets {
				return false
			}
		case gatewaydb.AgentShareCapabilityWriteSharedSecret:
			if !c.ReadSecrets || !c.WriteSecrets {
				return false
			}
		case gatewaydb.AgentShareCapabilityDeleteSharedSecret:
			if !c.ReadSecrets || !c.WriteSecrets || !c.DeleteSecrets {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// AgentCapabilities evaluates Workspace grants, ownership, and Agent Shares
// through the Cedar policy set.
func (e Effective) AgentCapabilities(scope Scope, agent Agent) (AgentCapabilities, error) {
	return e.agentCapabilities(scope, agent, false)
}

// CanUseAgent evaluates just the use action against the same Cedar entities.
func (e Effective) CanUseAgent(scope Scope, agent Agent) (bool, error) {
	c, err := e.agentCapabilities(scope, agent, true)
	return c.Use, err
}

func (e Effective) agentCapabilities(scope Scope, agent Agent, useOnly bool) (AgentCapabilities, error) {
	if !e.active || scope.OrganizationID != e.organizationID {
		return AgentCapabilities{}, nil
	}
	principal := cedar.NewEntityUID("User", cedar.String(e.userID))
	resource := cedar.NewEntityUID("Agent", cedar.String(agent.Name))
	workspaceGrants := make([]cedar.Value, 0, len(e.grants))
	for grant := range e.grants {
		if grant.workspaceID != scope.WorkspaceID || grant.resource != gatewaydb.PermissionResourceAgent {
			continue
		}
		workspaceGrants = append(workspaceGrants, cedar.NewEntityUID("Action", cedar.String(grant.action)))
	}
	shareGrants := make([]cedar.Value, 0, len(agent.ShareGrants))
	for _, grant := range agent.ShareGrants {
		shareGrants = append(shareGrants, cedar.NewEntityUID("Action", cedar.String(grant)))
	}
	entities := cedar.EntityMap{
		principal: {
			UID:        principal,
			Parents:    cedar.NewEntityUIDSet(),
			Attributes: cedar.NewRecord(nil),
		},
		resource: {
			UID:     resource,
			Parents: cedar.NewEntityUIDSet(),
			Attributes: cedar.NewRecord(cedar.RecordMap{
				"administrator":    cedar.Boolean(e.CanAdminister(scope)),
				"owner":            cedar.NewEntityUID("User", cedar.String(agent.OwnerUserID)),
				"share_grants":     cedar.NewSet(shareGrants...),
				"workspace_access": cedar.Boolean(e.HasAccess(scope)),
				"workspace_grants": cedar.NewSet(workspaceGrants...),
			}),
		},
	}

	allowed := func(action string) (bool, error) {
		decision, diagnostic := cedar.Authorize(agentPolicies, entities, cedar.Request{
			Principal: principal,
			Action:    cedar.NewEntityUID("Action", cedar.String(action)),
			Resource:  resource,
			Context:   cedar.NewRecord(nil),
		})
		if len(diagnostic.Errors) > 0 {
			return false, fmt.Errorf("evaluate Agent action %q: %v", action, diagnostic.Errors)
		}
		return decision == cedar.Allow, nil
	}

	if useOnly {
		use, err := allowed("use")
		return AgentCapabilities{Use: use}, err
	}
	var capabilities AgentCapabilities
	actions := []agentCapabilityCheck{
		{name: "use", allowed: &capabilities.Use},
		{name: "modify", allowed: &capabilities.Modify},
		{name: "delete", allowed: &capabilities.Delete},
		{name: "share", allowed: &capabilities.Share},
		{name: "manage_ownership", allowed: &capabilities.ManageOwnership},
		{name: "read_secrets", allowed: &capabilities.ReadSecrets},
		{name: "write_secrets", allowed: &capabilities.WriteSecrets},
		{name: "delete_secrets", allowed: &capabilities.DeleteSecrets},
	}
	for _, action := range actions {
		value, err := allowed(action.name)
		if err != nil {
			return AgentCapabilities{}, err
		}
		*action.allowed = value
	}
	return capabilities, nil
}

// CanReceiveAgentShare reports whether the subject's Workspace grants support
// every effective capability in the proposed Agent Share.
func (e Effective) CanReceiveAgentShare(scope Scope, grants []gatewaydb.AgentShareCapability) (bool, error) {
	agent := Agent{Name: "prospective-share", OwnerUserID: "owner", ShareGrants: grants}
	capabilities, err := e.AgentCapabilities(scope, agent)
	if err != nil {
		return false, err
	}
	return capabilities.CoversShare(grants), nil
}

// CanReceiveAgentShare reports whether the supplied Workspace grants support
// every effective capability in the proposed Agent Share.
func CanReceiveAgentShare(workspaceID string, workspaceGrants []gatewaydb.PermissionAction, administrator bool, grants []gatewaydb.AgentShareCapability) (bool, error) {
	effective := Effective{
		userID:          "recipient",
		organizationID:  "organization",
		active:          true,
		workspaceAdmins: map[string]struct{}{},
		grants:          map[grantKey]struct{}{},
	}
	if administrator {
		effective.workspaceAdmins[workspaceID] = struct{}{}
	}
	for _, action := range workspaceGrants {
		key := grantKey{
			workspaceID: workspaceID,
			resource:    gatewaydb.PermissionResourceAgent,
			action:      action,
		}
		effective.grants[key] = struct{}{}
	}
	return effective.CanReceiveAgentShare(Scope{OrganizationID: "organization", WorkspaceID: workspaceID}, grants)
}

// Active reports whether the subject has an enabled Membership in the
// Organisation. A grant-free active Membership remains active.
func (e Effective) Active() bool {
	return e.active
}

// Allows reports whether an explicitly mapped operation is allowed in the exact scope.
func (e Effective) Allows(scope Scope, operation Operation) bool {
	resource, action, mapped := operation.Permission()
	if !mapped || scope.OrganizationID != e.organizationID {
		return false
	}
	if e.CanAdminister(scope) {
		return true
	}

	key := grantKey{workspaceID: scope.WorkspaceID, resource: resource, action: action}
	_, allowed := e.grants[key]
	return allowed
}

// CanDelegate reports whether external apps may use a resource in the selected workspace.
func (e Effective) CanDelegate(scope Scope, resource gatewaydb.PermissionResource) bool {
	if !e.active || scope.OrganizationID != e.organizationID || scope.WorkspaceID == "" {
		return false
	}
	if e.CanAdminister(scope) {
		return true
	}
	_, allowed := e.grants[grantKey{
		workspaceID: scope.WorkspaceID,
		resource:    resource,
		action:      gatewaydb.PermissionActionDelegate,
	}]
	return allowed
}

// CanAdminister reports whether a built-in role bypass applies to the exact scope.
func (e Effective) CanAdminister(scope Scope) bool {
	if scope.OrganizationID != e.organizationID {
		return false
	}
	if e.superadmin {
		return true
	}
	if scope.WorkspaceID == "" {
		return false
	}
	_, ok := e.workspaceAdmins[scope.WorkspaceID]
	return ok
}

// HasAccess reports whether the subject has any active authority in the exact
// scope. Agent ownership depends on this so ownership alone cannot retain
// access after all independent authority is revoked.
func (e Effective) HasAccess(scope Scope) bool {
	if scope.OrganizationID != e.organizationID {
		return false
	}
	if e.CanAdminister(scope) {
		return true
	}
	for grant := range e.grants {
		if grant.workspaceID == scope.WorkspaceID {
			return true
		}
	}
	return false
}

// Permission returns the resource and action required by this operation.
func (operation Operation) Permission() (gatewaydb.PermissionResource, gatewaydb.PermissionAction, bool) {
	switch operation {
	case OperationListGuardrailEvents, OperationGetGuardrailEvent:
		return gatewaydb.PermissionResourceGuardrailEvent, gatewaydb.PermissionActionRead, true
	case OperationListGuardrailConnections,
		OperationDiscoverGuardrailConnectionResources,
		OperationGetGuardrailConnection:
		return gatewaydb.PermissionResourceGuardrailConnection, gatewaydb.PermissionActionRead, true
	case OperationCreateGuardrailConnection:
		return gatewaydb.PermissionResourceGuardrailConnection, gatewaydb.PermissionActionCreate, true
	case OperationUpdateGuardrailConnection:
		return gatewaydb.PermissionResourceGuardrailConnection, gatewaydb.PermissionActionModify, true
	case OperationDeleteGuardrailConnection:
		return gatewaydb.PermissionResourceGuardrailConnection, gatewaydb.PermissionActionDelete, true
	case OperationListGuardrailPolicies,
		OperationGetGuardrailPolicy,
		OperationGetGuardrailSettings,
		OperationGetEffectiveGuardrails:
		return gatewaydb.PermissionResourceGuardrailPolicy, gatewaydb.PermissionActionRead, true
	case OperationCreateGuardrailPolicy:
		return gatewaydb.PermissionResourceGuardrailPolicy, gatewaydb.PermissionActionCreate, true
	case OperationUpdateGuardrailPolicy, OperationUpdateGuardrailSettings:
		return gatewaydb.PermissionResourceGuardrailPolicy, gatewaydb.PermissionActionModify, true
	case OperationDeleteGuardrailPolicy:
		return gatewaydb.PermissionResourceGuardrailPolicy, gatewaydb.PermissionActionDelete, true

	case OperationListSkills:
		return gatewaydb.PermissionResourceSkill, gatewaydb.PermissionActionRead, true
	case OperationCreateSkill:
		return gatewaydb.PermissionResourceSkill, gatewaydb.PermissionActionCreate, true
	case OperationUpdateSkill:
		return gatewaydb.PermissionResourceSkill, gatewaydb.PermissionActionModify, true
	case OperationDeleteSkill:
		return gatewaydb.PermissionResourceSkill, gatewaydb.PermissionActionDelete, true
	case OperationListSandboxes:
		return gatewaydb.PermissionResourceSandbox, gatewaydb.PermissionActionRead, true
	case OperationCreateSandbox:
		return gatewaydb.PermissionResourceSandbox, gatewaydb.PermissionActionCreate, true
	case OperationUpdateSandbox:
		return gatewaydb.PermissionResourceSandbox, gatewaydb.PermissionActionModify, true
	case OperationDeleteSandbox:
		return gatewaydb.PermissionResourceSandbox, gatewaydb.PermissionActionDelete, true
	case OperationListMCPConnections, OperationWatchMCPConnections, OperationGetMCPConnection:
		return gatewaydb.PermissionResourceMcpConnection, gatewaydb.PermissionActionRead, true
	case OperationCreateMCPConnection:
		return gatewaydb.PermissionResourceMcpConnection, gatewaydb.PermissionActionCreate, true
	case OperationReauthenticateMCPConnection:
		return gatewaydb.PermissionResourceMcpConnection, gatewaydb.PermissionActionModify, true
	case OperationDeleteMCPConnection:
		return gatewaydb.PermissionResourceMcpConnection, gatewaydb.PermissionActionDelete, true
	case OperationListInferenceProviders,
		OperationWatchInferenceProviders,
		OperationGetInferenceProvider,
		OperationGetInferenceProviderUsage,
		OperationRefreshInferenceProviderModels,
		OperationListInferenceProviderCatalog,
		OperationListInferenceModelSuggestions:
		return gatewaydb.PermissionResourceInferenceProvider, gatewaydb.PermissionActionRead, true
	case OperationCreateInferenceProvider, OperationCreateInferenceProviderOAuthTicket:
		return gatewaydb.PermissionResourceInferenceProvider, gatewaydb.PermissionActionCreate, true
	case OperationUpdateInferenceProvider, OperationReauthenticateInferenceProviderOAuthTicket:
		return gatewaydb.PermissionResourceInferenceProvider, gatewaydb.PermissionActionModify, true
	case OperationDeleteInferenceProvider:
		return gatewaydb.PermissionResourceInferenceProvider, gatewaydb.PermissionActionDelete, true
	case OperationListInferencePools,
		OperationWatchInferencePools,
		OperationGetInferencePool,
		OperationGetInferencePoolUsage:
		return gatewaydb.PermissionResourceInferencePool, gatewaydb.PermissionActionRead, true
	case OperationCreateInferencePool:
		return gatewaydb.PermissionResourceInferencePool, gatewaydb.PermissionActionCreate, true
	case OperationUpdateInferencePool:
		return gatewaydb.PermissionResourceInferencePool, gatewaydb.PermissionActionModify, true
	case OperationDeleteInferencePool:
		return gatewaydb.PermissionResourceInferencePool, gatewaydb.PermissionActionDelete, true
	case OperationListAgents, OperationWatchAgents:
		return gatewaydb.PermissionResourceAgent, gatewaydb.PermissionActionUseShared, true
	case OperationCreateAgent:
		return gatewaydb.PermissionResourceAgent, gatewaydb.PermissionActionAuthor, true
	case OperationUpdateAgent, OperationDeleteAgent:
		return gatewaydb.PermissionResourceAgent, gatewaydb.PermissionActionUseShared, true
	case OperationShareAuthoredAgent:
		return gatewaydb.PermissionResourceAgent, gatewaydb.PermissionActionShareAuthored, true
	case OperationShareNonAuthoredAgent:
		return gatewaydb.PermissionResourceAgent, gatewaydb.PermissionActionShareNonAuthored, true
	case OperationUseSharedAgent:
		return gatewaydb.PermissionResourceAgent, gatewaydb.PermissionActionUseShared, true
	case OperationReadSharedSecret:
		return gatewaydb.PermissionResourceAgent, gatewaydb.PermissionActionReadSharedSecret, true
	case OperationWriteSharedSecret:
		return gatewaydb.PermissionResourceAgent, gatewaydb.PermissionActionWriteSharedSecret, true
	case OperationDeleteSharedSecret:
		return gatewaydb.PermissionResourceAgent, gatewaydb.PermissionActionDeleteSharedSecret, true
	case OperationListAPIKeys:
		return gatewaydb.PermissionResourceApiKey, gatewaydb.PermissionActionRead, true
	case OperationCreateAPIKey:
		return gatewaydb.PermissionResourceApiKey, gatewaydb.PermissionActionCreate, true
	case OperationDeleteAPIKey:
		return gatewaydb.PermissionResourceApiKey, gatewaydb.PermissionActionDelete, true
	case OperationReadObservability:
		return gatewaydb.PermissionResourceObservability, gatewaydb.PermissionActionRead, true
	default:
		return "", "", false
	}
}
