import "server-only"
import { cache } from "react"
import {
  selectAssignableRoles,
  roleJoin,
  grantJoin,
  roleOptions,
  roleOption,
  exactPattern,
} from "./role-queries"
import { organizationActor as getTeamActor } from "./organizations"
import { ilike, isNotNull, and, asc, desc, eq, gt, inArray, isNull, ne, or } from "drizzle-orm"

import { randomUUID } from "node:crypto"

import { cacheLife, cacheTag } from "next/cache"
import { z } from "zod"
import { getDB, schema } from "@/db"
import {
  assertActiveSuperadmin,
  isActiveSuperadmin,
  lockOrganizationForSuperadmin,
  preserveActiveSuperadmin,
} from "@/data/organizations"
import {
  analyzeDestructiveImpact,
  analyzeTeamDeletionEffects,
  findUnassignedActiveMembers,
} from "@/data/operations"
import { decodePageToken, encodePageToken } from "@/data/page-token"
import { projectMemberRoleTransports } from "@/lib/auth"
import { dayjs } from "@/lib/format"

const teamPageCursor = z.object({ id: z.string().min(1), name: z.string().min(1) })

type TeamMember = { id: string; name: string; email: string; image: string | null }
type TeamRole = { id: string; name: string; scope: string; workspace: string | null }
export type TeamSummary = {
  id: string
  name: string
  accessibleWorkspaceCount: number
  memberCount: number
  roleCount: number
  updatedAt: string
}
export type TeamEditorData = {
  organizationId: string
  team?: {
    id: string
    name: string
    updatedAt: string
    memberIds: string[]
    roleIds: string[]
  }
  members: TeamMember[]
  roles: TeamRole[]
}
type TeamDetail = TeamSummary & {
  members: TeamMember[]
  roles: TeamRole[]
  activity: {
    id: string
    action: string
    actorName: string
    actorImage: string | null
    result: typeof schema.eventTrailEvents.$inferSelect.result
    createdAt: string
  }[]
}

type TeamActor = {
  organizationId: string
  userId: string
}

function teamEventTrail(
  actor: TeamActor,
  action: string,
  targetId: string,
  result: typeof schema.eventTrailEvents.$inferInsert.result,
  before?: typeof schema.eventTrailEvents.$inferInsert.before,
  after?: typeof schema.eventTrailEvents.$inferInsert.after
) {
  return {
    actorId: actor.userId,
    actorType: "user" as const,
    action,
    after,
    before,
    category: "team",
    id: `event-trail-${randomUUID()}`,
    organizationId: actor.organizationId,
    result,
    targetId,
    targetType: "team" as const,
  }
}

export async function listTeams(orgSlug: string, pageToken?: string) {
  const actor = await getTeamActor(orgSlug)
  if (!actor) return
  return readTeams(actor.organizationId, pageToken)
}

