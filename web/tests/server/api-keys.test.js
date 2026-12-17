import { beforeEach, expect, mock, test } from "bun:test"
import { defaultKeyHasher } from "@better-auth/api-key"
import { drizzle } from "drizzle-orm/bun-sqlite"
import { integer, SQLiteSelectQueryBuilderBase, sqliteTable, text } from "drizzle-orm/sqlite-core"

// SQLite has no row locks and runs one writer at a time, so locking clauses are no-ops here.
SQLiteSelectQueryBuilderBase.prototype.for = function () {
  return this
}

const timestamp = (name) => integer(name, { mode: "timestamp_ms" })
const schema = {
  workspaces: sqliteTable("workspaces", {
    id: text("id"),
    organizationId: text("organization_id"),
    deletedAt: timestamp("deleted_at"),
  }),
  members: sqliteTable("members", {
    id: text("id"),
    organizationId: text("organization_id"),
    userId: text("user_id"),
    disabledAt: timestamp("disabled_at"),
  }),
  agentOwners: sqliteTable("agent_owners", {
    organizationId: text("organization_id"),
    workspaceId: text("workspace_id"),
    agentName: text("agent_name"),
  }),
  apikeys: sqliteTable("apikeys", {
    id: text("id"),
    configId: text("config_id"),
    name: text("name"),
    start: text("start"),
    referenceId: text("reference_id"),
    prefix: text("prefix"),
    key: text("key"),
    enabled: integer("enabled", { mode: "boolean" }),
    rateLimitEnabled: integer("rate_limit_enabled", { mode: "boolean" }),
    requestCount: integer("request_count"),
    expiresAt: timestamp("expires_at"),
    createdAt: timestamp("created_at"),
    updatedAt: timestamp("updated_at"),
  }),
  apiKeyScopes: sqliteTable("api_key_scopes", {
    apiKeyId: text("api_key_id"),
    organizationId: text("organization_id"),
    workspaceId: text("workspace_id"),
    creatorUserId: text("creator_user_id"),
  }),
  apiKeyTargets: sqliteTable("api_key_targets", {
    apiKeyId: text("api_key_id"),
    targetType: text("target_type"),
    agentName: text("agent_name"),
    workflowName: text("workflow_name"),
  }),
  eventTrailEvents: sqliteTable("event_trail_events", {
    id: text("id"),
    organizationId: text("organization_id"),
    workspaceId: text("workspace_id"),
    actorType: text("actor_type"),
    actorId: text("actor_id"),
    targetType: text("target_type"),
    targetId: text("target_id"),
    category: text("category"),
    action: text("action"),
    result: text("result"),
    after: text("after", { mode: "json" }),
  }),
}
const db = drizzle(":memory:")
for (const statement of [
  "CREATE TABLE workspaces (id TEXT, organization_id TEXT, deleted_at INTEGER)",
  "CREATE TABLE members (id TEXT, organization_id TEXT, user_id TEXT, disabled_at INTEGER)",
  "CREATE TABLE agent_owners (organization_id TEXT, workspace_id TEXT, agent_name TEXT)",
  `CREATE TABLE apikeys (id TEXT, config_id TEXT, name TEXT, start TEXT, reference_id TEXT,
    prefix TEXT, key TEXT, enabled INTEGER, rate_limit_enabled INTEGER, request_count INTEGER,
    expires_at INTEGER, created_at INTEGER, updated_at INTEGER)`,
  `CREATE TABLE api_key_scopes (api_key_id TEXT, organization_id TEXT, workspace_id TEXT,
    creator_user_id TEXT)`,
  `CREATE TABLE api_key_targets (api_key_id TEXT, target_type TEXT, agent_name TEXT,
    workflow_name TEXT)`,
  `CREATE TABLE event_trail_events (id TEXT, organization_id TEXT, workspace_id TEXT,
    actor_type TEXT, actor_id TEXT, target_type TEXT, target_id TEXT, category TEXT, action TEXT,
    result TEXT, after TEXT)`,
]) {
  db.run(statement)
}

const creator = { organizationId: "org", userId: "user", userName: "User" }
const gatewayRequests = []
globalThis.fetch = async (url, { headers }) => {
  const { pathname } = new URL(url)
  gatewayRequests.push([pathname, headers.get("Authorization")])
  if (pathname === "/api/workspace/ws") return Response.json({ id: "ws" })
  if (pathname === "/api/agent") {
    return Response.json({ agents: [{ name: "alpha" }, { name: "beta" }], next_page_token: "" })
  }
  if (pathname === "/api/workflow/alpha") return Response.json([{ workflow_name: "build" }])
  if (pathname === "/api/workflow/beta") {
    return Response.json([{ workflow_name: "deploy" }, { workflow_name: "test" }])
  }
  return Response.json({ code: "not_found", message: "Not found" }, { status: 404 })
}

mock.module("server-only", () => ({}))
mock.module("next/cache", () => ({ cacheTag() {}, cacheLife() {}, updateTag() {} }))
mock.module("next/headers", () => ({ headers: async () => new Headers() }))
mock.module("@/db", () => ({ getDB: () => db, schema }))
mock.module("@/lib/auth", () => ({ getAuthSession: async () => ({ user: { id: "user" } }) }))
mock.module("@/lib/gateway/server-base-url", () => ({
  serverGatewayBaseURL: () => "https://gateway.test",
}))
mock.module("@/lib/gateway/auth", () => ({
  currentGatewayAuthContext: async () => ({ ...creator, sessionId: "session" }),
  currentGatewayAuthToken: async (workspace) => `session-${workspace ?? "org"}`,
  privateGatewayAuthToken: async (workspace) => `private-${workspace ?? "org"}`,
  getGatewayAuthToken: async (organizationId, userId, _, workspace) =>
    `${organizationId}-${userId}-${workspace ?? "org"}`,
}))

