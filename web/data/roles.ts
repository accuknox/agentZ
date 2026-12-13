import "server-only"
import { assignmentMember, assignmentRole, exactPattern } from "./role-queries"
import { organizationActor } from "./organizations"
import { desc, exists, ilike, and, asc, eq, gt, inArray, isNull, ne, or } from "drizzle-orm"

import { createHash, randomUUID } from "node:crypto"
import type { UrlObject } from "node:url"
import { cache } from "react"

import { cacheLife, cacheTag } from "next/cache"
import { z } from "zod"
import { getDB, schema } from "@/db"
import {
  assertActiveSuperadmin,
  isActiveSuperadmin,
  preserveActiveSuperadmin,
} from "@/data/organizations"
import {
  analyzeRoleReductionEffects,
  findUnassignedActiveMembers,
  type AffectedAPIKey,
  type CascadingAgent,
  type WorkspaceAccessLoss,
} from "@/data/operations"
import { decodePageToken, encodePageToken } from "@/data/page-token"
import { projectMemberRoleTransports } from "@/lib/auth"
import { dayjs } from "@/lib/format"

const rolePageCursor = z.object({ id: z.string().min(1), name: z.string().min(1) })

export type RoleResource = typeof schema.permissionGrants.$inferSelect.resource
export type RoleAction = typeof schema.permissionGrants.$inferSelect.action
type EventTrailResult = typeof schema.eventTrailEvents.$inferInsert.result

export type RoleGrantInput = {
  workspaceId: string | null
  resource: RoleResource
  action: RoleAction
}

type RoleGrant = RoleGrantInput & { locked: boolean }

type RoleResourceDefinition = {
  resource: RoleResource
  label: string
  organisation: boolean
  workspace: boolean
  actions: RoleAction[]
}

const roleResourceCatalog: RoleResourceDefinition[] = [
  {
    resource: "guardrail_connection",
    label: "Guardrail providers",
    organisation: true,
    workspace: true,
    actions: ["read", "create", "modify", "delete"],
  },
  {
    resource: "guardrail_policy",
    label: "Guardrail policies",
    organisation: true,
    workspace: true,
    actions: ["read", "create", "modify", "delete"],
  },
  {
    resource: "guardrail_event",
    label: "Guardrail events",
    organisation: true,
    workspace: true,
    actions: ["read"],
  },
  {
    resource: "skill",
    label: "Skills",
    organisation: true,
    workspace: true,
    actions: ["read", "create", "modify", "delete"],
  },
  {
    resource: "sandbox",
    label: "Sandboxes",
    organisation: true,
    workspace: true,
    actions: ["read", "create", "modify", "delete"],
  },
  {
    resource: "mcp_connection",
    label: "MCP connections",
    organisation: true,
    workspace: true,
    actions: ["read", "create", "modify", "delete", "delegate"],
  },
  {
    resource: "inference_provider",
    label: "Inference providers",
    organisation: true,
    workspace: true,
    actions: ["read", "create", "modify", "delete", "delegate"],
  },
  {
    resource: "inference_pool",
    label: "Inference pools",
    organisation: false,
    workspace: true,
    actions: ["read", "create", "modify", "delete"],
  },
  {
    resource: "observability",
    label: "Lens",
    organisation: false,
    workspace: true,
    actions: ["read"],
  },
]

const agentCapabilityCatalog: { action: RoleAction; label: string }[] = [
  { action: "author", label: "Author" },
  { action: "share_authored", label: "Share Authored" },
  { action: "share_non_authored", label: "Share Non-Authored" },
  { action: "use_shared", label: "Use Shared" },
  { action: "read_shared_secret", label: "Read Shared Secret" },
  { action: "write_shared_secret", label: "Write Shared Secret" },
  { action: "delete_shared_secret", label: "Delete Shared Secret" },
]

type RoleWorkspace = { id: string; name: string }

export type OrganizationRoleSummary = {
  id: string
  name: string
  immutable: boolean
  systemRole: "superadmin" | "workspace_admin" | null
  users: number
  teams: number
  permissionCount: number
  dependencyState: "Built-in bypass" | "Expanded" | "Needs repair"
  updatedAt: string
}

type OrganizationRoleDetail = {
  id: string
  name: string
  immutable: boolean
  systemRole: "superadmin" | "workspace_admin" | null
  grants: RoleGrant[]
  users: number
  teams: number
  updatedAt: string
}

export type RoleEditorData = {
  organization: { id: string; name: string; slug: string }
  workspaces: RoleWorkspace[]
  catalog: {
    resources: RoleResourceDefinition[]
    agentCapabilities: { action: RoleAction; label: string }[]
    organisationDependencies: RoleDependency[]
    workspaceDependencies: RoleDependency[]
  }
  role?: OrganizationRoleDetail
}

export type WorkspaceRoleEditorData = RoleEditorData & {
  workspace: RoleWorkspace & { slug: string }
  superadmin: boolean
}

export type RoleDependency = {
  resource: RoleResource
  action: RoleAction
  requires: { resource: RoleResource; action: RoleAction }[]
}

export type RoleImpact = {
  fingerprint: string
  grants: RoleGrant[]
  items: {
    id: string
    label: string
    detail?: string
    group?: string
    href?: UrlObject
    severity?: "critical" | "warning" | "info"
  }[]
  reduction: boolean
}

type RoleActor = {
  organization: { id: string; name: string; slug: string }
  userId: string
}

function grantKey(grant: RoleGrantInput) {
  return `${grant.workspaceId ?? "organisation"}\u001f${grant.resource}\u001f${grant.action}`
}

function available(resource: RoleResourceDefinition, workspaceId: string | null) {
  return workspaceId ? resource.workspace : resource.organisation
}

