import "server-only"

import { randomUUID } from "node:crypto"
import { and, asc, desc, eq, gte, isNull, notInArray, or, sql } from "drizzle-orm"
import { cache } from "react"
import { withCleanup, type CleanupTransaction } from "@/data/cleanup"
import {
  removeWorkspace,
  workspaceRoleIds,
  impactFingerprint,
  type DestructiveImpactItem,
} from "@/data/operations"
import {
  isActiveSuperadmin,
  lockOrganizationForSuperadmin,
  organizationActor,
} from "@/data/organizations"
import { assignmentMember, assignmentRole } from "@/data/role-queries"
import { getDB, schema } from "@/db"

/** `unverified` means a cluster was abandoned, so nobody confirmed the removal. */
type RemovalOutcome = "pending" | "deleted" | "unverified"

export type OrganizationRemoval = {
  requestedAt: string
  completedAt: string | null
  problem: string
  clusters: { id: string; name: string; outcome: RemovalOutcome; problem: string }[]
  workspaces: {
    id: string
    name: string
    outcome: RemovalOutcome
    problem: string
    phase: string
  }[]
}

/** Reads the progress of an organization's deletion, and its record afterwards. */
export const getOrganizationRemoval = cache(
  async (organizationId: string): Promise<OrganizationRemoval | undefined> => {
    const db = getDB()
    const {
      organizationRemovals: o,
      installations: i,
      installationRemovals: ir,
      workspaces: w,
      workspaceRemovals: wr,
      cleanupRequests: c,
    } = schema
    const clusters = db
      .select({
        items: sql`json_agg(json_build_object('id', ${i.id}, 'name', ${i.name}, 'problem', coalesce(${ir.problem}, ''),
        'outcome', CASE WHEN ${i.deletedAt} IS NOT NULL THEN 'deleted'
          WHEN ${ir.abandonedAt} IS NOT NULL THEN 'unverified' ELSE 'pending' END) ORDER BY lower(${i.name}))`,
      })
      .from(i)
      .leftJoin(ir, eq(ir.installationId, i.id))
      .where(eq(i.organizationId, organizationId))
    const workspaces = db
      .select({
        items: sql`json_agg(json_build_object('id', ${w.id}, 'name', ${w.name}, 'problem', coalesce(${wr.problem}, ''),
        'phase', coalesce(${wr.phase}, 'requested'), 'outcome', CASE WHEN ${c.completedAt} IS NOT NULL THEN 'deleted'
          WHEN ${wr.phase} = 'abandoned' THEN 'unverified' ELSE 'pending' END) ORDER BY lower(${w.name}))`,
      })
      .from(w)
      .innerJoin(c, and(eq(c.workspaceId, w.id), eq(c.organizationId, w.organizationId)))
      .leftJoin(wr, eq(wr.workspaceId, w.id))
      .where(
        and(
          eq(w.organizationId, organizationId),
          eq(c.operation, "workspace_delete"),
          // An earlier deletion still blocks retirement until its cleanup finishes.
          or(isNull(c.completedAt), gte(c.completedAt, o.requestedAt))
        )
      )
    const [removal] = await db
      .select({
        requestedAt: sql<string>`to_json(${o.requestedAt})`,
        completedAt: sql<string | null>`to_json(${o.completedAt})`,
        problem: o.problem,
        clusters: sql<OrganizationRemoval["clusters"]>`coalesce(${clusters}, '[]')`,
        workspaces: sql<OrganizationRemoval["workspaces"]>`coalesce(${workspaces}, '[]')`,
      })
      .from(o)
      .where(eq(o.organizationId, organizationId))
    return removal
  }
)

