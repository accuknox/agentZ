import { sql } from "drizzle-orm"
import {
  boolean,
  bigint,
  check,
  foreignKey,
  index,
  jsonb,
  pgEnum,
  pgTable,
  pgView,
  primaryKey,
  text,
  timestamp,
  unique,
  uniqueIndex,
  uuid,
} from "drizzle-orm/pg-core"
import type {
  ChatInputRequest,
  DelegationCatalog,
  EventTrailField,
  ResourceReference,
} from "@/lib/gateway/client"
import type { CreateAPIKeyFormValues } from "@/lib/validation/api-key"
import { dayjs } from "@/lib/format"
import {
  oauthClients,
  apikeys,
  members,
  organizationInvitations,
  organizationRoles,
  organizations,
  teams,
  users,
  sessions,
} from "./auth-schema"

export * from "./auth-schema"

export const oauthClientOrigins = pgTable(
  "oauth_client_origins",
  {
    clientId: text("client_id")
      .notNull()
      .references(() => oauthClients.clientId, { onDelete: "cascade" }),
    origin: text("origin").notNull(),
  },
  (table) => [primaryKey({ columns: [table.clientId, table.origin] }), index().on(table.origin)]
)

export const organizationDelegation = pgTable("organization_delegation", {
  organizationId: text("organization_id")
    .primaryKey()
    .references(() => organizations.id, { onDelete: "cascade" }),
  enabled: boolean("enabled").default(false).notNull(),
})

export const delegationGrants = pgTable(
  "delegation_grants",
  {
    id: text("id").primaryKey(),
    clientId: text("client_id")
      .notNull()
      .references(() => oauthClients.clientId, { onDelete: "cascade" }),
    userId: text("user_id")
      .notNull()
      .references(() => users.id, { onDelete: "cascade" }),
    organizationId: text("organization_id").references(() => organizations.id, {
      onDelete: "cascade",
    }),
    scopes: text("scopes").array().notNull(),
    resources: text("resources").array().notNull(),
    selection: jsonb("selection").$type<DelegationCatalog>().notNull(),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
    approvedAt: timestamp("approved_at", { withTimezone: true }),
    revokedAt: timestamp("revoked_at", { withTimezone: true }),
  },
  (table) => [index("delegation_grants_user_client_idx").on(table.userId, table.clientId)]
)

export const delegationTransactions = pgTable(
  "delegation_transactions",
  {
    id: text("id").primaryKey(),
    clientId: text("client_id")
      .notNull()
      .references(() => oauthClients.clientId, { onDelete: "cascade" }),
    userId: text("user_id")
      .notNull()
      .references(() => users.id, { onDelete: "cascade" }),
    sessionId: text("session_id")
      .notNull()
      .references(() => sessions.id, { onDelete: "cascade" }),
    authorizationQuery: text("authorization_query").notNull(),
    grantId: text("grant_id").references(() => delegationGrants.id, { onDelete: "cascade" }),
    scopes: text("scopes").array().notNull(),
    resources: text("resources").array().notNull(),
    expiresAt: timestamp("expires_at", { withTimezone: true }).notNull(),
  },
  (table) => [index("delegation_transactions_user_client_idx").on(table.userId, table.clientId)]
)

export const delegationAPIKeys = pgTable("delegation_api_keys", {
  id: text("id").primaryKey(),
  grantId: text("grant_id")
    .notNull()
    .unique()
    .references(() => delegationGrants.id, { onDelete: "cascade" }),
  hash: text("hash").notNull().unique(),
  start: text("start").notNull(),
  createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  expiresAt: timestamp("expires_at", { withTimezone: true }),
  lastUsedAt: timestamp("last_used_at", { withTimezone: true }),
})

export const delegationMCPSessions = pgTable("delegation_mcp_sessions", {
  id: text("id").primaryKey(),
  grantId: text("grant_id")
    .notNull()
    .references(() => delegationGrants.id, { onDelete: "cascade" }),
  expiresAt: timestamp("expires_at", { withTimezone: true }).notNull(),
})