function requiredGrants(grant: RoleGrantInput): RoleGrantInput[] {
  const resource = roleResourceCatalog.find((candidate) => candidate.resource === grant.resource)
  const requirements: RoleGrantInput[] = []
  if (grant.action === "delegate") {
    requirements.push({ ...grant, action: "read" })
  } else if (resource) {
    const index = resource.actions.indexOf(grant.action)
    if (index > 0) {
      for (const action of resource.actions.slice(0, index)) {
        requirements.push({ ...grant, action })
      }
    }
  }

  const add = (resourceName: RoleResource, action: RoleAction) => {
    const definition = roleResourceCatalog.find((candidate) => candidate.resource === resourceName)
    if (definition && available(definition, grant.workspaceId)) {
      requirements.push({
        workspaceId: grant.workspaceId,
        resource: resourceName,
        action,
      })
    }
  }

  if (grant.resource === "agent") {
    if (grant.action === "author") {
      add("sandbox", "read")
      add("skill", "read")
    }
    if (grant.action === "share_non_authored") {
      requirements.push({ ...grant, action: "use_shared" })
    }
    if (grant.action === "read_shared_secret") {
      requirements.push({ ...grant, action: "use_shared" })
    }
    if (grant.action === "write_shared_secret") {
      requirements.push({ ...grant, action: "read_shared_secret" })
    }
    if (grant.action === "delete_shared_secret") {
      requirements.push({ ...grant, action: "write_shared_secret" })
    }
  }

  if (grant.resource === "sandbox" && ["create", "modify"].includes(grant.action)) {
    add("guardrail_policy", "read")
    add("mcp_connection", "read")
    add("skill", "read")
    add("inference_provider", "read")
    add("inference_pool", "read")
  }
  if (grant.resource === "guardrail_policy" && ["create", "modify"].includes(grant.action))
    add("guardrail_connection", "read")
  if (grant.resource === "inference_pool" && ["create", "modify"].includes(grant.action)) {
    add("inference_provider", "read")
  }

  return requirements
}

function expandPermissionGrants(inputs: RoleGrantInput[]): RoleGrant[] {
  const direct = new Map(inputs.map((grant) => [grantKey(grant), grant]))
  const expanded = new Map(direct)
  const implied = new Set<string>()
  const pending = [...direct.values()]

  for (const grant of pending) {
    for (const requirement of requiredGrants(grant)) {
      const key = grantKey(requirement)
      implied.add(key)
      if (!expanded.has(key)) {
        expanded.set(key, requirement)
        pending.push(requirement)
      }
    }
  }

  return [...expanded.entries()]
    .map(([key, grant]) => ({ ...grant, locked: implied.has(key) }))
    .sort((left, right) => grantKey(left).localeCompare(grantKey(right)))
}

function editorCatalog() {
  const dependencies = (workspaceId: string | null) => {
    const grants = [
      ...roleResourceCatalog
        .filter((resource) => available(resource, workspaceId))
        .flatMap((resource) =>
          resource.actions
            .filter((action) => workspaceId !== null || action !== "delegate")
            .map((action) => ({ workspaceId, resource: resource.resource, action }))
        ),
      ...(workspaceId
        ? agentCapabilityCatalog.map(({ action }) => ({
            workspaceId,
            resource: "agent" as const,
            action,
          }))
        : []),
    ]

    return grants.map((grant) => ({
      resource: grant.resource,
      action: grant.action,
      requires: requiredGrants(grant).map(({ resource, action }) => ({ resource, action })),
    }))
  }

  return {
    resources: roleResourceCatalog,
    agentCapabilities: agentCapabilityCatalog,
    organisationDependencies: dependencies(null),
    workspaceDependencies: dependencies("workspace"),
  }
}

function roleEventTrail(
  actor: RoleActor,
  action: string,
  targetId: string,
  result: EventTrailResult,
  workspaceId?: string
) {
  return {
    actorId: actor.userId,
    actorType: "user" as const,
    action,
    category: "role",
    id: `event-trail-${randomUUID()}`,
    organizationId: actor.organization.id,
    result,
    targetId,
    targetType: "role" as const,
    workspaceId,
  }
}

async function validateGrantScopes(organizationId: string, grants: RoleGrantInput[]) {
  const workspaceIds = [
    ...new Set(grants.flatMap(({ workspaceId }) => (workspaceId === null ? [] : [workspaceId]))),
  ]
  const workspaces = workspaceIds.length
    ? await getDB()
        .select({ id: schema.workspaces.id })
        .from(schema.workspaces)
        .where(
          and(
            eq(schema.workspaces.organizationId, organizationId),
            inArray(schema.workspaces.id, workspaceIds),
            isNull(schema.workspaces.deletedAt)
          )
        )
    : []
  if (workspaces.length !== workspaceIds.length) {
    return false
  }

  return grants.every((grant) => {
    if (grant.action === "delegate" && grant.workspaceId === null) return false
    if (grant.resource === "agent") {
      return (
        Boolean(grant.workspaceId) &&
        agentCapabilityCatalog.some(({ action }) => action === grant.action)
      )
    }
    const resource = roleResourceCatalog.find((candidate) => candidate.resource === grant.resource)
    return Boolean(
      resource && available(resource, grant.workspaceId) && resource.actions.includes(grant.action)
    )
  })
}

export async function listOrganizationRoles(orgSlug: string, pageToken?: string) {
  const scope = await resolveRoleManagement(orgSlug)
  if (!scope) return
  return readOrganizationRoles(scope, pageToken)
}
async function readOrganizationRoles(scope: RoleManagement, pageToken?: string) {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(
    `organization:${scope.actor.organization.id}:roles`,
    `organization:${scope.actor.organization.id}:user:${scope.actor.userId}:roles`
  )
  return {
    organization: scope.actor.organization,
    workspace: undefined,
    ...(await listRoles(scope, pageToken)),
  }
}

export const getRoleEditorData = cache(
  async (orgSlug: string, roleId?: string): Promise<RoleEditorData | undefined> => {
    const scope = await resolveRoleManagement(orgSlug)
    if (!scope) return
    return loadRoleEditor(scope, roleId)
  }
)

