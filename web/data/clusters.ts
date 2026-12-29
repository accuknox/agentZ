import "server-only"

import { randomUUID } from "node:crypto"
import { and, eq, isNull, sql } from "drizzle-orm"
import { cache } from "react"
import { z } from "zod"
import { serverCall } from "@/data/gateway"
import {
  ensureActiveTenant,
  lockOrganizationForSuperadmin,
  organizationActor,
} from "@/data/organizations"
import { getOrganizationRemoval } from "@/data/retirement"
import { getDB, schema } from "@/db"
import {
  getCluster as getGatewayCluster,
  getTenant,
  listClusters as listGatewayClusters,
} from "@/lib/gateway/client"

const { installations } = schema

export async function hasClusters(organizationId: string) {
  const rows = await getDB()
    .select({ id: installations.id })
    .from(installations)
    .where(and(eq(installations.organizationId, organizationId), isNull(installations.deletedAt)))
    .limit(1)
  return rows.length > 0
}

export async function canRegisterCluster(orgSlug: string) {
  const actor = await organizationActor(orgSlug)
  if (!actor) return
  const [tenant, removal] = await Promise.all([
    ensureActiveTenant(actor.organizationId),
    getOrganizationRemoval(actor.organizationId),
  ])
  return tenant?.data?.byoc_enabled === true && !removal
}

export async function getClusterAddresses(orgSlug: string) {
  const actor = await organizationActor(orgSlug)
  if (!actor) return []
  const tenant = await ensureActiveTenant(actor.organizationId)
  return tenant?.data?.cluster_addresses ?? []
}

export async function listClusters(orgSlug: string) {
  const actor = await organizationActor(orgSlug)
  if (!actor) return
  const [canRegister, clusters] = await Promise.all([
    canRegisterCluster(orgSlug),
    listGatewayClusters(serverCall(undefined, actor.organizationId)),
  ])
  if (clusters.error) return { error: clusters.error }
  return {
    organizationId: actor.organizationId,
    canRegister: canRegister === true,
    clusters: clusters.data.clusters,
  }
}

export const getCluster = cache(async (orgSlug: string, clusterId: string) => {
  const actor = await organizationActor(orgSlug)
  if (!actor) return
  if (!z.uuid().safeParse(clusterId).success) return null
  const { data, error, response } = await getGatewayCluster({
    ...serverCall(undefined, actor.organizationId),
    path: { clusterId },
  })
  if (response?.status === 404) return null
  return error ? { error } : { organizationId: actor.organizationId, cluster: data }
})

/** The caller keeps the same ID across retries, so a lost response never reserves twice. */
export async function reserveCluster(orgSlug: string, input: { id: string; name: string }) {
  const actor = await organizationActor(orgSlug, false)
  if (!actor) return { error: "forbidden" as const }
  const tenant = await getTenant(serverCall(undefined, actor.organizationId))

  return getDB().transaction(async (tx) => {
    const audit = (result: typeof schema.eventTrailEvents.$inferInsert.result) =>
      tx.insert(schema.eventTrailEvents).values({
        action: "cluster.reserve",
        actorId: actor.userId,
        actorType: "user",
        after: [{ field: "name", value: input.name }],
        category: "cluster",
        id: `event-trail-${randomUUID()}`,
        organizationId: actor.organizationId,
        result,
        targetId: input.id,
        targetType: "cluster",
      })
    const findClaim = () =>
      tx
        .select({
          id: installations.id,
          name: installations.name,
          organizationId: installations.organizationId,
        })
        .from(installations)
        .where(eq(installations.id, input.id))
        .limit(1)

    if (!(await lockOrganizationForSuperadmin(tx, actor.organizationId, actor.userId))) {
      await audit("denied")
      return { error: "forbidden" as const }
    }

    let [claim] = await findClaim()
    if (!claim) {
      if (tenant.error) {
        await audit("failed")
        return { error: "tenant" as const, message: tenant.error.message }
      }
      if (!tenant.data.byoc_enabled) {
        await audit("denied")
        return { error: "disabled" as const }
      }
      const [reserved] = await tx
        .insert(installations)
        .values({ id: input.id, name: input.name, organizationId: actor.organizationId })
        .onConflictDoNothing()
        .returning({ id: installations.id })
      if (reserved) {
        await tx.execute(
          sql`select pg_notify('agentz_cluster_health', ${"org/" + actor.organizationId})`
        )
        await audit("succeeded")
        return { id: reserved.id }
      }
      // Another organization may have committed this identity after the first read.
      ;[claim] = await findClaim()
    }
    if (claim?.organizationId === actor.organizationId && claim.name === input.name) {
      return { id: claim.id }
    }

    await audit("failed")
    if (!claim) return { error: "name-taken" as const }
    if (claim.organizationId !== actor.organizationId) return { error: "unavailable" as const }
    return { error: "already-reserved" as const, name: claim.name }
  })
}
