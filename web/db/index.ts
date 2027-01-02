import "dotenv/config"
import { sql } from "drizzle-orm"
import { drizzle } from "drizzle-orm/node-postgres"
import * as schema from "@/db/schema"
import { getEnv } from "@/lib/env"

export { schema }

let db: ReturnType<typeof drizzle> | undefined
let lockDB: ReturnType<typeof drizzle> | undefined

/**
 * getDB opens the shared database client lazily so builds can import modules
 * without requiring runtime-only secrets.
 */
export function getDB() {
  db ??= drizzle(getEnv().DATABASE_URL, { schema })
  return db
}

/**
 * withAdvisoryLock runs work for one key at a time across all replicas. Locks
 * use their own single connection. On the shared pool, waiting callers could
 * take every connection and leave none for the lock holder's work.
 */
export async function withAdvisoryLock<T>(key: string, work: () => Promise<T>) {
  lockDB ??= drizzle({ connection: { connectionString: getEnv().DATABASE_URL, max: 1 } })
  return lockDB.transaction(async (tx) => {
    await tx.execute(sql`SELECT pg_advisory_xact_lock(hashtextextended(${key}, 0))`)
    return work()
  })
}