export type RoleLocation = { orgSlug: string; workspaceSlug?: string }
export async function previewScopedRole(
  { orgSlug, workspaceSlug }: RoleLocation,
  roleId: string,
  name: string,
  inputs: RoleGrantInput[],
  updatedAt: string
) {
  const scope = await resolveRoleManagement(orgSlug, workspaceSlug)
  return scope
    ? previewRole(scope, roleId, name, inputs, updatedAt)
    : { error: "forbidden" as const }
}
async function deniedRole(
  { orgSlug, workspaceSlug }: RoleLocation,
  roleId: string,
  operation: string
) {
  const actor: (RoleActor & { workspace?: RoleWorkspace }) | undefined =
    workspaceSlug === undefined
      ? await organizationActor(orgSlug, false)
      : await workspaceActor(orgSlug, workspaceSlug)
  if (actor) {
    const workspaceId = actor.workspace?.id
    await getDB()
      .insert(schema.eventTrailEvents)
      .values(
        roleEventTrail(
          actor,
          (workspaceId ? "workspace_role." : "role.") + operation,
          roleId,
          "denied",
          workspaceId
        )
      )
  }
  return { error: "forbidden" as const }
}
export async function saveScopedRole(
  location: RoleLocation,
  roleId: string | undefined,
  input: Parameters<typeof saveRole>[2]
) {
  const scope = await resolveRoleManagement(location.orgSlug, location.workspaceSlug)
  return scope
    ? saveRole(scope, roleId, input)
    : deniedRole(location, roleId ?? "new", roleId ? "update" : "create")
}
export async function assignScopedRoleUsers(
  location: RoleLocation,
  roleId: string,
  memberIds: string[]
) {
  const scope = await resolveRoleManagement(location.orgSlug, location.workspaceSlug)
  return scope ? assignRoleUsers(scope, roleId, memberIds) : deniedRole(location, roleId, "assign")
}
export async function deleteScopedRole(location: RoleLocation, roleId: string) {
  const scope = await resolveRoleManagement(location.orgSlug, location.workspaceSlug)
  return scope ? removeRole(scope, roleId) : deniedRole(location, roleId, "delete")
}
export async function getOrganizationRoleUsers(orgSlug: string, roleId: string) {
  const scope = await resolveRoleManagement(orgSlug)
  if (!scope) return
  return readRoleUsers(scope, roleId)
}

async function workspaceActor(orgSlug: string, workspaceSlug: string) {
  const actor = await organizationActor(orgSlug, false)
  if (!actor) return
  const { workspaces } = schema
  const [workspace] = await getDB()
    .select({ id: workspaces.id, name: workspaces.name, slug: workspaces.slug })
    .from(workspaces)
    .where(
      and(
        eq(workspaces.organizationId, actor.organization.id),
        eq(workspaces.slug, workspaceSlug),
        isNull(workspaces.deletedAt)
      )
    )
    .limit(1)
  if (!workspace) {
    return
  }

  return { ...actor, workspace }
}

function validWorkspaceGrants(workspaceId: string, grants: RoleGrantInput[]) {
  return grants.every((grant) => {
    if (grant.workspaceId !== workspaceId) {
      return false
    }
    if (grant.resource === "agent") {
      return agentCapabilityCatalog.some(({ action }) => action === grant.action)
    }
    const resource = roleResourceCatalog.find((candidate) => candidate.resource === grant.resource)
    return Boolean(resource?.workspace && resource.actions.includes(grant.action))
  })
}

type RoleManagement = {
  actor: RoleActor
  superadmin: boolean
  workspace: (RoleWorkspace & { slug: string }) | null
}

const resolveRoleManagement = cache(async (orgSlug: string, workspaceSlug?: string) => {
  if (workspaceSlug !== undefined) {
    const actor = await workspaceActor(orgSlug, workspaceSlug)
    if (!actor) return
    const [authority] = await roleAuthority(getDB(), actor, actor.workspace)
    if (!authority) return
    return {
      actor: { organization: actor.organization, userId: actor.userId },
      superadmin: authority.systemRole === "superadmin",
      workspace: actor.workspace,
    }
  }
  const actor = await organizationActor(orgSlug)
  if (!actor) {
    return
  }
  const superadmin = await isActiveSuperadmin(getDB(), actor.organization.id, actor.userId)
  if (!superadmin) {
    return
  }
  return {
    actor: { organization: actor.organization, userId: actor.userId },
    superadmin: true,
    workspace: null,
  }
})

function roleScope(scope: RoleManagement) {
  return and(
    eq(schema.roleScopes.organizationId, scope.actor.organization.id),
    scope.workspace
      ? eq(schema.roleScopes.workspaceId, scope.workspace.id)
      : isNull(schema.roleScopes.workspaceId)
  )
}

function roleAuthority(
  db: Pick<ReturnType<typeof getDB>, "select">,
  actor: RoleActor,
  workspace: RoleManagement["workspace"]
) {
  const { members, roleScopes, memberRoleAssignments } = schema
  return db
    .select({ systemRole: roleScopes.systemRole })
    .from(memberRoleAssignments)
    .innerJoin(members, assignmentMember)
    .innerJoin(roleScopes, assignmentRole)
    .where(
      and(
        eq(members.organizationId, actor.organization.id),
        eq(members.userId, actor.userId),
        isNull(members.disabledAt),
        eq(roleScopes.immutable, true),
        or(
          and(eq(roleScopes.systemRole, "superadmin"), isNull(roleScopes.workspaceId)),
          workspace
            ? and(
                eq(roleScopes.systemRole, "workspace_admin"),
                eq(roleScopes.workspaceId, workspace.id)
              )
            : undefined
        )
      )
    )
    .orderBy(desc(eq(roleScopes.systemRole, "superadmin")))
    .limit(1)
}
function grantScope(scope: RoleManagement) {
  return and(
    eq(schema.permissionGrants.organizationId, scope.actor.organization.id),
    scope.workspace ? eq(schema.permissionGrants.workspaceId, scope.workspace.id) : undefined
  )
}