async function readTeams(organizationId: string, pageToken?: string, teamId?: string) {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(`organization:${organizationId}:teams`, `organization:${organizationId}:roles`)
  const cursor = decodePageToken(teamPageCursor, pageToken)

  const db = getDB()
  const { teamRoles, roleScopes, permissionGrants } = schema
  const accessibleWorkspaces = db
    .select({ teamId: teamRoles.teamId, workspaceId: roleScopes.workspaceId })
    .from(teamRoles)
    .innerJoin(roleScopes, roleJoin(teamRoles))
    .where(and(eq(teamRoles.organizationId, organizationId), isNotNull(roleScopes.workspaceId)))
    .union(
      db
        .select({ teamId: teamRoles.teamId, workspaceId: permissionGrants.workspaceId })
        .from(teamRoles)
        .innerJoin(permissionGrants, grantJoin(teamRoles))
        .where(
          and(eq(teamRoles.organizationId, organizationId), isNotNull(permissionGrants.workspaceId))
        )
    )
    .as("accessible_workspaces")
  const rows = await db
    .select({
      id: schema.teams.id,
      name: schema.teams.name,
      memberCount: db.$count(schema.teamMembers, eq(schema.teamMembers.teamId, schema.teams.id)),
      roleCount: db.$count(
        schema.teamRoles,
        and(
          eq(schema.teamRoles.teamId, schema.teams.id),
          eq(schema.teamRoles.organizationId, organizationId)
        )
      ),
      accessibleWorkspaceCount: db.$count(
        accessibleWorkspaces,
        eq(accessibleWorkspaces.teamId, schema.teams.id)
      ),
      updatedAt: schema.teams.updatedAt,
      createdAt: schema.teams.createdAt,
    })
    .from(schema.teams)
    .where(
      and(
        eq(schema.teams.organizationId, organizationId),
        teamId === undefined ? undefined : eq(schema.teams.id, teamId),
        cursor
          ? or(
              gt(schema.teams.name, cursor.name),
              and(eq(schema.teams.name, cursor.name), gt(schema.teams.id, cursor.id))
            )
          : undefined
      )
    )
    .orderBy(asc(schema.teams.name), asc(schema.teams.id))
    .limit(teamId === undefined ? 51 : 1)

  const hasNextPage = rows.length > 50
  const page = hasNextPage ? rows.slice(0, 50) : rows
  const last = page.at(-1)

  return {
    organizationId,
    nextPageToken: hasNextPage && last ? encodePageToken({ id: last.id, name: last.name }) : "",
    teams: page.map(({ createdAt, updatedAt, ...team }) => ({
      ...team,
      updatedAt: dayjs(updatedAt ?? createdAt).toISOString(),
    })),
  }
}

export async function getTeamEditorData(
  orgSlug: string,
  teamId?: string
): Promise<TeamEditorData | undefined> {
  const actor = await getTeamActor(orgSlug)
  if (!actor) return
  return readTeamEditor(actor.organizationId, teamId)
}

async function readTeamEditor(organizationId: string, teamId?: string): Promise<TeamEditorData> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(
    `organization:${organizationId}:roles`,
    `organization:${organizationId}:teams`,
    ...(teamId ? [`organization:${organizationId}:team:${teamId}`] : [])
  )

  const [members, roles] = await Promise.all([
    getDB()
      .select({
        id: schema.members.id,
        name: schema.users.name,
        email: schema.users.email,
        image: schema.users.image,
      })
      .from(schema.members)
      .innerJoin(schema.users, eq(schema.users.id, schema.members.userId))
      .where(
        and(eq(schema.members.organizationId, organizationId), isNull(schema.members.disabledAt))
      )
      .orderBy(asc(schema.users.name), asc(schema.users.email)),
    roleOptions(getDB(), organizationId),
  ])
  const data: TeamEditorData = {
    organizationId,
    members,
    roles: roles.map(roleOption),
  }
  if (!teamId) return data

  const [team] = await getDB()
    .select({
      id: schema.teams.id,
      name: schema.teams.name,
      updatedAt: schema.teams.updatedAt,
      createdAt: schema.teams.createdAt,
    })
    .from(schema.teams)
    .where(and(eq(schema.teams.id, teamId), eq(schema.teams.organizationId, organizationId)))
    .limit(1)
  if (!team) return data

  const [assignedMembers, assignedRoles] = await Promise.all([
    getDB()
      .select({ memberId: schema.members.id })
      .from(schema.teamMembers)
      .innerJoin(schema.members, eq(schema.members.userId, schema.teamMembers.userId))
      .where(
        and(
          eq(schema.teamMembers.teamId, team.id),
          eq(schema.members.organizationId, organizationId),
          isNull(schema.members.disabledAt)
        )
      ),
    getDB()
      .select({ roleId: schema.teamRoles.roleId })
      .from(schema.teamRoles)
      .where(
        and(
          eq(schema.teamRoles.teamId, team.id),
          eq(schema.teamRoles.organizationId, organizationId)
        )
      ),
  ])
  return {
    ...data,
    team: {
      id: team.id,
      name: team.name,
      updatedAt: dayjs(team.updatedAt ?? team.createdAt).toISOString(),
      memberIds: assignedMembers.map(({ memberId }) => memberId),
      roleIds: assignedRoles.map(({ roleId }) => roleId),
    },
  }
}