async function organizationImpact(db: Pick<CleanupTransaction, "select">, organizationId: string) {
  const {
    organizations,
    workspaces: w,
    installations: i,
    installationRemovals: r,
    members: m,
    memberRoleAssignments: a,
    roleScopes: roles,
  } = schema
  const activeWorkspaces = db
    .select({ id: w.id, name: w.name, installationId: w.installationId })
    .from(w)
    .where(and(eq(w.organizationId, organizationId), isNull(w.deletedAt)))
  const activeClusters = db
    .select({ id: i.id, name: i.name, clusterUid: i.clusterUid })
    .from(i)
    .leftJoin(r, eq(r.installationId, i.id))
    .where(and(eq(i.organizationId, organizationId), isNull(i.deletedAt), isNull(r.abandonedAt)))
  const adminsQuery = db
    .select({ id: a.memberId })
    .from(a)
    .innerJoin(roles, assignmentRole)
    .where(and(assignmentMember, eq(roles.systemRole, "superadmin")))
  const activeMembers = db
    .select({
      id: m.id,
      userId: m.userId,
      superadmin: sql<boolean>`exists ${adminsQuery}`.as("superadmin"),
    })
    .from(m)
    .where(and(eq(m.organizationId, organizationId), isNull(m.disabledAt)))
  const [scope] = await db
    .select({
      name: organizations.name,
      workspaces: sql<
        { installation_id: string | null }[]
      >`coalesce((SELECT json_agg(w ORDER BY w.id) FROM ${activeWorkspaces} w), '[]')`,
      clusters: sql<
        { id: string }[]
      >`coalesce((SELECT json_agg(i ORDER BY i.id) FROM ${activeClusters} i), '[]')`,
      members: sql<
        { superadmin: boolean }[]
      >`coalesce((SELECT json_agg(m ORDER BY m.id) FROM ${activeMembers} m), '[]')`,
    })
    .from(organizations)
    .where(eq(organizations.id, organizationId))
  if (!scope) return
  const { name, workspaces, clusters, members } = scope
  const admins = members.filter((member) => member.superadmin).length
  const hosted = workspaces.filter((workspace) => !workspace.installation_id).length
  const items: DestructiveImpactItem[] = [
    {
      id: "members",
      group: "Access loss",
      severity: "critical",
      label: count(members.length, "member"),
      context: count(admins, "superadmin"),
      detail: "Everyone except superadmins loses access immediately.",
    },
    {
      id: "workspaces",
      group: "Organization resources",
      severity: "critical",
      label: count(workspaces.length, "workspace"),
      context: hosted + " hosted · " + (workspaces.length - hosted) + " on clusters",
      detail: "All workspaces are deleted.",
    },
    {
      id: "clusters",
      group: "Organization resources",
      severity: "warning",
      label: count(clusters.length, "cluster"),
      detail: "Disconnected clusters must rejoin or be abandoned.",
    },
  ]
  return { name, items, fingerprint: impactFingerprint({ organizationId, ...scope }) }
}

function count(value: number, noun: string) {
  return value + " " + noun + (value === 1 ? "" : "s")
}

export async function getOrganizationDeleteImpact(orgSlug: string) {
  const actor = await organizationActor(orgSlug)
  if (!actor || !(await isActiveSuperadmin(getDB(), actor.organizationId, actor.userId))) return
  return organizationImpact(getDB(), actor.organizationId)
}

/**
 * Deletes an organization with its hosted workspaces and clusters. Superadmins
 * keep their membership, because an offline cluster can only be rejoined or
 * abandoned by one of them. Everyone else loses access at once.
 */