function roleAssignments(db: Pick<ReturnType<typeof getDB>, "$count">) {
  const { memberRoles, teamRoles, roleScopes } = schema
  return {
    users: db.$count(
      memberRoles,
      and(
        eq(memberRoles.organizationId, roleScopes.organizationId),
        eq(memberRoles.roleId, roleScopes.roleId)
      )
    ),
    teams: db.$count(
      teamRoles,
      and(
        eq(teamRoles.organizationId, roleScopes.organizationId),
        eq(teamRoles.roleId, roleScopes.roleId)
      )
    ),
  }
}
function roleSummary() {
  const { roleId: id, immutable, displayName: name, systemRole, updatedAt } = schema.roleScopes
  return { id, immutable, name, systemRole, updatedAt, ...roleAssignments(getDB()) }
}
async function listRoles(scope: RoleManagement, pageToken?: string) {
  const cursor = decodePageToken(rolePageCursor, pageToken)
  const rows = await getDB()
    .select(roleSummary())
    .from(schema.roleScopes)
    .where(
      and(
        roleScope(scope),
        cursor
          ? or(
              gt(schema.roleScopes.displayName, cursor.name),
              and(
                eq(schema.roleScopes.displayName, cursor.name),
                gt(schema.roleScopes.roleId, cursor.id)
              )
            )
          : undefined
      )
    )
    .orderBy(asc(schema.roleScopes.displayName), asc(schema.roleScopes.roleId))
    .limit(51)
  const hasNextPage = rows.length > 50
  const page = hasNextPage ? rows.slice(0, 50) : rows
  const stored = page.length
    ? await getDB()
        .select()
        .from(schema.permissionGrants)
        .where(
          and(
            grantScope(scope),
            ne(schema.permissionGrants.resource, "api_key"),
            inArray(
              schema.permissionGrants.roleId,
              page.map(({ id }) => id)
            )
          )
        )
    : []

  const byRole = Map.groupBy(stored, (row) => row.roleId)
  const roles = page.map((row): OrganizationRoleSummary => {
    const roleGrants = byRole.get(row.id) ?? []
    const expected = expandPermissionGrants(roleGrants.filter((grant) => !grant.locked))
    const storedLocks = new Map(roleGrants.map((grant) => [grantKey(grant), grant.locked]))
    const expanded =
      expected.length === roleGrants.length &&
      expected.every((grant) => storedLocks.get(grantKey(grant)) === grant.locked)
    return {
      ...row,
      permissionCount: roleGrants.length,
      dependencyState: row.systemRole ? "Built-in bypass" : expanded ? "Expanded" : "Needs repair",
      updatedAt: dayjs(row.updatedAt).toISOString(),
    }
  })
  const last = page.at(-1)
  return {
    nextPageToken: hasNextPage && last ? encodePageToken({ id: last.id, name: last.name }) : "",
    roles,
  }
}

export const getRoleIdentity = cache(async (orgSlug: string, roleId: string) => {
  const scope = await resolveRoleManagement(orgSlug)
  if (!scope) return
  return readRoleIdentity(scope, roleId)
})
export const getWorkspaceRoleIdentity = cache(
  async (orgSlug: string, workspaceSlug: string, roleId: string) => {
    const scope = await resolveRoleManagement(orgSlug, workspaceSlug)
    if (!scope?.workspace) return
    return {
      ...(await readRoleIdentity(scope, roleId)),
      workspace: scope.workspace,
      superadmin: scope.superadmin,
    }
  }
)
const readRoleRow = cache(
  async (organizationId: string, workspaceId: string | null, roleId: string) => {
    const [role] = await getDB()
      .select(roleSummary())
      .from(schema.roleScopes)
      .where(
        and(
          eq(schema.roleScopes.organizationId, organizationId),
          workspaceId
            ? eq(schema.roleScopes.workspaceId, workspaceId)
            : isNull(schema.roleScopes.workspaceId),
          eq(schema.roleScopes.roleId, roleId)
        )
      )
      .limit(1)
    return role
  }
)

async function readRoleIdentity(scope: RoleManagement, roleId: string) {
  const role = await readRoleRow(scope.actor.organization.id, scope.workspace?.id ?? null, roleId)
  return {
    organization: scope.actor.organization,
    role: role
      ? {
          id: role.id,
          name: role.name,
          immutable: role.immutable,
          updatedAt: dayjs(role.updatedAt).toISOString(),
        }
      : undefined,
  }
}

async function loadRoleEditor(scope: RoleManagement, roleId?: string): Promise<RoleEditorData> {
  const workspaces = scope.workspace
    ? [scope.workspace]
    : await getDB()
        .select({ id: schema.workspaces.id, name: schema.workspaces.name })
        .from(schema.workspaces)
        .where(
          and(
            eq(schema.workspaces.organizationId, scope.actor.organization.id),
            isNull(schema.workspaces.deletedAt)
          )
        )
        .orderBy(asc(schema.workspaces.name), asc(schema.workspaces.id))
  const base = {
    catalog: editorCatalog(),
    organization: scope.actor.organization,
    workspaces,
  }
  if (!roleId) {
    return base
  }

  const role = await readRoleRow(scope.actor.organization.id, scope.workspace?.id ?? null, roleId)
  if (!role) {
    return base
  }

  const grants = await getDB()
    .select({
      workspaceId: schema.permissionGrants.workspaceId,
      resource: schema.permissionGrants.resource,
      action: schema.permissionGrants.action,
      locked: schema.permissionGrants.locked,
    })
    .from(schema.permissionGrants)
    .where(
      and(
        grantScope(scope),
        eq(schema.permissionGrants.roleId, role.id),
        ne(schema.permissionGrants.resource, "api_key")
      )
    )

  return { ...base, role: { ...role, grants, updatedAt: dayjs(role.updatedAt).toISOString() } }
}