export const themePreference = pgEnum("theme_preference", ["system", "light", "dark"])
export const workspaceType = pgEnum("workspace_type", ["general", "coding"])
export const workspaceState = pgEnum("workspace_state", [
  "provisioning",
  "ready",
  "failed",
  "deleting",
])
export const systemRole = pgEnum("system_role", ["superadmin", "workspace_admin"])
export const permissionResource = pgEnum("permission_resource", [
  "mcp_connection",
  "skill",
  "sandbox",
  "inference_provider",
  "inference_pool",
  "agent",
  "api_key",
  "observability",
  "guardrail_connection",
  "guardrail_policy",
  "guardrail_event",
])
export const permissionAction = pgEnum("permission_action", [
  "read",
  "create",
  "modify",
  "delete",
  "delegate",
  "author",
  "share_authored",
  "share_non_authored",
  "use_shared",
  "read_shared_secret",
  "write_shared_secret",
  "delete_shared_secret",
])
export const agentShareCapability = pgEnum("agent_share_capability", [
  "share_non_authored",
  "use_shared",
  "read_shared_secret",
  "write_shared_secret",
  "delete_shared_secret",
])
export const apiKeyTargetType = pgEnum("api_key_target_type", ["agent", "workflow"])
export const eventTrailActor = pgEnum("event_trail_actor", ["user", "api_key", "system"])
export const eventTrailResult = pgEnum("event_trail_result", ["succeeded", "denied", "failed"])
export const eventTrailTarget = pgEnum("event_trail_target", [
  "organization",
  "organization_membership",
  "team",
  "mcp_connection",
  "inference_provider",
  "inference_pool",
  "role",
  "sandbox",
  "skill",
  "agent",
  "api_key",
  "workspace_access",
  "workspace",
  "guardrail_connection",
  "guardrail_policy",
  "guardrail_settings",
  "external_access_guardrails",
  "workflow",
  "cluster",
])
export const destructiveOperation = pgEnum("destructive_operation", [
  "membership_disable",
  "membership_remove",
  "team_delete",
  "role_reduce",
  "access_revoke",
  "workspace_delete",
])
export const destructiveTarget = pgEnum("destructive_target", [
  "organization_membership",
  "team",
  "role",
  "workspace_access",
  "workspace",
])
export const userPreferences = pgTable("user_preferences", {
  userId: text("user_id")
    .primaryKey()
    .references(() => users.id, { onDelete: "cascade" }),
  theme: themePreference("theme").default("system").notNull(),
  updateSandbox: boolean("update_sandbox").default(false).notNull(),
  showTourButton: boolean("show_tour_button").default(true).notNull(),
  hideAllScrollbars: boolean("hide_left_nav_scrollbar").default(false).notNull(),
  followUpBehavior: text("follow_up_behavior")
    .$type<ChatInputRequest["delivery"]>()
    .default("steer")
    .notNull(),
  showReasoningAndTools: boolean("show_reasoning_and_tools").default(true).notNull(),
  createdAt: timestamp("created_at").defaultNow().notNull(),
  updatedAt: timestamp("updated_at")
    .defaultNow()
    .$onUpdate(() => dayjs().toDate())
    .notNull(),
})

export const workspaces = pgTable(
  "workspaces",
  {
    id: text("id").primaryKey(),
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "restrict" }),
    name: text("name").notNull(),
    slug: text("slug").notNull(),
    namespace: text("namespace").notNull().unique(),
    installationId: uuid("installation_id"),
    workerUid: text("worker_uid"),
    creationDigest: text("creation_digest"),
    type: workspaceType("type").default("general").notNull(),
    state: workspaceState("state").default("provisioning").notNull(),
    provisioningAttempt: bigint("provisioning_attempt", { mode: "number" }).default(1).notNull(),
    /** Orders selections sent to a customer cluster, so a delayed one cannot win. */
    inheritanceRevision: bigint("inheritance_revision", { mode: "number" }).default(1).notNull(),
    failureReason: text("failure_reason"),
    deletedAt: timestamp("deleted_at", { withTimezone: true }),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
    updatedAt: timestamp("updated_at", { withTimezone: true })
      .defaultNow()
      .$onUpdate(() => dayjs().toDate())
      .notNull(),
  },
  (table) => [
    foreignKey({
      name: "workspaces_installation_organization_fk",
      columns: [table.installationId, table.organizationId],
      foreignColumns: [installations.id, installations.organizationId],
    }).onDelete("restrict"),
    check(
      "workspaces_placement_ck",
      sql`(${table.installationId} IS NULL AND ${table.workerUid} IS NULL) OR (${table.installationId} IS NOT NULL AND ${table.type} = 'general')`
    ),
    uniqueIndex("workspaces_organization_slug_uidx").on(table.organizationId, table.slug),
    unique("workspaces_id_organization_uidx").on(table.id, table.organizationId),
    index("workspaces_organization_state_idx").on(table.organizationId, table.state),
    check("workspaces_provisioning_attempt_ck", sql`${table.provisioningAttempt} >= 1`),
    check(
      "workspaces_state_failure_reason_ck",
      sql`(${table.state} = 'failed' AND NULLIF(BTRIM(${table.failureReason}), '') IS NOT NULL) OR
        (${table.state} <> 'failed' AND ${table.failureReason} IS NULL)`
    ),
  ]
)

/** The primary key gives an installation identity to one organization for its lifetime. */
export const installations = pgTable(
  "installations",
  {
    id: uuid("id").primaryKey(),
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "restrict" }),
    name: text("name").notNull(),
    /** The gateway records the physical cluster on first join. Rejoining must match it. */
    clusterUid: uuid("cluster_uid").unique(),
    placementEnabled: boolean("placement_enabled").notNull().default(false),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
    /** Set when the cluster confirms removal. The row stays for history and frees its name. */
    deletedAt: timestamp("deleted_at", { withTimezone: true }),
  },
  (table) => [
    unique("installations_id_organization_uidx").on(table.id, table.organizationId),
    uniqueIndex("installations_organization_name_uidx")
      .on(table.organizationId, sql`lower(${table.name})`)
      .where(sql`${table.deletedAt} IS NULL`),
  ]
)

export const organizationRemovals = pgTable("organization_removals", {
  organizationId: text("organization_id")
    .primaryKey()
    .references(() => organizations.id),
  requestedBy: text("requested_by").notNull(),
  requestedAt: timestamp("requested_at", { withTimezone: true })
    .default(sql`clock_timestamp()`)
    .notNull(),
  evidence: jsonb("evidence").notNull(),
  problem: text("problem").default("").notNull(),
  completedAt: timestamp("completed_at", { withTimezone: true }),
})

