import { beforeEach, expect, mock, test } from "bun:test"
import { drizzle } from "drizzle-orm/bun-sqlite"
import { integer, sqliteTable, text } from "drizzle-orm/sqlite-core"

const db = drizzle(":memory:")
const userPreferences = sqliteTable("preferences", {
  userId: text().primaryKey(),
  theme: text().default("system"),
  followUpBehavior: text().default("steer"),
  hideAllScrollbars: integer({ mode: "boolean" }).default(false),
  showTourButton: integer({ mode: "boolean" }).default(true),
  showReasoningAndTools: integer({ mode: "boolean" }).default(true),
  updateSandbox: integer({ mode: "boolean" }).default(false),
  updatedAt: integer({ mode: "timestamp" }),
})
db.run(`CREATE TABLE preferences (
  userId TEXT PRIMARY KEY, theme TEXT, followUpBehavior TEXT, hideAllScrollbars INTEGER,
  showTourButton INTEGER, showReasoningAndTools INTEGER, updateSandbox INTEGER, updatedAt INTEGER
)`)

mock.module("server-only", () => ({}))
mock.module("next/cache", () => ({ updateTag() {}, refresh() {}, cacheLife() {}, cacheTag() {} }))
mock.module("@/lib/auth", () => ({
  getAuthSession: async () => ({ session: { user: { id: "user" } } }),
}))
mock.module("@/db", () => ({ getDB: () => db, schema: { userPreferences } }))

const { savePreferenceAction } = await import("@/features/preferences/actions")
beforeEach(() => db.run("DELETE FROM preferences"))

test("independent saves preserve other preferences and return the latest values", async () => {
  const first = await savePreferenceAction({ hideAllScrollbars: true })
  expect(first).toMatchObject({ hideAllScrollbars: true, showTourButton: true })
  const second = await savePreferenceAction({ showTourButton: false })
  expect(second).toEqual({ ...first, showTourButton: false })
  expect(await savePreferenceAction({ showTourButton: false })).toEqual(second)
  expect(await savePreferenceAction({ hideAllScrollbars: false })).toEqual({
    ...second,
    hideAllScrollbars: false,
  })
})

test("invalid or stale whole-form submissions cannot write preferences", async () => {
  for (const change of [
    {},
    { userId: "other" },
    { theme: "bad" },
    { theme: "light", showTourButton: true },
  ]) {
    expect(await savePreferenceAction(change)).toBeNull()
  }
  expect(db.select().from(userPreferences).all()).toEqual([])
})

test("a failed write returns no database details and can be retried", async () => {
  db.run(`CREATE TRIGGER reject_write BEFORE INSERT ON preferences
    BEGIN SELECT RAISE(ABORT, 'internal database detail'); END`)
  try {
    expect(await savePreferenceAction({ theme: "dark" })).toBeNull()
  } finally {
    db.run("DROP TRIGGER reject_write")
  }
  expect(await savePreferenceAction({ theme: "dark" })).toMatchObject({ theme: "dark" })
})