async function previewRole(
  scope: RoleManagement,
  roleId: string,
  name: string,
  inputs: RoleGrantInput[],
  updatedAt: string
): Promise<RoleImpact | { error: "invalid" | "not-found" | "stale" }> {
  const valid = scope.workspace
    ? validWorkspaceGrants(scope.workspace.id, inputs)
    : await validateGrantScopes(scope.actor.organization.id, inputs)
  if (!valid) {
    return { error: "invalid" }
  }

  const [role] = await getDB()
    .select({ updatedAt: schema.roleScopes.updatedAt })
    .from(schema.roleScopes)
    .where(
      and(
        roleScope(scope),
        eq(schema.roleScopes.roleId, roleId),
        scope.workspace ? eq(schema.roleScopes.immutable, false) : undefined
      )
    )
    .limit(1)
  if (!role) {
    return { error: "not-found" }
  }
  if (dayjs(role.updatedAt).toISOString() !== updatedAt) {
    return { error: "stale" }
  }

  const existing = await getDB()
    .select({
      workspaceId: schema.permissionGrants.workspaceId,
      resource: schema.permissionGrants.resource,
      action: schema.permissionGrants.action,
    })
    .from(schema.permissionGrants)
    .where(
      and(
        grantScope(scope),
        eq(schema.permissionGrants.roleId, roleId),
        ne(schema.permissionGrants.resource, "api_key")
      )
    )
  const grants = expandPermissionGrants(inputs)
  const next = new Set(grants.map(grantKey))
  const removed = existing.filter((grant) => !next.has(grantKey(grant)))
  const items: RoleImpact["items"] = removed.map((grant) => ({
    id: grantKey(grant),
    label: `${grant.resource.replaceAll("_", " ")} · ${grant.action.replaceAll("_", " ")}`,
    detail: scope.workspace
      ? scope.workspace.name
      : grant.workspaceId
        ? "Workspace grant removed"
        : "Organisation grant removed",
  }))

  if (!scope.workspace && removed.length) {
    const [assignments] = await getDB()
      .select({
        ...roleAssignments(getDB()),
      })
      .from(schema.roleScopes)
      .where(and(roleScope(scope), eq(schema.roleScopes.roleId, roleId)))
      .limit(1)
    if ((assignments?.users ?? 0) || (assignments?.teams ?? 0)) {
      items.unshift({
        id: "assignments",
        label: `${assignments?.users ?? 0} user and ${assignments?.teams ?? 0} team assignments may lose access`,
        detail: "Effective access remains the allow-only union of every other direct Role.",
      })
    }
  }

  const remainingWorkspaces = new Set(
    grants.flatMap(({ workspaceId }) => (workspaceId ? [workspaceId] : []))
  )
  const removedWorkspaceIds = [
    ...new Set(
      removed.flatMap(({ workspaceId }) =>
        workspaceId && !remainingWorkspaces.has(workspaceId) ? [workspaceId] : []
      )
    ),
  ]
  const effects = await analyzeRoleReductionEffects(
    getDB(),
    scope.actor.organization.id,
    roleId,
    removedWorkspaceIds
  )
  items.push(
    ...effects.losses.map((loss) => ({
      detail: `${loss.name} loses their final role-derived access path.`,
      group: "Access loss",
      href: { pathname: `/orgs/${scope.actor.organization.slug}/users/${loss.memberId}/access` },
      id: `workspace-loss:${loss.userId}:${loss.workspaceId}`,
      label: loss.workspace,
      severity: "critical" as const,
    })),
    ...effects.agents.map((agent) => ({
      detail: `${agent.workspace}; transfer ownership before saving to preserve this Agent.`,
      group: "Owned Agents",
      href: {
        pathname: `/orgs/${scope.actor.organization.slug}/workspaces/${agent.workspaceSlug}/agents/${encodeURIComponent(agent.agentName)}/ownership`,
      },
      id: `agent:${agent.workspaceId}:${agent.agentName}`,
      label: agent.agentName,
      severity: "critical" as const,
    })),
    ...effects.keys.map((key) => ({
      detail: `${key.workspace}; access to its creator or selected target is removed.`,
      group: "API keys",
      href: {
        pathname: "/settings/api-keys",
      },
      id: `key:${key.id}`,
      label: key.name,
      severity: "critical" as const,
    }))
  )

  return {
    fingerprint: createHash("sha256")
      .update(
        JSON.stringify({
          roleId,
          updatedAt,
          name,
          grants,
          cascade: {
            agents: effects.agents.map(({ agentName, workspaceId }) => ({
              agentName,
              workspaceId,
            })),
            keys: effects.keys.map(({ id }) => id),
            losses: effects.losses.map(({ userId, workspaceId }) => ({ userId, workspaceId })),
            memberIds: effects.memberIds,
          },
        })
      )
      .digest("hex"),
    grants,
    items,
    reduction: removed.length > 0,
  }
}