export const workspaceRemovals = pgTable("workspace_removals", {
  workspaceId: text("workspace_id")
    .primaryKey()
    .references(() => workspaces.id),
  installationId: uuid("installation_id"),
  namespace: text("namespace").notNull(),
  uid: text("uid").notNull(),
  evidence: jsonb("evidence").notNull(),
  phase: text("phase").default("requested").notNull(),
  problem: text("problem").default("").notNull(),
})

export const installationRemovals = pgTable(
  "installation_removals",
  {
    installationId: uuid("installation_id")
      .primaryKey()
      .references(() => installations.id),
    requestedBy: text("requested_by").notNull(),
    requestedAt: timestamp("requested_at", { withTimezone: true })
      .default(sql`clock_timestamp()`)
      .notNull(),
    evidence: jsonb("evidence").notNull(),
    problem: text("problem").default("").notNull(),
    abandonedAt: timestamp("abandoned_at", { withTimezone: true }),
    abandonedBy: text("abandoned_by"),
  },
  (table) => [
    check(
      "installation_removals_check",
      sql`(${table.abandonedAt} IS NULL) = (${table.abandonedBy} IS NULL)`
    ),
  ]
)

export const externalAgentKind = pgEnum("external_agent_kind", [
  "claude",
  "codex",
  "github-copilot-cli",
  "github-copilot-desktop",
  "chatgpt-desktop",
  "claude-desktop",
  "microsoft-copilot-studio",
])

export const copilotStudioIntegrations = pgTable(
  "copilot_studio_integrations",
  {
    id: text("id").primaryKey(),
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "restrict" }),
    workspaceId: text("workspace_id").notNull(),
    userId: text("user_id")
      .notNull()
      .references(() => users.id, { onDelete: "restrict" }),
    name: text("name").notNull(),
    tenantId: text("tenant_id").notNull(),
    applicationId: text("application_id").notNull(),
    environmentId: text("environment_id").notNull(),
    enabled: boolean("enabled").default(false).notNull(),
    failureMode: text("failure_mode").default("closed").notNull(),
    policies: jsonb("policies").$type<ResourceReference[]>().default([]).notNull(),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
    validatedAt: timestamp("validated_at", { withTimezone: true }),
    lastSeenAt: timestamp("last_seen_at", { withTimezone: true }),
    runtimeError: text("runtime_error").default("").notNull(),
  },
  (table) => [
    unique().on(table.tenantId, table.applicationId, table.environmentId),
    index("copilot_studio_integrations_workspace_idx").on(
      table.organizationId,
      table.workspaceId,
      table.id
    ),
    foreignKey({
      columns: [table.workspaceId, table.organizationId],
      foreignColumns: [workspaces.id, workspaces.organizationId],
    }).onDelete("restrict"),
    check("copilot_studio_failure_mode", sql`${table.failureMode} in ('open', 'closed')`),
  ]
)

export const externalAgents = pgTable(
  "external_agents",
  {
    clientId: text("client_id")
      .primaryKey()
      .references(() => oauthClients.clientId, { onDelete: "cascade" }),
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "restrict" }),
    workspaceId: text("workspace_id").notNull(),
    userId: text("user_id")
      .notNull()
      .references(() => users.id, { onDelete: "restrict" }),
    kind: externalAgentKind("kind").notNull(),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    index("external_agents_workspace_idx").on(table.organizationId, table.workspaceId),
    foreignKey({
      columns: [table.workspaceId, table.organizationId],
      foreignColumns: [workspaces.id, workspaces.organizationId],
      name: "external_agents_workspace_organization_fk",
    }).onDelete("restrict"),
  ]
)

export const copilotStudioAgents = pgTable(
  "copilot_studio_agents",
  {
    integrationId: text("integration_id")
      .notNull()
      .references(() => copilotStudioIntegrations.id, { onDelete: "cascade" }),
    agentId: text("agent_id").notNull(),
    clientId: text("client_id")
      .notNull()
      .references(() => externalAgents.clientId, { onDelete: "cascade" }),
    lastSeenAt: timestamp("last_seen_at", { withTimezone: true }),
  },
  (table) => [
    primaryKey({ columns: [table.integrationId, table.agentId] }),
    unique().on(table.clientId),
  ]
)

export const guardrailClientAccess = pgTable(
  "guardrail_client_access",
  {
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "cascade" }),
    workspaceId: text("workspace_id").notNull(),
    clientId: text("client_id")
      .notNull()
      .references(() => oauthClients.clientId, { onDelete: "cascade" }),
    policies: jsonb("policies").$type<ResourceReference[]>().default([]).notNull(),
    updatedAt: timestamp("updated_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    primaryKey({ columns: [table.organizationId, table.workspaceId, table.clientId] }),
    foreignKey({
      columns: [table.workspaceId, table.organizationId],
      foreignColumns: [workspaces.id, workspaces.organizationId],
      name: "guardrail_client_access_workspace_organization_fk",
    }).onDelete("cascade"),
  ]
)