export async function saveTeam(
  orgSlug: string,
  teamId: string | undefined,
  input: {
    name: string
    memberIds: string[]
    roleIds: string[]
    updatedAt?: string
  }
) {
  const actor = await getTeamActor(orgSlug, false)
  if (!actor) return { error: "forbidden" as const }

  return preserveActiveSuperadmin(() =>
    getDB().transaction(async (tx) => {
      const authorized = await lockOrganizationForSuperadmin(tx, actor.organizationId, actor.userId)
      if (!authorized) {
        await tx
          .insert(schema.eventTrailEvents)
          .values(
            teamEventTrail(actor, teamId ? "team.update" : "team.create", teamId ?? "new", "denied")
          )
        return { error: "forbidden" as const }
      }
      const action = teamId ? "team.update" : "team.create"
      const attempt = (result: "failed" | "denied") =>
        tx
          .insert(schema.eventTrailEvents)
          .values(teamEventTrail(actor, action, teamId ?? "new", result))
      const [taken] = await tx
        .select({ id: schema.teams.id })
        .from(schema.teams)
        .where(
          and(
            eq(schema.teams.organizationId, actor.organizationId),
            ilike(schema.teams.name, exactPattern(input.name)),
            teamId ? ne(schema.teams.id, teamId) : undefined
          )
        )
        .limit(1)
      if (taken) {
        await attempt("failed")
        return { error: "name-taken" as const }
      }

      let team: { id: string; name: string; updatedAt: Date }
      if (teamId) {
        const [stored] = await tx
          .select({
            id: schema.teams.id,
            name: schema.teams.name,
            updatedAt: schema.teams.updatedAt,
            createdAt: schema.teams.createdAt,
          })
          .from(schema.teams)
          .where(
            and(eq(schema.teams.id, teamId), eq(schema.teams.organizationId, actor.organizationId))
          )
          .for("update")
          .limit(1)
        if (!stored) {
          await attempt("failed")
          return { error: "not-found" as const }
        }
        const updatedAt = stored.updatedAt ?? stored.createdAt
        if (dayjs(updatedAt).toISOString() !== input.updatedAt) {
          await attempt("failed")
          return { error: "stale" as const }
        }
        team = { id: stored.id, name: stored.name, updatedAt }
      } else {
        team = { id: randomUUID(), name: input.name, updatedAt: dayjs().toDate() }
      }

      const memberIds = [...new Set(input.memberIds)]
      const roleIds = [...new Set(input.roleIds)]
      if (!memberIds.length) {
        await attempt("failed")
        return { error: "invalid" as const }
      }
      const selectedMembers = await tx
        .select({ id: schema.members.id, userId: schema.members.userId })
        .from(schema.members)
        .where(
          and(
            eq(schema.members.organizationId, actor.organizationId),
            isNull(schema.members.disabledAt),
            inArray(schema.members.id, memberIds)
          )
        )
      const selectedRoles = await selectAssignableRoles(tx, actor.organizationId, roleIds)
      if (selectedMembers.length !== memberIds.length || selectedRoles.length !== roleIds.length) {
        await attempt("failed")
        return { error: "invalid" as const }
      }

      const currentMembers = teamId
        ? await tx
            .select({ memberId: schema.members.id, userId: schema.teamMembers.userId })
            .from(schema.teamMembers)
            .innerJoin(schema.members, eq(schema.members.userId, schema.teamMembers.userId))
            .where(
              and(
                eq(schema.teamMembers.teamId, team.id),
                eq(schema.members.organizationId, actor.organizationId)
              )
            )
        : []
      const currentRoles = teamId
        ? await tx
            .select({ roleId: schema.teamRoles.roleId })
            .from(schema.teamRoles)
            .where(
              and(
                eq(schema.teamRoles.teamId, team.id),
                eq(schema.teamRoles.organizationId, actor.organizationId)
              )
            )
        : []

      const affectedMemberIds = [
        ...new Set([...memberIds, ...currentMembers.map(({ memberId }) => memberId)]),
      ]
      await tx
        .select({ id: schema.members.id })
        .from(schema.members)
        .where(
          and(
            eq(schema.members.organizationId, actor.organizationId),
            inArray(schema.members.id, affectedMemberIds)
          )
        )
        .for("update")
      const removedMemberIds = currentMembers
        .map(({ memberId }) => memberId)
        .filter((memberId) => !memberIds.includes(memberId))
      const unassigned = await findUnassignedActiveMembers(
        tx,
        actor.organizationId,
        removedMemberIds,
        { teamIds: [team.id] }
      )
      if (unassigned.length) {
        await attempt("failed")
        return {
          error: "assignment-required" as const,
          members: unassigned.map(({ name }) => name),
        }
      }

      if (teamId) {
        await tx
          .update(schema.teams)
          .set({ name: input.name, updatedAt: dayjs().toDate() })
          .where(eq(schema.teams.id, team.id))
      } else {
        await tx.insert(schema.teams).values({
          id: team.id,
          name: input.name,
          organizationId: actor.organizationId,
          createdAt: team.updatedAt,
          updatedAt: team.updatedAt,
        })
      }

      await tx.delete(schema.teamMembers).where(eq(schema.teamMembers.teamId, team.id))
      await tx.delete(schema.teamRoles).where(eq(schema.teamRoles.teamId, team.id))
      await tx
        .insert(schema.teamMembers)
        .values(
          selectedMembers.map(({ userId }) => ({ id: randomUUID(), teamId: team.id, userId }))
        )
      if (roleIds.length) {
        await tx.insert(schema.teamRoles).values(
          roleIds.map((roleId) => ({
            teamId: team.id,
            roleId,
            organizationId: actor.organizationId,
          }))
        )
      }
      await assertActiveSuperadmin(tx, actor.organizationId)
      await projectMemberRoleTransports(tx, actor.organizationId, affectedMemberIds)
      await tx.insert(schema.eventTrailEvents).values(
        teamEventTrail(
          actor,
          teamId ? "team.update" : "team.create",
          team.id,
          "succeeded",
          teamId
            ? [
                { field: "name", value: team.name },
                ...currentMembers.map(({ userId }) => ({
                  field: "user_id" as const,
                  value: userId,
                })),
                ...currentRoles.map(({ roleId }) => ({ field: "role" as const, value: roleId })),
              ]
            : undefined,
          [
            { field: "name", value: input.name },
            ...selectedMembers.map(({ userId }) => ({ field: "user_id" as const, value: userId })),
            ...roleIds.map((roleId) => ({ field: "role" as const, value: roleId })),
          ]
        )
      )
      return {
        organizationId: actor.organizationId,
        teamId: team.id,
        affectedMemberIds,
      }
    })
  )
}