async function saveRole(
  scope: RoleManagement,
  roleId: string | undefined,
  input: { name: string; grants: RoleGrantInput[]; updatedAt?: string; previewFingerprint?: string }
) {
  const { actor, workspace } = scope
  const action = `${workspace ? "workspace_role" : "role"}.${roleId ? "update" : "create"}`
  const valid = workspace
    ? validWorkspaceGrants(workspace.id, input.grants)
    : await validateGrantScopes(actor.organization.id, input.grants)
  if (!valid) {
    await getDB()
      .insert(schema.eventTrailEvents)
      .values(roleEventTrail(actor, action, roleId ?? "new", "failed", workspace?.id))
    return { error: "invalid" as const }
  }
  const grants = expandPermissionGrants(input.grants)

  return getDB().transaction(async (tx) => {
    await tx
      .select({ id: schema.organizations.id })
      .from(schema.organizations)
      .where(eq(schema.organizations.id, actor.organization.id))
      .for("update")

    const [authorized] = await roleAuthority(tx, actor, workspace)
    if (!authorized) {
      await tx
        .insert(schema.eventTrailEvents)
        .values(roleEventTrail(actor, action, roleId ?? "new", "denied", workspace?.id))
      return { error: "forbidden" as const }
    }

    if (workspace) {
      const [locked] = await tx
        .select({ id: schema.workspaces.id })
        .from(schema.workspaces)
        .where(
          and(
            eq(schema.workspaces.id, workspace.id),
            eq(schema.workspaces.organizationId, actor.organization.id),
            isNull(schema.workspaces.deletedAt)
          )
        )
        .for("update")
      if (!locked) return { error: "invalid" as const }
    } else {
      const workspaceIds = [
        ...new Set(
          input.grants.flatMap(({ workspaceId }) => (workspaceId === null ? [] : [workspaceId]))
        ),
      ]
      const locked = workspaceIds.length
        ? await tx
            .select({ id: schema.workspaces.id })
            .from(schema.workspaces)
            .where(
              and(
                eq(schema.workspaces.organizationId, actor.organization.id),
                inArray(schema.workspaces.id, workspaceIds),
                isNull(schema.workspaces.deletedAt)
              )
            )
            .for("share")
        : []
      if (locked.length !== workspaceIds.length) return { error: "invalid" as const }
    }

    const [taken] = await tx
      .select({ id: schema.roleScopes.roleId })
      .from(schema.roleScopes)
      .where(
        and(
          roleScope(scope),
          ilike(schema.roleScopes.displayName, exactPattern(input.name)),
          roleId ? ne(schema.roleScopes.roleId, roleId) : undefined
        )
      )
      .limit(1)
    if (taken) return { error: "name-taken" as const }

    let id = roleId
    let before: { name: string; updatedAt: Date } | undefined
    let oldGrants: RoleGrantInput[] = []
    let reduction = false
    let cascade:
      | {
          agents: CascadingAgent[]
          keys: AffectedAPIKey[]
          losses: WorkspaceAccessLoss[]
          memberIds: string[]
        }
      | undefined
    if (id) {
      ;[before] = await tx
        .select({ name: schema.roleScopes.displayName, updatedAt: schema.roleScopes.updatedAt })
        .from(schema.roleScopes)
        .where(
          and(
            roleScope(scope),
            eq(schema.roleScopes.roleId, id),
            eq(schema.roleScopes.immutable, false)
          )
        )
        .for("update")
        .limit(1)
      if (!before) {
        const [immutable] = await tx
          .select({ id: schema.roleScopes.roleId })
          .from(schema.roleScopes)
          .where(and(roleScope(scope), eq(schema.roleScopes.roleId, id)))
          .limit(1)
        if (!immutable) return { error: "not-found" as const }
        await tx.insert(schema.eventTrailEvents).values({
          actorId: actor.userId,
          actorType: "user",
          action,
          category: "role",
          id: `event-trail-${randomUUID()}`,
          organizationId: actor.organization.id,
          result: "denied",
          targetId: id,
          targetType: "role",
          workspaceId: workspace?.id,
        })
        return { error: "immutable" as const }
      }
      if (dayjs(before.updatedAt).toISOString() !== input.updatedAt) {
        return { error: "stale" as const }
      }
      oldGrants = await tx
        .select({
          workspaceId: schema.permissionGrants.workspaceId,
          resource: schema.permissionGrants.resource,
          action: schema.permissionGrants.action,
        })
        .from(schema.permissionGrants)
        .where(and(grantScope(scope), eq(schema.permissionGrants.roleId, id)))
      const next = new Set(grants.map(grantKey))
      reduction = oldGrants.some((grant) => !next.has(grantKey(grant)))
      const remainingWorkspaces = new Set(
        grants.flatMap(({ workspaceId }) => (workspaceId ? [workspaceId] : []))
      )
      const removedWorkspaceIds = [
        ...new Set(
          oldGrants.flatMap(({ workspaceId }) =>
            workspaceId && !remainingWorkspaces.has(workspaceId) ? [workspaceId] : []
          )
        ),
      ]
      cascade = await analyzeRoleReductionEffects(
        tx,
        actor.organization.id,
        id,
        removedWorkspaceIds
      )
      if (cascade.memberIds.length) {
        await tx
          .select({ id: schema.members.id })
          .from(schema.members)
          .where(
            and(
              eq(schema.members.organizationId, actor.organization.id),
              inArray(schema.members.id, cascade.memberIds)
            )
          )
          .for("update")
      }
      if (cascade.agents.length) {
        await tx
          .select({ agentName: schema.agentOwners.agentName })
          .from(schema.agentOwners)
          .where(
            and(
              eq(schema.agentOwners.organizationId, actor.organization.id),
              or(
                ...cascade.agents.map((agent) =>
                  and(
                    eq(schema.agentOwners.workspaceId, agent.workspaceId),
                    eq(schema.agentOwners.agentName, agent.agentName)
                  )
                )
              )
            )
          )
          .for("update")
      }
      cascade = await analyzeRoleReductionEffects(
        tx,
        actor.organization.id,
        id,
        removedWorkspaceIds
      )
      const fingerprint = createHash("sha256")
        .update(
          JSON.stringify({
            roleId: id,
            updatedAt: input.updatedAt,
            name: input.name,
            grants,
            cascade: {
              agents: cascade.agents.map(({ agentName, workspaceId }) => ({
                agentName,
                workspaceId,
              })),
              keys: cascade.keys.map(({ id: keyId }) => keyId),
              losses: cascade.losses.map(({ userId, workspaceId }) => ({ userId, workspaceId })),
              memberIds: cascade.memberIds,
            },
          })
        )
        .digest("hex")
      if (reduction && fingerprint !== input.previewFingerprint) {
        return { error: "preview-required" as const }
      }
      await tx
        .update(schema.roleScopes)
        .set({ displayName: input.name, updatedAt: dayjs().toDate() })
        .where(and(roleScope(scope), eq(schema.roleScopes.roleId, id)))
      await tx
        .delete(schema.permissionGrants)
        .where(
          and(
            eq(schema.permissionGrants.organizationId, actor.organization.id),
            eq(schema.permissionGrants.roleId, id)
          )
        )
    } else {
      id = `role-${randomUUID()}`
      await tx.insert(schema.organizationRoles).values({
        id,
        organizationId: actor.organization.id,
        permission: "{}",
        role: id,
      })
      await tx.insert(schema.roleScopes).values({
        displayName: input.name,
        organizationId: actor.organization.id,
        roleId: id,
        workspaceId: workspace?.id ?? null,
      })
    }

    if (grants.length) {
      await tx
        .insert(schema.permissionGrants)
        .values(
          grants.map((grant) => ({ ...grant, organizationId: actor.organization.id, roleId: id }))
        )
    }
    const now = dayjs().toDate()
    if (cascade?.keys.length) {
      const keyIds = cascade.keys.map(({ id: keyId }) => keyId)
      await tx
        .update(schema.apiKeyScopes)
        .set({ revokedAt: now, revokedReason: `Role ${input.name} reduction removed access.` })
        .where(
          and(
            eq(schema.apiKeyScopes.organizationId, actor.organization.id),
            inArray(schema.apiKeyScopes.apiKeyId, keyIds),
            isNull(schema.apiKeyScopes.revokedAt)
          )
        )
      await tx
        .update(schema.apikeys)
        .set({ enabled: false, updatedAt: now })
        .where(
          and(
            eq(schema.apikeys.referenceId, actor.organization.id),
            inArray(schema.apikeys.id, keyIds)
          )
        )
    }
    if (cascade?.agents.length) {
      await tx
        .delete(schema.agentOwners)
        .where(
          and(
            eq(schema.agentOwners.organizationId, actor.organization.id),
            or(
              ...cascade.agents.map((agent) =>
                and(
                  eq(schema.agentOwners.workspaceId, agent.workspaceId),
                  eq(schema.agentOwners.agentName, agent.agentName)
                )
              )
            )
          )
        )
    }
    const cleanupId = reduction ? `cleanup-${randomUUID()}` : undefined
    if (cleanupId && cascade) {
      await tx.insert(schema.cleanupJobs).values({
        id: cleanupId,
        operation: "role_reduce",
        organizationId: actor.organization.id,
        payload: {
          api_key_count: cascade.keys.length,
          operation: "role_reduce",
          owned_agent_count: cascade.agents.length,
          owned_agents: cascade.agents.map((agent) => ({
            agent_name: agent.agentName,
            workspace_id: agent.workspaceId,
          })),
          revokes_authorization_first: true,
          role_id: id,
        },
        targetId: id,
        targetType: "role",
        workspaceId: workspace?.id,
      })
    }
    await tx.insert(schema.eventTrailEvents).values({
      actorId: actor.userId,
      actorType: "user",
      action,
      after: [
        { field: "name", value: input.name },
        { field: "state", value: `${grants.length} Permission Grants` },
      ],
      before: before
        ? [
            { field: "name", value: before.name },
            { field: "state", value: `${oldGrants.length} Permission Grants` },
          ]
        : null,
      category: "role",
      id: `event-trail-${randomUUID()}`,
      organizationId: actor.organization.id,
      result: "succeeded",
      targetId: id,
      targetType: "role",
      workspaceId: workspace?.id,
    })
    return workspace
      ? { cleanupId, roleId: id, organizationId: actor.organization.id, workspaceId: workspace.id }
      : { cleanupId, roleId: id, organizationId: actor.organization.id }
  })
}