export const applicationGuardrails = pgTable(
  "application_guardrails",
  {
    clientId: text("client_id")
      .notNull()
      .references(() => oauthClients.clientId, { onDelete: "cascade" }),
    installationId: uuid("installation_id").references(() => installations.id, {
      onDelete: "restrict",
    }),
    policies: jsonb("policies").$type<ResourceReference[]>().default([]).notNull(),
    updatedAt: timestamp("updated_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    unique("application_guardrails_target")
      .on(table.clientId, table.installationId)
      .nullsNotDistinct(),
  ]
)

// Projects are personal records. Agent authorization never grants project ownership.
export const codingProjects = pgTable(
  "coding_projects",
  {
    id: text("id").primaryKey(),
    workspaceId: text("workspace_id")
      .notNull()
      .references(() => workspaces.id, { onDelete: "restrict" }),
    ownerId: text("owner_id")
      .notNull()
      .references(() => users.id, { onDelete: "restrict" }),
    name: text("name").notNull(),
    repositoryId: bigint("repository_id", { mode: "number" }).notNull(),
    repository: text("repository").notNull(),
    lastAgentName: text("last_agent_name"),
    deleting: boolean("deleting").default(false).notNull(),
    defaultBranch: text("default_branch").notNull(),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    unique("coding_projects_workspace_id_uidx").on(table.workspaceId, table.id),
    index("coding_projects_owner_idx").on(table.workspaceId, table.ownerId),
  ]
)

export const codingWorktrees = pgTable(
  "coding_worktrees",
  {
    id: text("id").primaryKey(),
    workspaceId: text("workspace_id").notNull(),
    projectId: text("project_id").notNull(),
    agentName: text("agent_name").notNull(),
    directory: text("directory").notNull(),
    branch: text("branch").notNull(),
    ready: boolean("ready").default(false).notNull(),
    shared: boolean("shared").default(false).notNull(),
    deleting: boolean("deleting").default(false).notNull(),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    foreignKey({
      columns: [table.workspaceId, table.projectId],
      foreignColumns: [codingProjects.workspaceId, codingProjects.id],
    }).onDelete("restrict"),
    unique("coding_worktrees_workspace_agent_id_uidx").on(
      table.workspaceId,
      table.agentName,
      table.id
    ),
    unique("coding_worktrees_directory_uidx").on(
      table.workspaceId,
      table.agentName,
      table.directory
    ),
  ]
)

export const codingThreads = pgTable(
  "coding_threads",
  {
    id: text("id").primaryKey(),
    workspaceId: text("workspace_id").notNull(),
    agentName: text("agent_name").notNull(),
    worktreeId: text("worktree_id").notNull(),
    sessionId: text("session_id"),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    foreignKey({
      columns: [table.workspaceId, table.agentName, table.worktreeId],
      foreignColumns: [codingWorktrees.workspaceId, codingWorktrees.agentName, codingWorktrees.id],
    }).onDelete("restrict"),
    unique("coding_threads_session_uidx").on(table.workspaceId, table.agentName, table.sessionId),
    index("coding_threads_worktree_idx").on(table.worktreeId),
  ]
)

// These credentials are exclusively for authenticated human UI requests.
export const githubConnections = pgTable("github_connections", {
  userId: text("user_id")
    .primaryKey()
    .references(() => users.id, { onDelete: "cascade" }),
  githubUserId: bigint("github_user_id", { mode: "number" }).notNull(),
  login: text("login").notNull(),
  accessToken: text("access_token").notNull(),
  refreshToken: text("refresh_token").notNull(),
  expiresAt: timestamp("expires_at", { withTimezone: true }).notNull(),
  refreshExpiresAt: timestamp("refresh_expires_at", { withTimezone: true }).notNull(),
  createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
})

export const githubAuthorizations = pgTable("github_authorizations", {
  state: text("state").primaryKey(),
  userId: text("user_id")
    .notNull()
    .references(() => users.id, { onDelete: "cascade" }),
  sessionId: text("session_id")
    .notNull()
    .references(() => sessions.id, { onDelete: "cascade" }),
  verifier: text("verifier").notNull(),
  expiresAt: timestamp("expires_at", { withTimezone: true }).notNull(),
})

export const workspaceInheritedResources = pgTable(
  "workspace_inherited_resources",
  {
    workspaceId: text("workspace_id").notNull(),
    organizationId: text("organization_id").notNull(),
    resource: permissionResource("resource").notNull(),
    resourceName: text("resource_name").notNull(),
    /** What the workspace asked for, and what its cluster last confirmed. They differ
     * only while a customer cluster applies a change. Either one keeps the resource. */
    selected: boolean("selected").notNull().default(true),
    applied: boolean("applied").notNull().default(true),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    primaryKey({ columns: [table.workspaceId, table.resource, table.resourceName] }),
    foreignKey({
      columns: [table.workspaceId, table.organizationId],
      foreignColumns: [workspaces.id, workspaces.organizationId],
      name: "workspace_inherited_resources_workspace_organization_fk",
    }).onDelete("cascade"),
    index("workspace_inherited_resources_organization_resource_idx").on(
      table.organizationId,
      table.resource,
      table.resourceName
    ),
    check(
      "workspace_inherited_resources_resource_ck",
      sql`${table.resource}::text IN ('skill', 'sandbox', 'mcp_connection', 'inference_provider', 'guardrail_connection', 'guardrail_policy')`
    ),
    check(
      "workspace_inherited_resources_name_ck",
      sql`NULLIF(BTRIM(${table.resourceName}), '') IS NOT NULL`
    ),
  ]
)

export const roleScopes = pgTable(
  "role_scopes",
  {
    roleId: text("role_id")
      .primaryKey()
      .references(() => organizationRoles.id, { onDelete: "restrict" }),
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "cascade" }),
    workspaceId: text("workspace_id"),
    displayName: text("display_name").notNull(),
    systemRole: systemRole("system_role"),
    immutable: boolean("immutable").default(false).notNull(),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
    updatedAt: timestamp("updated_at", { withTimezone: true })
      .defaultNow()
      .$onUpdate(() => dayjs().toDate())
      .notNull(),
  },
  (table) => [
    unique("role_scopes_role_organization_uidx").on(table.roleId, table.organizationId),
    uniqueIndex("role_scopes_organization_name_uidx")
      .on(table.organizationId, sql`lower(btrim(${table.displayName}))`)
      .where(sql`${table.workspaceId} IS NULL`),
    uniqueIndex("role_scopes_workspace_name_uidx")
      .on(table.organizationId, table.workspaceId, sql`lower(btrim(${table.displayName}))`)
      .where(sql`${table.workspaceId} IS NOT NULL`),
    uniqueIndex("role_scopes_organization_system_uidx")
      .on(table.organizationId, table.systemRole)
      .where(sql`${table.systemRole} IS NOT NULL AND ${table.workspaceId} IS NULL`),
    uniqueIndex("role_scopes_workspace_system_uidx")
      .on(table.organizationId, table.workspaceId, table.systemRole)
      .where(sql`${table.systemRole} IS NOT NULL AND ${table.workspaceId} IS NOT NULL`),
    index("role_scopes_organization_idx").on(table.organizationId),
    foreignKey({
      columns: [table.workspaceId, table.organizationId],
      foreignColumns: [workspaces.id, workspaces.organizationId],
      name: "role_scopes_workspace_organization_fk",
    }).onDelete("restrict"),
    check(
      "role_scopes_system_role_ck",
      sql`(${table.systemRole} IS NULL OR ${table.immutable}) AND
        (${table.systemRole} IS DISTINCT FROM 'superadmin' OR ${table.workspaceId} IS NULL) AND
        (${table.systemRole} IS DISTINCT FROM 'workspace_admin' OR ${table.workspaceId} IS NOT NULL)`
    ),
  ]
)

