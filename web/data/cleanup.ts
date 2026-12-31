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
  const jobs = (river ??= new Client(new PgDriver(pool)))
  // Drizzle and River must use the same checked-out connection until commit.
  const connection = await pool.connect()
  try {
    return await drizzle(connection).transaction(async (tx) => {
      async function enqueueCleanup({ installationId, ...request }: CleanupRequest) {
        const id = `cleanup-${randomUUID()}`
        const args = {
          organization_id: request.organizationId,
          request_id: id,
          installation_id: installationId ?? undefined,
        }
        const { job } = await jobs.insert(cleanup, args, {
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
        await jobs.insert(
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