const { createAPIKeyFormAction } = await import("@/features/api-keys/actions")
const { createAPIKey } = await import("@/data/api-keys")

beforeEach(() => {
  for (const table of Object.values(schema)) db.delete(table).run()
  db.insert(schema.workspaces).values({ id: "ws", organizationId: "org" }).run()
  db.insert(schema.members).values({ id: "member", organizationId: "org", userId: "user" }).run()
  db.insert(schema.agentOwners)
    .values(
      ["alpha", "beta"].map((agentName) => ({
        organizationId: "org",
        workspaceId: "ws",
        agentName,
      }))
    )
    .run()
  gatewayRequests.length = 0
})

function createdKeys() {
  return {
    apikeys: db.select().from(schema.apikeys).all(),
    scopes: db.select().from(schema.apiKeyScopes).all(),
    targets: db.select().from(schema.apiKeyTargets).all(),
    events: db.select().from(schema.eventTrailEvents).all(),
  }
}

test("an OpenCode key covering several Agents stores only the hash and records the creation", async () => {
  const result = await createAPIKeyFormAction(
    { workspaceId: "ws" },
    {
      type: "agent",
      name: "Laptop",
      expiresInDays: "none",
      agentNames: ["beta", "alpha", "beta"],
      workflows: [],
    }
  )

  expect(result.error).toBeUndefined()
  expect(result.key.secret).toMatch(/^opk_[A-Za-z]{64}$/)
  const { apikeys, scopes, targets, events } = createdKeys()
  expect(apikeys).toEqual([
    expect.objectContaining({
      id: result.key.id,
      configId: "opencode",
      name: "Laptop",
      prefix: "opk_",
      start: result.key.secret.slice(0, 10),
      key: await defaultKeyHasher(result.key.secret),
      referenceId: "org",
      enabled: true,
      expiresAt: null,
    }),
  ])
  expect(scopes).toEqual([
    { apiKeyId: result.key.id, organizationId: "org", workspaceId: "ws", creatorUserId: "user" },
  ])
  expect(
    targets
      .map(({ agentName, targetType, workflowName }) => [agentName, targetType, workflowName])
      .toSorted()
  ).toEqual([
    ["alpha", "agent", ""],
    ["beta", "agent", ""],
  ])
  expect(events).toEqual([
    expect.objectContaining({
      action: "api_key.create",
      actorId: "user",
      targetId: result.key.id,
      workspaceId: "ws",
      after: [
        { field: "name", value: "Laptop" },
        { field: "state", value: "active" },
      ],
    }),
  ])
})

test("a webhook key can start workflows on several Agents", async () => {
  const result = await createAPIKeyFormAction(
    { workspaceId: "ws" },
    {
      type: "webhook",
      name: "CI",
      expiresInDays: "30",
      agentNames: [],
      workflows: [
        { agentName: "beta", workflowName: "test" },
        { agentName: "alpha", workflowName: "build" },
        { agentName: "beta", workflowName: "deploy" },
      ],
    }
  )

  expect(result.key.secret).toMatch(/^whk_[A-Za-z]{64}$/)
  const { apikeys, targets } = createdKeys()
  expect(apikeys[0]).toMatchObject({ configId: "webhook", prefix: "whk_" })
  const days = (apikeys[0].expiresAt - apikeys[0].createdAt) / 86_400_000
  expect(days).toBe(30)
  expect(
    targets
      .map(({ agentName, targetType, workflowName }) => [agentName, targetType, workflowName])
      .toSorted()
  ).toEqual([
    ["alpha", "workflow", "build"],
    ["beta", "workflow", "deploy"],
    ["beta", "workflow", "test"],
  ])
})

test("targets the creator cannot reach are refused without creating a key", async () => {
  const create = (input) =>
    createAPIKeyFormAction(
      { workspaceId: "ws" },
      { name: "Refused", expiresInDays: "none", agentNames: [], workflows: [], ...input }
    )

  expect(await create({ type: "agent", agentNames: ["alpha", "gamma"] })).toEqual({
    error: { code: "INVALID_FORM", message: "Agent gamma is not accessible." },
  })
  expect(
    await create({ type: "webhook", workflows: [{ agentName: "gamma", workflowName: "build" }] })
  ).toEqual({ error: { code: "INVALID_FORM", message: "A selected workflow is not accessible." } })
  expect(
    await create({ type: "webhook", workflows: [{ agentName: "alpha", workflowName: "deploy" }] })
  ).toEqual({
    error: { code: "INVALID_FORM", message: "Workflow alpha/deploy is not accessible." },
  })
  expect(createdKeys().apikeys).toEqual([])
})

test("a creator without an active Membership gets no key, even without a session form", async () => {
  db.update(schema.members).set({ disabledAt: new Date() }).run()

  const result = await createAPIKey(creator, "ws", {
    type: "agent",
    name: "Phone",
    expiresInDays: "7",
    agentNames: ["alpha"],
  })

  expect(result).toEqual({
    error: { code: "API_KEY_CREATE_FAILED", message: "Failed to create API key." },
  })
  expect(createdKeys().apikeys).toEqual([])
  expect(new Set(gatewayRequests.map(([, authorization]) => authorization))).toEqual(
    new Set(["Bearer org-user-org", "Bearer org-user-ws"])
  )
})
