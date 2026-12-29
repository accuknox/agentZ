import "server-only"

import { randomUUID } from "node:crypto"
import dayjs from "dayjs"
import { and, asc, eq, isNull, notInArray, sql } from "drizzle-orm"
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
    const { rows } = await getDB().$client.query<OrganizationRemoval>(
      `SELECT to_json(o.requested_at) AS "requestedAt", to_json(o.completed_at) AS "completedAt", o.problem,
         coalesce((SELECT json_agg(json_build_object('id', i.id, 'name', i.name, 'problem', coalesce(r.problem, ''),
             'outcome', CASE WHEN r.completed_at IS NOT NULL THEN 'deleted'
               WHEN r.abandoned_at IS NOT NULL THEN 'unverified' ELSE 'pending' END) ORDER BY lower(i.name))
           FROM installations i LEFT JOIN installation_removals r ON r.installation_id = i.id
           WHERE i.organization_id = o.organization_id), '[]') AS clusters,
         coalesce((SELECT json_agg(json_build_object('id', w.id, 'name', w.name, 'problem', coalesce(r.problem, ''),
             'phase', coalesce(r.phase,'requested'), 'outcome', CASE WHEN c.completed_at IS NOT NULL THEN 'deleted'
               WHEN r.phase = 'abandoned' THEN 'unverified' ELSE 'pending' END) ORDER BY lower(w.name))
           FROM workspaces w
           JOIN cleanup_requests c ON c.workspace_id = w.id AND c.operation = 'workspace_delete'
           LEFT JOIN workspace_removals r ON r.workspace_id = w.id
           WHERE w.organization_id = o.organization_id AND w.deleted_at >= o.requested_at), '[]') AS workspaces
       FROM organization_removals o WHERE o.organization_id = $1`,
      [organizationId]
    )
    return rows[0]
  }
)

async function organizationImpact(db: Pick<CleanupTransaction, "execute">, organizationId: string) {
  const {
    rows: [scope],
  } = await db.execute<{
    name: string
    workspaces: { id: string; name: string; installation_id: string | null }[]
    clusters: { id: string; name: string; cluster_uid: string | null }[]
    members: { id: string; user_id: string; superadmin: boolean }[]
  }>(sql`
    SELECT o.name,
      coalesce((SELECT json_agg(w ORDER BY w.id) FROM (
        SELECT id, name, installation_id FROM workspaces WHERE organization_id=o.id AND deleted_at IS NULL
      ) w), '[]') AS workspaces,
      coalesce((SELECT json_agg(i ORDER BY i.id) FROM (
        SELECT i.id, i.name, i.cluster_uid FROM installations i
        LEFT JOIN installation_removals r ON r.installation_id=i.id
        WHERE i.organization_id=o.id AND r.completed_at IS NULL AND r.abandoned_at IS NULL
      ) i), '[]') AS clusters,
      coalesce((SELECT json_agg(m ORDER BY m.id) FROM (
        SELECT m.id, m.user_id, EXISTS (
          SELECT FROM member_role_assignments a JOIN role_scopes s
            ON s.organization_id=a.organization_id AND s.role_id=a.role_id
          WHERE a.member_id=m.id AND a.organization_id=m.organization_id AND s.system_role='superadmin'
        ) AS superadmin
        FROM members m WHERE m.organization_id=o.id AND m.disabled_at IS NULL
      ) m), '[]') AS members
    FROM organizations o WHERE o.id=${organizationId}
  `)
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

    // Taken first, so every workspace below was deleted by this request.
    await tx.execute(sql`
      INSERT INTO organization_removals (organization_id, requested_by, requested_at, evidence)
      SELECT ${organizationId}, ${userId}, now(), jsonb_build_object(
        'members', (SELECT jsonb_agg(jsonb_build_object('id', m.id, 'user_id', m.user_id, 'disabled_at', m.disabled_at))
          FROM members m WHERE m.organization_id = ${organizationId}),
        'workspaces', (SELECT jsonb_agg(jsonb_build_object('id', w.id, 'name', w.name,
            'installation_id', w.installation_id, 'deleted_at', w.deleted_at))
          FROM workspaces w WHERE w.organization_id = ${organizationId}),
        'clusters', (SELECT jsonb_agg(jsonb_build_object('id', i.id, 'name', i.name, 'cluster_uid', i.cluster_uid))
          FROM installations i WHERE i.organization_id = ${organizationId}))`)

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
      .innerJoin(
        schema.roleScopes,
        eq(schema.roleScopes.roleId, schema.memberRoleAssignments.roleId)
      )
      .where(
        and(
          eq(schema.memberRoleAssignments.organizationId, organizationId),
          eq(schema.roleScopes.systemRole, "superadmin")
        )
      )
    await tx
      .update(schema.members)
      .set({ disabledAt: dayjs().toDate() })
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
  const { rows } = await getDB().$client.query<{
    name: string
    id: string
    phase: string
    problem: string
  }>(
    `SELECT w.name, w.id, r.phase, r.problem
     FROM workspaces w JOIN workspace_removals r ON r.workspace_id = w.id
     JOIN cleanup_requests c ON c.workspace_id = w.id AND c.organization_id = w.organization_id
     WHERE w.organization_id = $1 AND w.state = 'deleting'
       AND c.operation = 'workspace_delete' AND c.completed_at IS NULL
     ORDER BY c.created_at DESC`,
    [organizationId]
  )
  return rows
}