export async function saveTeamRoles(
  orgSlug: string,
  teamId: string,
  input: { roleIds: string[]; updatedAt: string }
) {
  const actor = await getTeamActor(orgSlug, false)
  if (!actor) return { error: "forbidden" as const }

  const roleIds = [...new Set(input.roleIds)]
  return preserveActiveSuperadmin(() =>
    getDB().transaction(async (tx) => {
      const authorized = await lockOrganizationForSuperadmin(tx, actor.organizationId, actor.userId)
      if (!authorized) {
        return { error: "forbidden" as const }
      }

      const [team] = await tx
        .select({
          createdAt: schema.teams.createdAt,
          id: schema.teams.id,
          name: schema.teams.name,
          updatedAt: schema.teams.updatedAt,
        })
        .from(schema.teams)
        .where(
          and(eq(schema.teams.id, teamId), eq(schema.teams.organizationId, actor.organizationId))
        )
        .for("update")
        .limit(1)
      if (!team) return { error: "not-found" as const }
      if (dayjs(team.updatedAt ?? team.createdAt).toISOString() !== input.updatedAt) {
        return { error: "stale" as const }
      }

      const roles = await selectAssignableRoles(tx, actor.organizationId, roleIds)
      if (roles.length !== roleIds.length) return { error: "invalid" as const }

      const current = await tx
        .select({ roleId: schema.teamRoles.roleId })
        .from(schema.teamRoles)
        .where(
          and(
            eq(schema.teamRoles.teamId, team.id),
            eq(schema.teamRoles.organizationId, actor.organizationId)
          )
        )
      const now = dayjs().toDate()
      const currentRoleIds = current.map(({ roleId }) => roleId)
      const removedRoleIds = currentRoleIds.filter((roleId) => !roleIds.includes(roleId))
      const addedRoleIds = roleIds.filter((roleId) => !currentRoleIds.includes(roleId))
      if (removedRoleIds.length) {
        await tx
          .delete(schema.teamRoles)
          .where(
            and(
              eq(schema.teamRoles.teamId, team.id),
              inArray(schema.teamRoles.roleId, removedRoleIds)
            )
          )
      }
      if (addedRoleIds.length) {
        await tx.insert(schema.teamRoles).values(
          addedRoleIds.map((roleId) => ({
            organizationId: actor.organizationId,
            roleId,
            teamId: team.id,
          }))
        )
      }
      await tx.update(schema.teams).set({ updatedAt: now }).where(eq(schema.teams.id, team.id))
      await tx.insert(schema.eventTrailEvents).values(
        teamEventTrail(
          actor,
          "team.update",
          team.id,
          "succeeded",
          current.map(({ roleId }) => ({ field: "role" as const, value: roleId })),
          roleIds.map((roleId) => ({ field: "role" as const, value: roleId }))
        )
      )
      const members = await tx
        .select({ memberId: schema.members.id })
        .from(schema.teamMembers)
        .innerJoin(schema.members, eq(schema.members.userId, schema.teamMembers.userId))
        .where(
          and(
            eq(schema.teamMembers.teamId, team.id),
            eq(schema.members.organizationId, actor.organizationId)
          )
        )
      await assertActiveSuperadmin(tx, actor.organizationId)
      await projectMemberRoleTransports(
        tx,
        actor.organizationId,
        members.map(({ memberId }) => memberId)
      )
      return {
        memberIds: members.map(({ memberId }) => memberId),
        organizationId: actor.organizationId,
        roleIds: [...new Set([...currentRoleIds, ...roleIds])],
        teamId: team.id,
      }
    })
  )
}