export const permissionGrants = pgTable(
  "permission_grants",
  {
    roleId: text("role_id").notNull(),
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "restrict" }),
    workspaceId: text("workspace_id"),
    resource: permissionResource("resource").notNull(),
    action: permissionAction("action").notNull(),
    locked: boolean("locked").default(false).notNull(),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    unique("permission_grants_scope_uidx")
      .on(table.roleId, table.organizationId, table.workspaceId, table.resource, table.action)
      .nullsNotDistinct(),
    index("permission_grants_scope_idx").on(table.organizationId, table.workspaceId),
    foreignKey({
      columns: [table.roleId, table.organizationId],
      foreignColumns: [roleScopes.roleId, roleScopes.organizationId],
      name: "permission_grants_role_organization_fk",
    }).onDelete("cascade"),
    foreignKey({
      columns: [table.workspaceId, table.organizationId],
      foreignColumns: [workspaces.id, workspaces.organizationId],
      name: "permission_grants_workspace_organization_fk",
    }).onDelete("restrict"),
    check(
      "permission_grants_resource_action_ck",
      sql`(${table.resource} = 'agent' AND ${table.action} IN (
          'author', 'share_authored', 'share_non_authored', 'use_shared',
          'read_shared_secret', 'write_shared_secret', 'delete_shared_secret'
        )) OR (${table.resource} IN ('mcp_connection', 'inference_provider') AND ${table.action}::text = 'delegate' AND ${table.workspaceId} IS NOT NULL)
        OR (${table.resource} <> 'agent' AND ${table.action} IN (
          'read', 'create', 'modify', 'delete'
        ))`
    ),
  ]
)

export const memberRoles = pgTable(
  "member_roles",
  {
    memberId: text("member_id")
      .notNull()
      .references(() => members.id, { onDelete: "cascade" }),
    roleId: text("role_id").notNull(),
    organizationId: text("organization_id").notNull(),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    primaryKey({ columns: [table.memberId, table.roleId] }),
    foreignKey({
      columns: [table.roleId, table.organizationId],
      foreignColumns: [roleScopes.roleId, roleScopes.organizationId],
      name: "member_roles_role_organization_fk",
    }).onDelete("restrict"),
    index("member_roles_role_organization_idx").on(table.roleId, table.organizationId),
  ]
)

export const teamRoles = pgTable(
  "team_roles",
  {
    teamId: text("team_id")
      .notNull()
      .references(() => teams.id, { onDelete: "cascade" }),
    roleId: text("role_id").notNull(),
    organizationId: text("organization_id").notNull(),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    primaryKey({ columns: [table.teamId, table.roleId] }),
    foreignKey({
      columns: [table.roleId, table.organizationId],
      foreignColumns: [roleScopes.roleId, roleScopes.organizationId],
      name: "team_roles_role_organization_fk",
    }).onDelete("restrict"),
    index("team_roles_role_organization_idx").on(table.roleId, table.organizationId),
  ]
)