async function readRoleUsers(scope: RoleManagement, roleId: string) {
  "use cache: private"
  cacheLife("minutes")
  const root = `organization:${scope.actor.organization.id}`
  cacheTag(`${root}:roles`, `${root}:role:${roleId}`)
  if (scope.workspace)
    cacheTag(
      `${root}:workspace:${scope.workspace.id}:roles`,
      `${root}:workspace:${scope.workspace.id}:role:${roleId}`
    )
  const editor = await loadRoleEditor(scope, roleId)
  if (!editor.role) {
    return
  }
  const users = await getDB()
    .select({
      email: schema.users.email,
      image: schema.users.image,
      memberId: schema.members.id,
      name: schema.users.name,
      assigned: exists(
        getDB()
          .select({ id: schema.memberRoles.memberId })
          .from(schema.memberRoles)
          .where(
            and(
              eq(schema.memberRoles.memberId, schema.members.id),
              eq(schema.memberRoles.roleId, roleId),
              eq(schema.memberRoles.organizationId, scope.actor.organization.id)
            )
          )
      ).mapWith(Boolean),
    })
    .from(schema.members)
    .innerJoin(schema.users, eq(schema.users.id, schema.members.userId))
    .where(
      and(
        eq(schema.members.organizationId, scope.actor.organization.id),
        isNull(schema.members.disabledAt)
      )
    )
    .orderBy(asc(schema.users.name), asc(schema.users.email))

  return { ...editor, users }
}

async function assignRoleUsers(scope: RoleManagement, roleId: string, memberIds: string[]) {
  const { actor, workspace } = scope
  const selected = [...new Set(memberIds)]
  return preserveActiveSuperadmin(() =>
    getDB().transaction(async (tx) => {
      await tx
        .select({ id: schema.organizations.id })
        .from(schema.organizations)
        .where(eq(schema.organizations.id, actor.organization.id))
        .for("update")

      const [role] = await tx
        .select({ systemRole: schema.roleScopes.systemRole })
        .from(schema.roleScopes)
        .where(and(roleScope(scope), eq(schema.roleScopes.roleId, roleId)))
        .for("update")
        .limit(1)
      if (!role) return { error: "not-found" as const }

      const [authority] = await roleAuthority(tx, actor, workspace)
      if (
        !authority ||
        (role.systemRole === "workspace_admin" && authority.systemRole !== "superadmin")
      ) {
        await tx
          .insert(schema.eventTrailEvents)
          .values(
            roleEventTrail(
              actor,
              workspace ? "workspace_role.assign" : "role.assign",
              roleId,
              "denied",
              workspace?.id
            )
          )
        return { error: "forbidden" as const }
      }

      const members = selected.length
        ? await tx
            .select({ id: schema.members.id })
            .from(schema.members)
            .where(
              and(
                eq(schema.members.organizationId, actor.organization.id),
                isNull(schema.members.disabledAt),
                inArray(schema.members.id, selected)
              )
            )
        : []
      if (members.length !== selected.length) return { error: "invalid" as const }
      const current = await tx
        .select({ memberId: schema.memberRoles.memberId })
        .from(schema.memberRoles)
        .where(
          and(
            eq(schema.memberRoles.organizationId, actor.organization.id),
            eq(schema.memberRoles.roleId, roleId)
          )
        )
      const removed = current
        .map(({ memberId }) => memberId)
        .filter((memberId) => !selected.includes(memberId))
      const unassigned = await findUnassignedActiveMembers(tx, actor.organization.id, removed, {
        roleIds: [roleId],
      })
      if (unassigned.length) {
        return {
          error: "assignment-required" as const,
          members: unassigned.map(({ name }) => name),
        }
      }
      await tx
        .delete(schema.memberRoles)
        .where(
          and(
            eq(schema.memberRoles.organizationId, actor.organization.id),
            eq(schema.memberRoles.roleId, roleId)
          )
        )
      if (selected.length) {
        await tx.insert(schema.memberRoles).values(
          selected.map((memberId) => ({
            memberId,
            organizationId: actor.organization.id,
            roleId,
          }))
        )
      }

      const affected = [...new Set([...current.map(({ memberId }) => memberId), ...selected])]
      await assertActiveSuperadmin(tx, actor.organization.id)
      await projectMemberRoleTransports(tx, actor.organization.id, affected)

      await tx.insert(schema.eventTrailEvents).values({
        actorId: actor.userId,
        actorType: "user",
        action: workspace ? "workspace_role.assign" : "role.assign",
        after: selected.map((memberId) => ({ field: "member_id" as const, value: memberId })),
        before: current.map(({ memberId }) => ({ field: "member_id" as const, value: memberId })),
        category: "role",
        id: `event-trail-${randomUUID()}`,
        organizationId: actor.organization.id,
        result: "succeeded",
        targetId: roleId,
        targetType: "role",
        workspaceId: workspace?.id,
      })
      return workspace
        ? { organizationId: actor.organization.id, workspaceId: workspace.id }
        : { organizationId: actor.organization.id }
    })
  )
}