export async function deleteTeam(
  orgSlug: string,
  teamId: string,
  confirmation: string,
  fingerprint: string
) {
  const actor = await getTeamActor(orgSlug, false)
  if (!actor) return { error: "forbidden" as const }
  return preserveActiveSuperadmin(() =>
    getDB().transaction(async (tx) => {
      await tx
        .select({ id: schema.organizations.id })
        .from(schema.organizations)
        .where(eq(schema.organizations.id, actor.organizationId))
        .for("update")
      const [team] = await tx
        .select({ id: schema.teams.id, name: schema.teams.name })
        .from(schema.teams)
        .where(
          and(eq(schema.teams.id, teamId), eq(schema.teams.organizationId, actor.organizationId))
        )
        .for("update")
        .limit(1)
      if (!team) return { error: "not-found" as const }
      const authorized = await isActiveSuperadmin(tx, actor.organizationId, actor.userId)
      if (!authorized) {
        await tx
          .insert(schema.eventTrailEvents)
          .values(teamEventTrail(actor, "team.delete", team.id, "denied"))
        return { error: "forbidden" as const }
      }
      const teamUsers = await tx
        .select({ memberId: schema.members.id, userId: schema.teamMembers.userId })
        .from(schema.teamMembers)
        .innerJoin(schema.members, eq(schema.members.userId, schema.teamMembers.userId))
        .where(
          and(
            eq(schema.teamMembers.teamId, team.id),
            eq(schema.members.organizationId, actor.organizationId)
          )
        )
      if (teamUsers.length) {
        await tx
          .select({ id: schema.members.id })
          .from(schema.members)
          .where(
            and(
              eq(schema.members.organizationId, actor.organizationId),
              inArray(
                schema.members.userId,
                teamUsers.map(({ userId }) => userId)
              )
            )
          )
          .for("update")
      }
      const unassigned = await findUnassignedActiveMembers(
        tx,
        actor.organizationId,
        teamUsers.map(({ memberId }) => memberId),
        { teamIds: [team.id] }
      )
      if (unassigned.length) {
        return {
          error: "assignment-required" as const,
          members: unassigned.map(({ name }) => name),
        }
      }
      let effects = await analyzeTeamDeletionEffects(tx, actor.organizationId, team.id)
      if (!effects) return { error: "not-found" as const }
      if (effects.agents.length) {
        await tx
          .select({ agentName: schema.agentOwners.agentName })
          .from(schema.agentOwners)
          .where(
            and(
              eq(schema.agentOwners.organizationId, actor.organizationId),
              or(
                ...effects.agents.map((agent) =>
                  and(
                    eq(schema.agentOwners.workspaceId, agent.workspaceId),
                    eq(schema.agentOwners.agentName, agent.agentName)
                  )
                )
              )
            )
          )
          .for("update")
        effects = await analyzeTeamDeletionEffects(tx, actor.organizationId, team.id)
        if (!effects) return { error: "not-found" as const }
      }
      const target = { operation: "team_delete", targetId: team.id, targetType: "team" } as const
      const impact = await analyzeDestructiveImpact(tx, actor.organizationId, orgSlug, target)
      if (!impact) return { error: "not-found" as const }
      if (impact.confirmation !== confirmation || impact.fingerprint !== fingerprint) {
        return { error: "stale-preview" as const }
      }
      const now = dayjs().toDate()
      if (effects.keys.length) {
        const keyIds = effects.keys.map(({ id }) => id)
        await tx
          .update(schema.apiKeyScopes)
          .set({ revokedAt: now, revokedReason: `Team ${team.name} deletion removed access.` })
          .where(
            and(
              eq(schema.apiKeyScopes.organizationId, actor.organizationId),
              inArray(schema.apiKeyScopes.apiKeyId, keyIds),
              isNull(schema.apiKeyScopes.revokedAt)
            )
          )
        await tx
          .update(schema.apikeys)
          .set({ enabled: false, updatedAt: now })
          .where(
            and(
              eq(schema.apikeys.referenceId, actor.organizationId),
              inArray(schema.apikeys.id, keyIds)
            )
          )
      }
      if (effects.agents.length) {
        await tx
          .delete(schema.agentOwners)
          .where(
            and(
              eq(schema.agentOwners.organizationId, actor.organizationId),
              or(
                ...effects.agents.map((agent) =>
                  and(
                    eq(schema.agentOwners.workspaceId, agent.workspaceId),
                    eq(schema.agentOwners.agentName, agent.agentName)
                  )
                )
              )
            )
          )
      }
      await tx
        .delete(schema.invitationTeams)
        .where(
          and(
            eq(schema.invitationTeams.organizationId, actor.organizationId),
            eq(schema.invitationTeams.teamId, team.id)
          )
        )
      await tx
        .delete(schema.socialAdmissionDefaultTeams)
        .where(
          and(
            eq(schema.socialAdmissionDefaultTeams.organizationId, actor.organizationId),
            eq(schema.socialAdmissionDefaultTeams.teamId, team.id)
          )
        )
      await tx.delete(schema.teams).where(eq(schema.teams.id, team.id))
      await assertActiveSuperadmin(tx, actor.organizationId)
      await projectMemberRoleTransports(
        tx,
        actor.organizationId,
        teamUsers.map(({ memberId }) => memberId)
      )
      const cleanupId = `cleanup-${randomUUID()}`
      await tx.insert(schema.cleanupJobs).values({
        id: cleanupId,
        operation: "team_delete",
        organizationId: actor.organizationId,
        payload: {
          api_key_count: effects.keys.length,
          operation: "team_delete",
          owned_agent_count: effects.agents.length,
          owned_agents: effects.agents.map((agent) => ({
            agent_name: agent.agentName,
            workspace_id: agent.workspaceId,
          })),
          revokes_authorization_first: true,
          team_id: team.id,
        },
        targetId: team.id,
        targetType: "team",
      })
      await tx.insert(schema.eventTrailEvents).values({
        ...teamEventTrail(actor, "team.delete", team.id, "succeeded", [
          { field: "name", value: team.name },
        ]),
      })
      return {
        cleanupId,
        organizationId: actor.organizationId,
        affectedMemberIds: effects.members.map(({ memberId }) => memberId),
      }
    })
  )
}