export const memberRoleAssignments = pgView("member_role_assignments", {
  memberId: text("member_id").notNull(),
  userId: text("user_id").notNull(),
  organizationId: text("organization_id").notNull(),
  roleId: text("role_id").notNull(),
  teamId: text("team_id"),
}).as(sql`
  SELECT
    members.id AS member_id,
    members.user_id,
    member_roles.organization_id,
    member_roles.role_id,
    NULL::text AS team_id
  FROM member_roles
  JOIN members
    ON members.id = member_roles.member_id
    AND members.organization_id = member_roles.organization_id

  UNION ALL

  SELECT
    members.id AS member_id,
    members.user_id,
    team_roles.organization_id,
    team_roles.role_id,
    teams.id AS team_id
  FROM team_roles
  JOIN teams
    ON teams.id = team_roles.team_id
    AND teams.organization_id = team_roles.organization_id
  JOIN team_members
    ON team_members.team_id = teams.id
  JOIN members
    ON members.user_id = team_members.user_id
    AND members.organization_id = teams.organization_id
`)

export const invitationRoles = pgTable(
  "invitation_roles",
  {
    invitationId: text("invitation_id")
      .notNull()
      .references(() => organizationInvitations.id, { onDelete: "cascade" }),
    roleId: text("role_id").notNull(),
    organizationId: text("organization_id").notNull(),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    primaryKey({ columns: [table.invitationId, table.roleId] }),
    foreignKey({
      columns: [table.roleId, table.organizationId],
      foreignColumns: [roleScopes.roleId, roleScopes.organizationId],
      name: "invitation_roles_role_organization_fk",
    }).onDelete("restrict"),
    index("invitation_roles_role_organization_idx").on(table.roleId, table.organizationId),
  ]
)

export const invitationTeams = pgTable(
  "invitation_teams",
  {
    invitationId: text("invitation_id")
      .notNull()
      .references(() => organizationInvitations.id, { onDelete: "cascade" }),
    teamId: text("team_id")
      .notNull()
      .references(() => teams.id, { onDelete: "restrict" }),
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "cascade" }),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [primaryKey({ columns: [table.invitationId, table.teamId] })]
)

export const socialAdmissionPolicies = pgTable("social_admission_policies", {
  organizationId: text("organization_id")
    .primaryKey()
    .references(() => organizations.id, { onDelete: "cascade" }),
  enabled: boolean("enabled").default(false).notNull(),
  googleEnabled: boolean("google_enabled").default(false).notNull(),
  githubEnabled: boolean("github_enabled").default(false).notNull(),
  createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  updatedAt: timestamp("updated_at", { withTimezone: true })
    .defaultNow()
    .$onUpdate(() => dayjs().toDate())
    .notNull(),
})

export const socialAdmissionGoogleDomains = pgTable(
  "social_admission_google_domains",
  {
    organizationId: text("organization_id")
      .notNull()
      .references(() => socialAdmissionPolicies.organizationId, { onDelete: "cascade" }),
    domain: text("domain").notNull(),
  },
  (table) => [primaryKey({ columns: [table.organizationId, table.domain] })]
)

export const socialAdmissionGithubRules = pgTable(
  "social_admission_github_rules",
  {
    id: text("id").primaryKey(),
    organizationId: text("organization_id")
      .notNull()
      .references(() => socialAdmissionPolicies.organizationId, { onDelete: "cascade" }),
    githubOrganization: text("github_organization").notNull(),
    githubTeam: text("github_team"),
  },
  (table) => [
    unique("social_admission_github_rules_rule_uidx")
      .on(table.organizationId, table.githubOrganization, table.githubTeam)
      .nullsNotDistinct(),
  ]
)

export const socialAdmissionDefaultRoles = pgTable(
  "social_admission_default_roles",
  {
    organizationId: text("organization_id")
      .notNull()
      .references(() => socialAdmissionPolicies.organizationId, { onDelete: "cascade" }),
    roleId: text("role_id").notNull(),
  },
  (table) => [
    primaryKey({ columns: [table.organizationId, table.roleId] }),
    foreignKey({
      columns: [table.roleId, table.organizationId],
      foreignColumns: [roleScopes.roleId, roleScopes.organizationId],
      name: "social_default_roles_role_organization_fk",
    }).onDelete("restrict"),
  ]
)

export const socialAdmissionDefaultTeams = pgTable(
  "social_admission_default_teams",
  {
    organizationId: text("organization_id")
      .notNull()
      .references(() => socialAdmissionPolicies.organizationId, { onDelete: "cascade" }),
    teamId: text("team_id")
      .notNull()
      .references(() => teams.id, { onDelete: "restrict" }),
  },
  (table) => [primaryKey({ columns: [table.organizationId, table.teamId] })]
)

export const apiKeyScopes = pgTable(
  "api_key_scopes",
  {
    apiKeyId: text("api_key_id")
      .primaryKey()
      .references(() => apikeys.id, { onDelete: "cascade" }),
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "cascade" }),
    workspaceId: text("workspace_id")
      .notNull()
      .references(() => workspaces.id, { onDelete: "restrict" }),
    creatorUserId: text("creator_user_id")
      .notNull()
      .references(() => users.id, { onDelete: "restrict" }),
    revokedAt: timestamp("revoked_at", { withTimezone: true }),
    revokedReason: text("revoked_reason"),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    index("api_key_scopes_workspace_idx").on(table.organizationId, table.workspaceId),
    index("api_key_scopes_creator_idx").on(table.organizationId, table.creatorUserId),
    index("api_key_scopes_revoked_idx").on(
      table.organizationId,
      table.workspaceId,
      table.revokedAt
    ),
    foreignKey({
      columns: [table.workspaceId, table.organizationId],
      foreignColumns: [workspaces.id, workspaces.organizationId],
      name: "api_key_scopes_workspace_organization_fk",
    }).onDelete("restrict"),
    check(
      "api_key_scopes_revocation_reason_ck",
      sql`(${table.revokedAt} IS NULL AND ${table.revokedReason} IS NULL) OR
        (${table.revokedAt} IS NOT NULL AND NULLIF(BTRIM(${table.revokedReason}), '') IS NOT NULL)`
    ),
  ]
)