export async function deleteOrganization(orgSlug: string, fingerprint: string) {
  const actor = await organizationActor(orgSlug)
  if (!actor) return { error: "forbidden" as const }
  const { organizationId, userId } = actor

  return withCleanup(async (tx, enqueueCleanup, enqueueOrganization) => {
    if (!(await lockOrganizationForSuperadmin(tx, organizationId, userId))) {
      return { error: "forbidden" as const }
    }
    const organization = await organizationImpact(tx, organizationId)
    if (!organization) return { error: "forbidden" as const }
    if (organization.fingerprint !== fingerprint)
      return { error: "stale-preview" as const, impact: organization }

    // Capture the evidence before workspace cleanup revokes access.
    const { members: m, workspaces: w, installations: i } = schema
    await tx.insert(schema.organizationRemovals).values({
      organizationId,
      requestedBy: userId,
      requestedAt: sql`now()`,
      evidence: sql`jsonb_build_object(
        'members', (SELECT jsonb_agg(jsonb_build_object('id', ${m.id}, 'user_id', ${m.userId}, 'disabled_at', ${m.disabledAt}))
          FROM ${m} WHERE ${m.organizationId} = ${organizationId}),
        'workspaces', (SELECT jsonb_agg(jsonb_build_object('id', ${w.id}, 'name', ${w.name},
            'installation_id', ${w.installationId}, 'deleted_at', ${w.deletedAt}))
          FROM ${w} WHERE ${w.organizationId} = ${organizationId}),
        'clusters', (SELECT jsonb_agg(jsonb_build_object('id', ${i.id}, 'name', ${i.name}, 'cluster_uid', ${i.clusterUid}))
          FROM ${i} WHERE ${i.organizationId} = ${organizationId}))`,
    })

    const workspaces = await tx
      .select({
        id: schema.workspaces.id,
        name: schema.workspaces.name,
        installationId: schema.workspaces.installationId,
      })
      .from(schema.workspaces)
      .where(
        and(
          eq(schema.workspaces.organizationId, organizationId),
          isNull(schema.workspaces.deletedAt)
        )
      )
      .orderBy(asc(schema.workspaces.id))
      .for("update")
    for (const workspace of workspaces) {
      const roleIds = await workspaceRoleIds(tx, organizationId, workspace.id)
      await removeWorkspace(tx, enqueueCleanup, { organizationId, roleIds, userId, workspace })
    }

    const superadmins = tx
      .select({ id: schema.memberRoleAssignments.memberId })
      .from(schema.memberRoleAssignments)
      .innerJoin(schema.roleScopes, assignmentRole)
      .where(
        and(
          eq(schema.memberRoleAssignments.organizationId, organizationId),
          eq(schema.roleScopes.systemRole, "superadmin")
        )
      )
    await tx
      .update(schema.members)
      .set({ disabledAt: sql`now()` })
      .where(
        and(
          eq(schema.members.organizationId, organizationId),
          isNull(schema.members.disabledAt),
          notInArray(schema.members.id, superadmins)
        )
      )
    await tx
      .update(schema.organizationInvitations)
      .set({ status: "canceled" })
      .where(
        and(
          eq(schema.organizationInvitations.organizationId, organizationId),
          eq(schema.organizationInvitations.status, "pending")
        )
      )
    await tx
      .update(schema.socialAdmissionPolicies)
      .set({ enabled: false })
      .where(eq(schema.socialAdmissionPolicies.organizationId, organizationId))
    await tx
      .update(schema.organizationDelegation)
      .set({ enabled: false })
      .where(eq(schema.organizationDelegation.organizationId, organizationId))
    await tx.insert(schema.eventTrailEvents).values({
      action: "organization.delete_requested",
      actorId: userId,
      actorType: "user",
      before: [{ field: "name", value: organization.name }],
      category: "organization",
      id: `event-trail-${randomUUID()}`,
      organizationId,
      result: "succeeded",
      targetId: organizationId,
      targetType: "organization",
    })
    await enqueueOrganization(organizationId)
    return { success: true as const }
  })
}

export async function listWorkspaceRemovals(organizationId: string) {
  const { workspaces: w, workspaceRemovals: r, cleanupRequests: c } = schema
  return getDB()
    .select({ name: w.name, id: w.id, phase: r.phase, problem: r.problem })
    .from(w)
    .innerJoin(r, eq(r.workspaceId, w.id))
    .innerJoin(c, and(eq(c.workspaceId, w.id), eq(c.organizationId, w.organizationId)))
    .where(
      and(
        eq(w.organizationId, organizationId),
        eq(w.state, "deleting"),
        eq(c.operation, "workspace_delete"),
        isNull(c.completedAt)
      )
    )
    .orderBy(desc(c.createdAt))
}