export const getTeamIdentity = cache(async (orgSlug: string, teamId: string) => {
  const actor = await getTeamActor(orgSlug)
  if (!actor) return
  const { teams } = await readTeams(actor.organizationId, undefined, teamId)
  return teams[0]
})

export const getTeamMembers = cache(async (orgSlug: string, teamId: string) => {
  const actor = await getTeamActor(orgSlug)
  if (!actor || !(await getTeamIdentity(orgSlug, teamId))) return
  return getDB()
    .select({
      id: schema.members.id,
      name: schema.users.name,
      email: schema.users.email,
      image: schema.users.image,
    })
    .from(schema.teamMembers)
    .innerJoin(schema.members, eq(schema.members.userId, schema.teamMembers.userId))
    .innerJoin(schema.users, eq(schema.users.id, schema.members.userId))
    .where(
      and(
        eq(schema.teamMembers.teamId, teamId),
        eq(schema.members.organizationId, actor.organizationId),
        isNull(schema.members.disabledAt)
      )
    )
    .orderBy(asc(schema.users.name), asc(schema.users.email))
})

export const getTeamActivity = cache(async (orgSlug: string, teamId: string) => {
  const actor = await getTeamActor(orgSlug)
  if (!actor || !(await getTeamIdentity(orgSlug, teamId))) return
  const activity = await getDB()
    .select({
      id: schema.eventTrailEvents.id,
      action: schema.eventTrailEvents.action,
      actorName: schema.users.name,
      actorImage: schema.users.image,
      result: schema.eventTrailEvents.result,
      createdAt: schema.eventTrailEvents.createdAt,
    })
    .from(schema.eventTrailEvents)
    .leftJoin(schema.users, eq(schema.users.id, schema.eventTrailEvents.actorId))
    .where(
      and(
        eq(schema.eventTrailEvents.organizationId, actor.organizationId),
        eq(schema.eventTrailEvents.targetType, "team"),
        eq(schema.eventTrailEvents.targetId, teamId)
      )
    )
    .orderBy(desc(schema.eventTrailEvents.createdAt), desc(schema.eventTrailEvents.id))
    .limit(50)
  return activity.map(({ actorImage, actorName, createdAt, ...event }) => ({
    ...event,
    actorImage,
    actorName: actorName ?? "System",
    createdAt: dayjs(createdAt).toISOString(),
  }))
})

export const getTeamDetail = cache(async (orgSlug: string, teamId: string) => {
  const [summary, editor, activity] = await Promise.all([
    getTeamIdentity(orgSlug, teamId),
    getTeamEditorData(orgSlug, teamId),
    getTeamActivity(orgSlug, teamId),
  ])
  if (!summary || !editor?.team || !activity) return
  const selectedMembers = new Set(editor.team.memberIds)
  const selectedRoles = new Set(editor.team.roleIds)
  return {
    ...summary,
    members: editor.members.filter(({ id }) => selectedMembers.has(id)),
    roles: editor.roles.filter(({ id }) => selectedRoles.has(id)),
    activity,
  } satisfies TeamDetail
})