export const apiKeyTargets = pgTable(
  "api_key_targets",
  {
    apiKeyId: text("api_key_id")
      .notNull()
      .references(() => apiKeyScopes.apiKeyId, { onDelete: "cascade" }),
    targetType: apiKeyTargetType("target_type").notNull(),
    agentName: text("agent_name").notNull(),
    workflowName: text("workflow_name").default("").notNull(),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    primaryKey({ columns: [table.apiKeyId, table.agentName, table.workflowName] }),
    index("api_key_targets_agent_idx").on(table.agentName),
    check(
      "api_key_targets_type_ck",
      sql`(${table.targetType} = 'agent' AND ${table.workflowName} = '') OR
        (${table.targetType} = 'workflow' AND ${table.workflowName} <> '')`
    ),
  ]
)

export const agentOwners = pgTable(
  "agent_owners",
  {
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "cascade" }),
    workspaceId: text("workspace_id")
      .notNull()
      .references(() => workspaces.id, { onDelete: "restrict" }),
    agentName: text("agent_name").notNull(),
    creatorUserId: text("creator_user_id")
      .notNull()
      .references(() => users.id, { onDelete: "restrict" }),
    ownerUserId: text("owner_user_id")
      .notNull()
      .references(() => users.id, { onDelete: "restrict" }),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
    updatedAt: timestamp("updated_at", { withTimezone: true })
      .defaultNow()
      .$onUpdate(() => dayjs().toDate())
      .notNull(),
  },
  (table) => [
    primaryKey({ columns: [table.workspaceId, table.agentName] }),
    unique("agent_owners_workspace_agent_organization_uidx").on(
      table.workspaceId,
      table.agentName,
      table.organizationId
    ),
    foreignKey({
      columns: [table.workspaceId, table.organizationId],
      foreignColumns: [workspaces.id, workspaces.organizationId],
      name: "agent_owners_workspace_organization_fk",
    }).onDelete("restrict"),
    index("agent_owners_organization_owner_idx").on(table.organizationId, table.ownerUserId),
  ]
)

export const openCodePairings = pgTable(
  "opencode_pairings",
  {
    codeHash: text("code_hash").primaryKey(),
    creatorUserId: text("creator_user_id")
      .notNull()
      .references(() => users.id, { onDelete: "cascade" }),
    organizationId: text("organization_id").notNull(),
    workspaceId: text("workspace_id").notNull(),
    agentName: text("agent_name").notNull(),
    keyName: text("key_name").notNull(),
    expiresInDays: text("expires_in_days")
      .$type<CreateAPIKeyFormValues["expiresInDays"]>()
      .notNull(),
    expiresAt: timestamp("expires_at", { withTimezone: true }).notNull(),
  },
  (table) => [
    index("opencode_pairings_expires_at_idx").on(table.expiresAt),
    foreignKey({
      columns: [table.workspaceId, table.agentName, table.organizationId],
      foreignColumns: [agentOwners.workspaceId, agentOwners.agentName, agentOwners.organizationId],
      name: "opencode_pairings_agent_fk",
    }).onDelete("cascade"),
  ]
)

export const agentShares = pgTable(
  "agent_shares",
  {
    id: text("id").primaryKey(),
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "cascade" }),
    workspaceId: text("workspace_id")
      .notNull()
      .references(() => workspaces.id, { onDelete: "restrict" }),
    agentName: text("agent_name").notNull(),
    targetUserId: text("target_user_id").references(() => users.id, {
      onDelete: "cascade",
    }),
    targetTeamId: text("target_team_id").references(() => teams.id, {
      onDelete: "cascade",
    }),
    createdBy: text("created_by")
      .notNull()
      .references(() => users.id, { onDelete: "restrict" }),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    uniqueIndex("agent_shares_user_uidx")
      .on(table.workspaceId, table.agentName, table.targetUserId)
      .where(sql`${table.targetUserId} IS NOT NULL`),
    uniqueIndex("agent_shares_team_uidx")
      .on(table.workspaceId, table.agentName, table.targetTeamId)
      .where(sql`${table.targetTeamId} IS NOT NULL`),
    index("agent_shares_workspace_agent_idx").on(table.workspaceId, table.agentName),
    index("agent_shares_target_user_idx")
      .on(table.targetUserId, table.organizationId, table.agentName)
      .where(sql`${table.targetUserId} IS NOT NULL`),
    index("agent_shares_target_team_idx")
      .on(table.targetTeamId, table.organizationId, table.agentName)
      .where(sql`${table.targetTeamId} IS NOT NULL`),
    foreignKey({
      columns: [table.workspaceId, table.agentName, table.organizationId],
      foreignColumns: [agentOwners.workspaceId, agentOwners.agentName, agentOwners.organizationId],
      name: "agent_shares_owner_fk",
    }).onDelete("cascade"),
    check(
      "agent_shares_target_ck",
      sql`num_nonnulls(${table.targetUserId}, ${table.targetTeamId}) = 1`
    ),
  ]
)

