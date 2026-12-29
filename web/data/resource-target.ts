import "server-only"

import { headers } from "next/headers"
import { after } from "next/server"
import { and, asc, eq, isNull, sql } from "drizzle-orm"
import { getDB, schema } from "@/db"
import { serverCall } from "@/data/gateway"
import { getAuthSession } from "@/lib/auth"
import { listUnavailableClusterFeatures, type ClusterFeature } from "@/lib/gateway/client"
import { hostedTarget } from "@/lib/resource-target"

const { installations, installationRemovals, lastAccessibleContexts: contexts } = schema

export type ResourceCluster = { id: string; name: string; readOnly?: boolean }

type ResourceTarget = {
  clusters: ResourceCluster[]
  cluster?: ResourceCluster
  /** Features the chosen cluster's version of AgentZ cannot serve. */
  unavailable: ClusterFeature[]
}

/**
 * The cluster an organization's resource page shows. A link names one explicitly.
 * Otherwise the page opens on the last one this person chose. Returns undefined
 * when the link names a cluster the organization does not have.
 */
export async function resolveResourceTarget(
  organization: { id: string; slug: string },
  requested: string | string[] | undefined
): Promise<ResourceTarget | undefined> {
  const auth = await getAuthSession()
  if (!auth) return
  const userId = auth.session.user.id
  const db = getDB()
  const [records, [remembered]] = await Promise.all([
    db
      .select({
        id: installations.id,
        name: installations.name,
        readOnly: sql<boolean>`${installationRemovals.installationId} IS NOT NULL`,
      })
      .from(installations)
      .leftJoin(installationRemovals, eq(installationRemovals.installationId, installations.id))
      .where(
        and(eq(installations.organizationId, organization.id), isNull(installations.deletedAt))
      )
      .orderBy(asc(sql`lower(${installations.name})`)),
    db
      .select({ id: contexts.installationId })
      .from(contexts)
      .where(and(eq(contexts.userId, userId), eq(contexts.organizationId, organization.id)))
      .limit(1),
  ])
  // Direct links can still inspect a pending or abandoned installation.
  const clusters = records.filter(({ id, readOnly }) => !readOnly || id === requested)
  const describe = async (cluster?: ResourceCluster) => {
    if (!cluster) return { clusters, cluster, unavailable: [] }
    const { data } = await listUnavailableClusterFeatures({
      ...serverCall(undefined, organization.id),
      path: { clusterId: cluster.id },
    })
    return { clusters, cluster, unavailable: data ?? [] }
  }
  if (requested === undefined) {
    return describe(clusters.find(({ id }) => id === remembered?.id))
  }
  const cluster = clusters.find(({ id }) => id === requested)
  if (!cluster && requested !== hostedTarget) return
  const installationId = cluster?.id ?? null
  const request = await headers()
  const prefetch = request.has("next-router-prefetch") || request.get("purpose") === "prefetch"
  if (!cluster?.readOnly && installationId !== (remembered?.id ?? null) && !prefetch) {
    after(() =>
      db
        .insert(contexts)
        .values({
          userId,
          organizationId: organization.id,
          route: `/orgs/${organization.slug}`,
          installationId,
        })
        .onConflictDoUpdate({
          target: [contexts.userId, contexts.organizationId],
          // The visit time orders routes, so choosing a cluster must not change it.
          set: { installationId, updatedAt: sql`${contexts.updatedAt}` },
        })
    )
  }
  return describe(cluster)
}
