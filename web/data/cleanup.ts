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
  schema: z.strictObject({ organization_id: z.string(), request_id: z.string() }),
})

type CleanupRequest = Pick<
  typeof schema.cleanupRequests.$inferInsert,
  "organizationId" | "payload" | "targetId" | "targetType" | "workspaceId"
>

let river: InsertClient<PoolClient> | undefined

export async function withCleanup<T>(
  change: (
    tx: NodePgDatabase,
    enqueueCleanup: (request: CleanupRequest) => Promise<string>
  ) => Promise<T>
) {
  const pool = getDB().$client
  // Drizzle and River must use the same checked-out connection until commit.
  const connection = await pool.connect()
  try {
    return await drizzle(connection).transaction(async (tx) => {
      async function enqueueCleanup(request: CleanupRequest) {
        const id = `cleanup-${randomUUID()}`
        river ??= new Client(new PgDriver(pool))
        const args = { organization_id: request.organizationId, request_id: id }
        const { job } = await river.insert(cleanup, args, { tx: connection })
        await tx.insert(schema.cleanupRequests).values({
          ...request,
          id,
          jobId: job.id,
          operation: request.payload.operation,
        })
        return id
      }
      return change(tx, enqueueCleanup)
    })
  } finally {
    connection.release()
  }
}