export const agentShareGrants = pgTable(
  "agent_share_grants",
  {
    shareId: text("share_id")
      .notNull()
      .references(() => agentShares.id, { onDelete: "cascade" }),
    capability: agentShareCapability("capability").notNull(),
  },
  (table) => [primaryKey({ columns: [table.shareId, table.capability] })]
)

type CleanupImpact = {
  api_key_count: number
  owned_agent_count: number
  owned_agents: { agent_name: string; workspace_id: string }[]
  revokes_authorization_first: true
}

export type CleanupRequestPayload = CleanupImpact &
  (
    | {
        operation: "membership_disable" | "membership_remove"
        member_id: string
        user_id: string
      }
    | { operation: "team_delete"; team_id: string }
    | { operation: "role_reduce"; role_id: string }
    | { operation: "access_revoke"; workspace_id: string }
    | { operation: "workspace_delete"; workspace_id: string; actor_id: string }
  )

export const cleanupRequests = pgTable(
  "cleanup_requests",
  {
    id: text("id").primaryKey(),
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "restrict" }),
    workspaceId: text("workspace_id"),
    operation: destructiveOperation("operation").notNull(),
    targetType: destructiveTarget("target_type").notNull(),
    targetId: text("target_id").notNull(),
    payload: jsonb("payload").$type<CleanupRequestPayload>().notNull(),
    jobId: bigint("job_id", { mode: "bigint" }).unique(),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
    completedAt: timestamp("completed_at", { withTimezone: true }),
  },
  (table) => [
    foreignKey({
      columns: [table.workspaceId, table.organizationId],
      foreignColumns: [workspaces.id, workspaces.organizationId],
      name: "cleanup_requests_workspace_organization_fk",
    }).onDelete("restrict"),
    check(
      "cleanup_requests_job_ck",
      sql`${table.jobId} IS NOT NULL OR ${table.completedAt} IS NOT NULL`
    ),
    check(
      "cleanup_requests_operation_target_ck",
      sql`(${table.operation} IN ('membership_disable', 'membership_remove') AND
          ${table.targetType} = 'organization_membership') OR
        (${table.operation} = 'team_delete' AND ${table.targetType} = 'team') OR
        (${table.operation} = 'role_reduce' AND ${table.targetType} = 'role') OR
        (${table.operation} = 'access_revoke' AND ${table.targetType} = 'workspace_access') OR
        (${table.operation} = 'workspace_delete' AND ${table.targetType} = 'workspace')`
    ),
  ]
)

export const eventTrailEvents = pgTable(
  "event_trail_events",
  {
    id: text("id").primaryKey(),
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "restrict" }),
    workspaceId: text("workspace_id"),
    actorType: eventTrailActor("actor_type").notNull(),
    actorId: text("actor_id"),
    targetType: eventTrailTarget("target_type").notNull(),
    targetId: text("target_id").notNull(),
    category: text("category").notNull(),
    action: text("action").notNull(),
    result: eventTrailResult("result").notNull(),
    before: jsonb("before").$type<EventTrailField[]>(),
    after: jsonb("after").$type<EventTrailField[]>(),
    createdAt: timestamp("created_at", { withTimezone: true }).defaultNow().notNull(),
  },
  (table) => [
    index("event_trail_events_organization_created_idx").on(
      table.organizationId,
      table.createdAt,
      table.id
    ),
    index("event_trail_events_workspace_created_idx").on(table.workspaceId, table.createdAt),
    index("event_trail_events_organization_actor_created_idx").on(
      table.organizationId,
      table.actorId,
      table.createdAt,
      table.id
    ),
    index("event_trail_events_created_idx").on(table.createdAt),
    check(
      "event_trail_events_actor_ck",
      sql`(${table.actorType} = 'system' AND ${table.actorId} IS NULL) OR
        (${table.actorType} <> 'system' AND ${table.actorId} IS NOT NULL)`
    ),
    check(
      "event_trail_events_workspace_target_ck",
      sql`${table.targetType} <> 'workspace' OR
        (${table.workspaceId} IS NOT NULL AND ${table.targetId} = ${table.workspaceId})`
    ),
  ]
)

export const lastAccessibleContexts = pgTable(
  "last_accessible_contexts",
  {
    userId: text("user_id")
      .notNull()
      .references(() => users.id, { onDelete: "cascade" }),
    organizationId: text("organization_id")
      .notNull()
      .references(() => organizations.id, { onDelete: "cascade" }),
    workspaceId: text("workspace_id"),
    route: text("route").notNull(),
    /** The cluster last chosen in organization resource views. Null means Hosted. */
    installationId: uuid("installation_id").references(() => installations.id, {
      onDelete: "set null",
    }),
    updatedAt: timestamp("updated_at", { withTimezone: true })
      .defaultNow()
      .$onUpdate(() => dayjs().toDate())
      .notNull(),
  },
  (table) => [
    primaryKey({ columns: [table.userId, table.organizationId] }),
    foreignKey({
      columns: [table.workspaceId, table.organizationId],
      foreignColumns: [workspaces.id, workspaces.organizationId],
      name: "last_accessible_contexts_workspace_organization_fk",
    }).onDelete("restrict"),
  ]
)