async function removeRole(scope: RoleManagement, roleId: string) {
  const { actor, workspace } = scope
  return getDB().transaction(async (tx) => {
    await tx
      .select({ id: schema.organizations.id })
      .from(schema.organizations)
      .where(eq(schema.organizations.id, actor.organization.id))
      .for("update")

    const [role] = await tx
      .select({ immutable: schema.roleScopes.immutable, name: schema.roleScopes.displayName })
      .from(schema.roleScopes)
      .where(and(roleScope(scope), eq(schema.roleScopes.roleId, roleId)))
      .for("update")
      .limit(1)
    if (!role) return { error: "not-found" as const }
    if (role.immutable) {
      await tx
        .insert(schema.eventTrailEvents)
        .values(
          roleEventTrail(
            actor,
            workspace ? "workspace_role.delete" : "role.delete",
            roleId,
            "denied",
            workspace?.id
          )
        )
      return { error: "immutable" as const }
    }

    const [references] = await tx
      .select({
        ...roleAssignments(tx),
        invitations: tx.$count(
          schema.invitationRoles,
          and(
            eq(schema.invitationRoles.roleId, roleId),
            eq(schema.invitationRoles.organizationId, actor.organization.id),
            inArray(
              schema.invitationRoles.invitationId,
              tx
                .select({ id: schema.organizationInvitations.id })
                .from(schema.organizationInvitations)
                .where(
                  and(
                    eq(schema.organizationInvitations.organizationId, actor.organization.id),
                    eq(schema.organizationInvitations.status, "pending")
                  )
                )
            )
          )
        ),
        socialDefaults: tx.$count(
          schema.socialAdmissionDefaultRoles,
          and(
            eq(schema.socialAdmissionDefaultRoles.roleId, roleId),
            eq(schema.socialAdmissionDefaultRoles.organizationId, actor.organization.id)
          )
        ),
      })
      .from(schema.roleScopes)
      .where(and(roleScope(scope), eq(schema.roleScopes.roleId, roleId)))
      .limit(1)
    const blockers = [
      ...(references?.users ? [`${references.users} Users`] : []),
      ...(references?.teams ? [`${references.teams} Teams`] : []),
      ...(references?.invitations ? [`${references.invitations} pending Invitations`] : []),
      ...(references?.socialDefaults
        ? [`${references.socialDefaults} Social Admission defaults`]
        : []),
    ]
    if (blockers.length) return { error: "referenced" as const, references: blockers }

    const [authorized] = await roleAuthority(tx, actor, workspace)
    if (!authorized) {
      await tx
        .insert(schema.eventTrailEvents)
        .values(
          roleEventTrail(
            actor,
            workspace ? "workspace_role.delete" : "role.delete",
            roleId,
            "denied",
            workspace?.id
          )
        )
      return { error: "forbidden" as const }
    }

    await tx
      .delete(schema.invitationRoles)
      .where(
        and(
          eq(schema.invitationRoles.organizationId, actor.organization.id),
          eq(schema.invitationRoles.roleId, roleId)
        )
      )
    await tx
      .delete(schema.roleScopes)
      .where(and(roleScope(scope), eq(schema.roleScopes.roleId, roleId)))
    await tx
      .delete(schema.organizationRoles)
      .where(
        and(
          eq(schema.organizationRoles.organizationId, actor.organization.id),
          eq(schema.organizationRoles.id, roleId)
        )
      )
    await tx.insert(schema.eventTrailEvents).values({
      actorId: actor.userId,
      actorType: "user",
      action: workspace ? "workspace_role.delete" : "role.delete",
      before: [{ field: "name", value: role.name }],
      category: "role",
      id: `event-trail-${randomUUID()}`,
      organizationId: actor.organization.id,
      result: "succeeded",
      targetId: roleId,
      targetType: "role",
      workspaceId: workspace?.id,
    })
    return workspace
      ? { organizationId: actor.organization.id, workspaceId: workspace.id }
      : { organizationId: actor.organization.id }
  })
}

export async function listWorkspaceRoles(
  orgSlug: string,
  workspaceSlug: string,
  pageToken?: string
) {
  const scope = await resolveRoleManagement(orgSlug, workspaceSlug)
  if (!scope?.workspace) return
  return readWorkspaceRoles({ ...scope, workspace: scope.workspace }, pageToken)
}
async function readWorkspaceRoles(
  scope: RoleManagement & { workspace: NonNullable<RoleManagement["workspace"]> },
  pageToken?: string
) {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(
    `organization:${scope.actor.organization.id}:roles`,
    `organization:${scope.actor.organization.id}:workspace:${scope.workspace.id}:roles`,
    `organization:${scope.actor.organization.id}:workspace:${scope.workspace.id}:user:${scope.actor.userId}:roles`
  )
  return {
    organization: scope.actor.organization,
    ...(await listRoles(scope, pageToken)),
    superadmin: scope.superadmin,
    workspace: scope.workspace,
  }
}

export const getWorkspaceRoleEditorData = cache(
  async (
    orgSlug: string,
    workspaceSlug: string,
    roleId?: string
  ): Promise<WorkspaceRoleEditorData | undefined> => {
    const scope = await resolveRoleManagement(orgSlug, workspaceSlug)
    if (!scope?.workspace) return
    return {
      ...(await loadRoleEditor(scope, roleId)),
      superadmin: scope.superadmin,
      workspace: scope.workspace,
    }
  }
)

export async function getWorkspaceRoleUsers(
  orgSlug: string,
  workspaceSlug: string,
  roleId: string
) {
  const scope = await resolveRoleManagement(orgSlug, workspaceSlug)
  if (!scope?.workspace) return
  const editor = await readRoleUsers(scope, roleId)
  return editor
    ? { ...editor, superadmin: scope.superadmin, workspace: scope.workspace }
    : undefined
}
