import "server-only"
import { roleJoin, grantJoin } from "./role-queries"

import { and, asc, eq, isNull, ne } from "drizzle-orm"
import { getDB, schema } from "@/db"
import { organizationActor } from "@/data/organizations"

type RoleSource = {
  id: string
  action: string
  resource: string
  role: string
  scope: string
  systemRole: typeof schema.roleScopes.$inferSelect.systemRole
  workspaceId: string | null
}
type AgentSource = { id: string; agent: string; scope: string; workspaceId: string }
export type EffectiveAccessSource =
  | (RoleSource & ({ source: "Direct Role" } | { source: "Team Role"; team: string }))
  | (AgentSource &
      (
        | { source: "Ownership" }
        | { source: "Direct Share"; capability: string }
        | { source: "Team Share"; team: string; capability: string }
      ))

export type EffectiveAccessDetail = {
  organization: { id: string; name: string; slug: string }
  member: {
    id: string
    name: string
    email: string
    image: string | null
    status: "active" | "disabled" | "zero-access"
  }
  workspaces: { id: string; name: string; slug: string }[]
  sources: EffectiveAccessSource[]
}

export type TeamEffectiveAccessDetail = {
  organization: { id: string; name: string; slug: string }
  team: { id: string; name: string }
  members: { id: string; name: string; email: string; image: string | null }[]
  workspaces: { id: string; name: string; slug: string }[]
  sources: Array<RoleSource & { source: "Team Role" }>
}

