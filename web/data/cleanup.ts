import "server-only"
import { randomUUID } from "node:crypto"
import { PgDriver } from "@riverqueue/driver-pg"
import { drizzle, type NodePgDatabase } from "drizzle-orm/node-postgres"
import type { PoolClient } from "pg"
import { Client, defineJob, type InsertClient } from "riverqueue"
import { z } from "zod"
import { getDB, schema } from "@/db"

const cleanup = defineJob({
  kind: "cleanup_request",
  defaults: { queue: "cleanup", maxAttempts: 8 },
  schema: z.strictObject({
    organization_id: z.string(),
    request_id: z.string(),
    installation_id: z.uuid().optional(),
  }),
})

type CleanupRequest = Pick<
  typeof schema.cleanupRequests.$inferInsert,
  "organizationId" | "payload" | "targetId" | "targetType" | "workspaceId"
> & { installationId?: string | null }

const retireOrganization = defineJob({
  kind: "retire_organization",
  defaults: { queue: "cleanup", maxAttempts: 25 },
  schema: z.strictObject({ organization_id: z.string() }),
})

export type CleanupTransaction = NodePgDatabase
export type EnqueueCleanup = (request: CleanupRequest) => Promise<string>

let river: InsertClient<PoolClient> | undefined

export async function withCleanup<T>(
  change: (
    tx: CleanupTransaction,
    enqueueCleanup: EnqueueCleanup,
    enqueueOrganization: (organizationId: string) => Promise<void>
  ) => Promise<T>
) {
  const pool = getDB().$client
  // Drizzle and River must use the same checked-out connection until commit.
  const connection = await pool.connect()
  try {
    return await drizzle(connection).transaction(async (tx) => {
      async function enqueueCleanup({ installationId, ...request }: CleanupRequest) {
        const id = `cleanup-${randomUUID()}`
        river ??= new Client(new PgDriver(pool))
        const args = {
          organization_id: request.organizationId,
          request_id: id,
          installation_id: installationId ?? undefined,
        }
        const { job } = await river.insert(cleanup, args, {
          tx: connection,
          queue: installationId ? "clusters" : "cleanup",
        })
        await tx.insert(schema.cleanupRequests).values({
          ...request,
          id,
          jobId: job.id,
          operation: request.payload.operation,
        })
        return id
      }
      async function enqueueOrganization(organizationId: string) {
        river ??= new Client(new PgDriver(pool))
        await river.insert(
          retireOrganization,
          { organization_id: organizationId },
          { tx: connection }
        )
      }
      return change(tx, enqueueCleanup, enqueueOrganization)
    })
  } finally {
    connection.release()
  }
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