function activeWorkspaces(organizationId: string) {
  const { id, name, slug, deletedAt } = schema.workspaces
  return getDB()
    .select({ id, name, slug })
    .from(schema.workspaces)
    .where(and(eq(schema.workspaces.organizationId, organizationId), isNull(deletedAt)))
    .orderBy(asc(name), asc(slug))
}
const grantFields = {
  action: schema.permissionGrants.action,
  grantWorkspaceId: schema.permissionGrants.workspaceId,
  resource: schema.permissionGrants.resource,
  roleId: schema.roleScopes.roleId,
  role: schema.roleScopes.displayName,
  roleWorkspaceId: schema.roleScopes.workspaceId,
  systemRole: schema.roleScopes.systemRole,
}
type Grant = { [K in keyof typeof grantFields]: (typeof grantFields)[K]["_"]["data"] | null }
function grantSources(grant: Grant, workspaceNames: Map<string, string>, prefix: string) {
  const admin = grant.systemRole === "superadmin" && grant.roleWorkspaceId === null
  const workspaceAdmin = grant.systemRole === "workspace_admin" && grant.roleWorkspaceId
  const ids = admin ? [null, ...workspaceNames.keys()] : [workspaceAdmin || grant.grantWorkspaceId]
  const resource = admin || workspaceAdmin ? "administration" : grant.resource
  const action = admin || workspaceAdmin ? "administer" : grant.action
  if (!resource || !action || grant.role === null) return []
  const role = grant.role
  return ids.flatMap((workspaceId) => {
    const scope = workspaceId === null ? "Organisation" : workspaceNames.get(workspaceId)
    return scope
      ? [
          {
            action,
            id: `${prefix}:${grant.roleId}:${workspaceId ?? "org"}:${resource}:${action}`,
            resource,
            role,
            scope,
            systemRole: admin || workspaceAdmin ? grant.systemRole : null,
            workspaceId,
          },
        ]
      : []
  })
}
export async function getEffectiveAccessDetail(orgSlug: string, memberId: string) {
  const org = (await organizationActor(orgSlug))?.organization
  if (!org) {
    return
  }

  const db = getDB()
  const [member] = await db
    .select({
      id: schema.members.id,
      userId: schema.members.userId,
      name: schema.users.name,
      email: schema.users.email,
      image: schema.users.image,
      disabledAt: schema.members.disabledAt,
    })
    .from(schema.members)
    .innerJoin(schema.users, eq(schema.users.id, schema.members.userId))
    .where(and(eq(schema.members.organizationId, org.id), eq(schema.members.id, memberId)))
    .limit(1)
  if (!member) {
    return null
  }

  const [workspaces, directRoles, teamRoles, ownedAgents, directShares, teamShares] =
    await Promise.all([
      activeWorkspaces(org.id).limit(500),
      db
        .select(grantFields)
        .from(schema.memberRoleAssignments)
        .innerJoin(schema.roleScopes, roleJoin(schema.memberRoleAssignments))
        .leftJoin(
          schema.permissionGrants,
          and(
            grantJoin(schema.memberRoleAssignments),
            ne(schema.permissionGrants.resource, "api_key")
          )
        )
        .where(
          and(
            eq(schema.memberRoleAssignments.organizationId, org.id),
            eq(schema.memberRoleAssignments.memberId, member.id),
            isNull(schema.memberRoleAssignments.teamId)
          )
        )
        .orderBy(asc(schema.roleScopes.displayName), asc(schema.permissionGrants.resource))
        .limit(2000),
      db
        .select({
          teamId: schema.teams.id,
          team: schema.teams.name,
          ...grantFields,
        })
        .from(schema.memberRoleAssignments)
        .innerJoin(
          schema.teams,
          and(
            eq(schema.teams.id, schema.memberRoleAssignments.teamId),
            eq(schema.teams.organizationId, schema.memberRoleAssignments.organizationId)
          )
        )
        .innerJoin(schema.roleScopes, roleJoin(schema.memberRoleAssignments))
        .leftJoin(
          schema.permissionGrants,
          and(
            grantJoin(schema.memberRoleAssignments),
            ne(schema.permissionGrants.resource, "api_key")
          )
        )
        .where(
          and(
            eq(schema.memberRoleAssignments.organizationId, org.id),
            eq(schema.memberRoleAssignments.memberId, member.id)
          )
        )
        .orderBy(asc(schema.teams.name), asc(schema.roleScopes.displayName))
        .limit(2000),
      db
        .select({
          workspaceId: schema.agentOwners.workspaceId,
          agent: schema.agentOwners.agentName,
        })
        .from(schema.agentOwners)
        .where(
          and(
            eq(schema.agentOwners.organizationId, org.id),
            eq(schema.agentOwners.ownerUserId, member.userId)
          )
        )
        .orderBy(asc(schema.agentOwners.workspaceId), asc(schema.agentOwners.agentName))
        .limit(2000),
      db
        .select({
          id: schema.agentShares.id,
          workspaceId: schema.agentShares.workspaceId,
          agent: schema.agentShares.agentName,
          capability: schema.agentShareGrants.capability,
        })
        .from(schema.agentShares)
        .innerJoin(
          schema.agentShareGrants,
          eq(schema.agentShareGrants.shareId, schema.agentShares.id)
        )
        .where(
          and(
            eq(schema.agentShares.organizationId, org.id),
            eq(schema.agentShares.targetUserId, member.userId)
          )
        )
        .orderBy(asc(schema.agentShares.agentName), asc(schema.agentShareGrants.capability))
        .limit(2000),
      db
        .select({
          id: schema.agentShares.id,
          workspaceId: schema.agentShares.workspaceId,
          agent: schema.agentShares.agentName,
          capability: schema.agentShareGrants.capability,
          team: schema.teams.name,
        })
        .from(schema.agentShares)
        .innerJoin(
          schema.agentShareGrants,
          eq(schema.agentShareGrants.shareId, schema.agentShares.id)
        )
        .innerJoin(
          schema.teamMembers,
          eq(schema.teamMembers.teamId, schema.agentShares.targetTeamId)
        )
        .innerJoin(schema.teams, eq(schema.teams.id, schema.teamMembers.teamId))
        .where(
          and(
            eq(schema.agentShares.organizationId, org.id),
            eq(schema.teamMembers.userId, member.userId),
            eq(schema.teams.organizationId, org.id)
          )
        )
        .orderBy(asc(schema.teams.name), asc(schema.agentShares.agentName))
        .limit(2000),
    ])

  const workspaceNames = new Map(workspaces.map((workspace) => [workspace.id, workspace.name]))
  const roleSources = [
    ...directRoles.flatMap((row) =>
      grantSources(row, workspaceNames, "direct").map((source) => ({
        ...source,
        source: "Direct Role" as const,
      }))
    ),
    ...teamRoles.flatMap((row) =>
      grantSources(row, workspaceNames, "team:" + row.teamId).map((source) => ({
        ...source,
        source: "Team Role" as const,
        team: row.team,
      }))
    ),
  ]
  const superadmin = roleSources.some((source) => source.systemRole === "superadmin")
  const accessibleWorkspaces = new Set(roleSources.map((source) => source.workspaceId))
  const workspaceAdmins = new Set(
    roleSources
      .filter((source) => source.systemRole === "workspace_admin")
      .map((source) => source.workspaceId)
  )
  const agentPermissions = new Set(
    roleSources
      .filter((source) => source.resource === "agent")
      .map((source) => `${source.workspaceId}:${source.action}`)
  )
  const agentSources: EffectiveAccessSource[] = []
  for (const { agent, workspaceId } of ownedAgents) {
    const scope = workspaceNames.get(workspaceId)
    if (scope && accessibleWorkspaces.has(workspaceId))
      agentSources.push({
        agent,
        workspaceId,
        scope,
        id: `owner:${workspaceId}:${agent}`,
        source: "Ownership",
      })
  }
  for (const row of [...directShares, ...teamShares]) {
    const { agent, workspaceId, capability } = row
    const scope = workspaceNames.get(workspaceId)
    if (!scope || !accessibleWorkspaces.has(workspaceId)) continue
    if (
      !superadmin &&
      !workspaceAdmins.has(workspaceId) &&
      !agentPermissions.has(`${workspaceId}:${capability}`)
    )
      continue
    const share = { agent, scope, workspaceId, capability }
    agentSources.push(
      "team" in row && typeof row.team === "string"
        ? {
            ...share,
            id: `share:team:${row.id}:${capability}`,
            source: "Team Share",
            team: row.team,
          }
        : { ...share, id: `share:user:${row.id}:${capability}`, source: "Direct Share" }
    )
  }
  const status = member.disabledAt
    ? "disabled"
    : roleSources.length + agentSources.length === 0
      ? "zero-access"
      : "active"

  return {
    organization: org,
    member: {
      email: member.email,
      id: member.id,
      image: member.image,
      name: member.name,
      status,
    },
    sources: member.disabledAt ? [] : [...roleSources, ...agentSources],
    workspaces,
  } satisfies EffectiveAccessDetail
}

export async function getTeamEffectiveAccessDetail(orgSlug: string, teamId: string) {
  const org = (await organizationActor(orgSlug))?.organization
  if (!org) {
    return
  }

  const db = getDB()
  const [team] = await db
    .select({ id: schema.teams.id, name: schema.teams.name })
    .from(schema.teams)
    .where(and(eq(schema.teams.id, teamId), eq(schema.teams.organizationId, org.id)))
    .limit(1)
  if (!team) {
    return null
  }

  const [members, workspaces, grants] = await Promise.all([
    db
      .select({
        email: schema.users.email,
        id: schema.members.id,
        image: schema.users.image,
        name: schema.users.name,
      })
      .from(schema.teamMembers)
      .innerJoin(schema.members, eq(schema.members.userId, schema.teamMembers.userId))
      .innerJoin(schema.users, eq(schema.users.id, schema.members.userId))
      .where(
        and(
          eq(schema.teamMembers.teamId, team.id),
          eq(schema.members.organizationId, org.id),
          isNull(schema.members.disabledAt)
        )
      )
      .orderBy(asc(schema.users.name), asc(schema.users.email))
      .limit(200),
    activeWorkspaces(org.id).limit(500),
    db
      .select(grantFields)
      .from(schema.teamRoles)
      .innerJoin(schema.roleScopes, roleJoin(schema.teamRoles))
      .leftJoin(
        schema.permissionGrants,
        and(grantJoin(schema.teamRoles), ne(schema.permissionGrants.resource, "api_key"))
      )
      .where(and(eq(schema.teamRoles.teamId, team.id), eq(schema.teamRoles.organizationId, org.id)))
      .orderBy(asc(schema.roleScopes.displayName), asc(schema.permissionGrants.resource))
      .limit(2000),
  ])

  const workspaceNames = new Map(workspaces.map((workspace) => [workspace.id, workspace.name]))
  return {
    organization: org,
    team,
    members,
    sources: grants.flatMap((row) =>
      grantSources(row, workspaceNames, "team:" + team.id).map((source) => ({
        ...source,
        source: "Team Role" as const,
      }))
    ),
    workspaces,
  } satisfies TeamEffectiveAccessDetail
}
