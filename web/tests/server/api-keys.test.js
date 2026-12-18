import { beforeEach, expect, mock, test } from "bun:test"
import { defaultKeyHasher } from "@better-auth/api-key"
import { eq } from "drizzle-orm"
import { drizzle } from "drizzle-orm/bun-sqlite"
import { integer, SQLiteSelectQueryBuilderBase, sqliteTable, text } from "drizzle-orm/sqlite-core"

// SQLite has no row locks and runs one writer at a time, so locking clauses are no-ops here.
SQLiteSelectQueryBuilderBase.prototype.for = function () {
  return this
}

const timestamp = (name) => integer(name, { mode: "timestamp_ms" })
const schema = {
  users: sqliteTable("users", {
    id: text("id"),
    name: text("name"),
    email: text("email"),
    image: text("image"),
  }),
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
  memberRoleAssignments: sqliteTable("member_role_assignments", {
    memberId: text("member_id"),
    organizationId: text("organization_id"),
    roleId: text("role_id"),
  }),
  roleScopes: sqliteTable("role_scopes", {
    roleId: text("role_id"),
    organizationId: text("organization_id"),
    workspaceId: text("workspace_id"),
    systemRole: text("system_role"),
    immutable: integer("immutable", { mode: "boolean" }),
  }),
  agentOwners: sqliteTable("agent_owners", {
    organizationId: text("organization_id"),
    workspaceId: text("workspace_id"),
    agentName: text("agent_name"),
  }),
  openCodePairings: sqliteTable("opencode_pairings", {
    codeHash: text("code_hash").primaryKey(),
    creatorUserId: text("creator_user_id"),
    organizationId: text("organization_id"),
    workspaceId: text("workspace_id"),
    agentName: text("agent_name"),
    keyName: text("key_name"),
    expiresInDays: text("expires_in_days"),
    expiresAt: timestamp("expires_at"),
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
    revokedAt: timestamp("revoked_at"),
    revokedReason: text("revoked_reason"),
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
    before: text("before", { mode: "json" }),
    after: text("after", { mode: "json" }),
  }),
}
const db = drizzle(":memory:")
for (const statement of [
  "CREATE TABLE users (id TEXT, name TEXT, email TEXT, image TEXT)",
  "CREATE TABLE workspaces (id TEXT, organization_id TEXT, deleted_at INTEGER)",
  "CREATE TABLE members (id TEXT, organization_id TEXT, user_id TEXT, disabled_at INTEGER)",
  "CREATE TABLE member_role_assignments (member_id TEXT, organization_id TEXT, role_id TEXT)",
  `CREATE TABLE role_scopes (role_id TEXT, organization_id TEXT, workspace_id TEXT, system_role TEXT,
    immutable INTEGER)`,
  "CREATE TABLE agent_owners (organization_id TEXT, workspace_id TEXT, agent_name TEXT)",
  `CREATE TABLE opencode_pairings (code_hash TEXT PRIMARY KEY, creator_user_id TEXT,
    organization_id TEXT, workspace_id TEXT, agent_name TEXT, key_name TEXT, expires_in_days TEXT,
    expires_at INTEGER)`,
  `CREATE TABLE apikeys (id TEXT, config_id TEXT, name TEXT, start TEXT, reference_id TEXT,
    prefix TEXT, key TEXT, enabled INTEGER, rate_limit_enabled INTEGER, request_count INTEGER,
    expires_at INTEGER, created_at INTEGER, updated_at INTEGER)`,
  `CREATE TABLE api_key_scopes (api_key_id TEXT, organization_id TEXT, workspace_id TEXT,
    creator_user_id TEXT, revoked_at INTEGER, revoked_reason TEXT)`,
  `CREATE TABLE api_key_targets (api_key_id TEXT, target_type TEXT, agent_name TEXT,
    workflow_name TEXT)`,
  `CREATE TABLE event_trail_events (id TEXT, organization_id TEXT, workspace_id TEXT,
    actor_type TEXT, actor_id TEXT, target_type TEXT, target_id TEXT, category TEXT, action TEXT,
    result TEXT, before TEXT, after TEXT)`,
]) {
  db.run(statement)
}

// bun-sqlite commits an async transaction at its first await, so run each one to completion in
// turn, as Postgres row locks would, and roll it back on failure.
let transactions = Promise.resolve()
db.transaction = (callback) => {
  const run = transactions.then(async () => {
    db.run("BEGIN")
    try {
      const result = await callback(db)
      db.run("COMMIT")
      return result
    } catch (error) {
      db.run("ROLLBACK")
      throw error
    }
  })
  transactions = run.catch(() => {})
  return run
}

const creator = { organizationId: "org", userId: "user", userName: "User" }
const gatewayRequests = []
const webhookRuns = new Map()
globalThis.fetch = async (url, { headers }) => {
  const { pathname, searchParams } = new URL(url)
  gatewayRequests.push([pathname, headers.get("Authorization")])
  if (pathname === "/api/workspace/ws") return Response.json({ id: "ws" })
  if (pathname === "/api/agent") {
    return Response.json({ agents: [{ name: "alpha" }, { name: "beta" }], next_page_token: "" })
  }
  if (pathname.endsWith("/webhook")) {
    const runs = webhookRuns.get(`${pathname}/${searchParams.get("workflow_name")}`) ?? []
    if (runs instanceof Response) return runs
    const offset = Number(searchParams.get("page_token"))
    return Response.json({
      webhook_triggers: runs.slice(offset, offset + 1),
      next_page_token: offset + 1 < runs.length ? String(offset + 1) : "",
    })
  }
  if (pathname === "/api/workflow/alpha") return Response.json([{ workflow_name: "build" }])
  if (pathname === "/api/workflow/beta") {
    return Response.json([{ workflow_name: "deploy" }, { workflow_name: "test" }])
  }
  return Response.json({ code: "not_found", message: "Not found" }, { status: 404 })
}

const env = { OPENCODE_BASE_URL: "https://opencode.test/" }
mock.module("@/lib/env", () => ({ getEnv: () => env }))
mock.module("server-only", () => ({}))
const revalidateTag = mock()
mock.module("next/cache", () => ({ cacheTag() {}, cacheLife() {}, updateTag() {}, revalidateTag }))
mock.module("next/headers", () => ({ headers: async () => new Headers() }))
mock.module("@/db", () => ({ getDB: () => db, schema }))
mock.module("@/lib/auth", () => ({
  getAuth: () => ({}),
  getAuthSession: async () => ({ user: { id: "user" } }),
}))
mock.module("@/lib/gateway/server-base-url", () => ({
  serverGatewayBaseURL: () => "https://gateway.test",
}))
mock.module("@/lib/gateway/auth", () => ({
  currentGatewayAuthContext: async () => ({ ...creator, sessionId: "session" }),
  privateGatewayAuthContext: async () => creator,
  currentGatewayAuthToken: async (workspace) => `session-${workspace ?? "org"}`,
  privateGatewayAuthToken: async (workspace) => `private-${workspace ?? "org"}`,
  getGatewayAuthToken: async (organizationId, userId, _, workspace) =>
    `${organizationId}-${userId}-${workspace ?? "org"}`,
}))

const { createAPIKeyFormAction, revokeAPIKeyFormAction, setAPIKeyTargetsAction } =
  await import("@/features/api-keys/actions")
const { createOpenCodePairingAction, openCodePairingRedeemedAction } =
  await import("@/features/api-keys/pairing")
const { GET } = await import("@/app/auth/connect/[code]/route")
const { createAPIKey } = await import("@/data/api-keys")
const { listOpenCodeAPIKeysCachedQuery, listWebhookAPIKeysCachedQuery } =
  await import("@/data/api-key.queries")

beforeEach(() => {
  for (const table of Object.values(schema)) db.delete(table).run()
  db.insert(schema.users)
    .values([
      { id: "user", name: "User", email: "user@example.com" },
      { id: "other", name: "Other", email: "other@example.com" },
    ])
    .run()
  db.insert(schema.workspaces).values({ id: "ws", organizationId: "org" }).run()
  db.insert(schema.members)
    .values([
      { id: "member", organizationId: "org", userId: "user" },
      { id: "other-member", organizationId: "org", userId: "other" },
    ])
    .run()
  db.insert(schema.agentOwners)
    .values(
      ["alpha", "beta"].map((agentName) => ({
        organizationId: "org",
        workspaceId: "ws",
        agentName,
      }))
    )
    .run()
  webhookRuns.clear()
  revalidateTag.mockClear()
  gatewayRequests.length = 0
})

async function createKey(input) {
  const result = await createAPIKey(creator, "ws", {
    name: "Laptop",
    expiresInDays: "none",
    ...input,
  })
  if (result.error) throw new Error(result.error.message)
  return result.key
}

function revoke(keyID) {
  const formData = new FormData()
  formData.set("keyID", keyID)
  return revokeAPIKeyFormAction({}, formData)
}

function makeSuperadmin(memberId = "member", organizationId = "org") {
  db.insert(schema.roleScopes)
    .values({ roleId: "superadmin", organizationId, systemRole: "superadmin", immutable: true })
    .run()
  db.insert(schema.memberRoleAssignments)
    .values({ memberId, organizationId, roleId: "superadmin" })
    .run()
}

async function createKeyFor(userID, input) {
  const key = await createKey(input)
  db.update(schema.apiKeyScopes)
    .set({ creatorUserId: userID })
    .where(eq(schema.apiKeyScopes.apiKeyId, key.id))
    .run()
  return key
}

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
    {
      apiKeyId: result.key.id,
      organizationId: "org",
      workspaceId: "ws",
      creatorUserId: "user",
      revokedAt: null,
      revokedReason: null,
    },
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

  const lastTriggeredAt = "2026-03-30T12:23:00Z"
  webhookRuns.set("/api/workflow/beta/webhook/deploy", [
    { workflow_name: "deploy", api_key_id: "deleted", last_triggered_at: "2026-03-31T12:23:00Z" },
    { workflow_name: "deploy", api_key_id: result.key.id, last_triggered_at: lastTriggeredAt },
  ])
  const build = await listWebhookAPIKeysCachedQuery("ws", "alpha", "build")
  const deploy = await listWebhookAPIKeysCachedQuery("ws", "beta", "deploy")
  expect(build[0]).toMatchObject({ id: result.key.id, lastTriggeredAt: null })
  expect(deploy[0]).toMatchObject({ id: result.key.id, lastTriggeredAt })
  expect(deploy[0].targets).toEqual([
    { agentName: "beta", workflowName: "deploy" },
    { agentName: "alpha", workflowName: "build" },
    { agentName: "beta", workflowName: "test" },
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

function pairPhone(agentName = "alpha") {
  return createOpenCodePairingAction(
    { workspaceId: "ws" },
    { agentName, name: "Phone", expiresInDays: "7" }
  )
}

test("a mobile pairing links to the OpenCode origin and stores only a five-minute code hash", async () => {
  const start = Date.now()
  const { code, url } = await pairPhone()
  expect(code).toMatch(/^[a-zA-Z0-9_-]{22}$/)
  expect(url).toBe(`opencode://pair?code=${code}&url=https%3A%2F%2Fopencode.test&name=alpha`)
  const [pending] = db.select().from(schema.openCodePairings).all()
  expect(pending.codeHash).toBe(await defaultKeyHasher(code))
  expect(pending.expiresAt.getTime()).toBeGreaterThanOrEqual(start + 300_000)
  expect(pending.expiresAt.getTime()).toBeLessThanOrEqual(Date.now() + 300_000)
  expect(createdKeys().apikeys).toEqual([])
})

test("pairing requires OpenCode configuration and a valid, accessible Agent", async () => {
  const baseURL = env.OPENCODE_BASE_URL
  try {
    env.OPENCODE_BASE_URL = undefined
    expect((await pairPhone()).error.message).toContain("OPENCODE_BASE_URL")
  } finally {
    env.OPENCODE_BASE_URL = baseURL
  }
  expect((await pairPhone(" ")).error.code).toBe("INVALID_FORM")
  expect((await pairPhone("gamma")).error.code).toBe("INVALID_FORM")
  expect(db.select().from(schema.openCodePairings).all()).toEqual([])
})

test("creating a pairing clears every expired pairing and keeps pending ones", async () => {
  const pending = await pairPhone()
  const [row] = db.select().from(schema.openCodePairings).all()
  db.insert(schema.openCodePairings)
    .values([
      { ...row, codeHash: "other-user", creatorUserId: "other", expiresAt: new Date(0) },
      { ...row, codeHash: "other-org", organizationId: "other", expiresAt: new Date(0) },
    ])
    .run()

  const next = await pairPhone()
  const hashes = db
    .select()
    .from(schema.openCodePairings)
    .all()
    .map((pairing) => pairing.codeHash)
  expect(new Set(hashes)).toEqual(
    new Set([await defaultKeyHasher(pending.code), await defaultKeyHasher(next.code)])
  )
})

function redeem(code, method = "GET", accept = "application/json") {
  const request = new Request(`https://opencode.test/auth/connect/${code}`, {
    method,
    headers: { Accept: accept },
  })
  return GET(request, { params: Promise.resolve({ code }) })
}

test("a scan returns the secret of one OpenCode key for just the paired Agent", async () => {
  const { code } = await pairPhone()
  const response = await redeem(code)
  expect(response.status).toBe(200)
  expect(response.headers.get("Cache-Control")).toBe("no-store")
  const { token } = await response.json()
  expect(token).toMatch(/^opk_[A-Za-z]{64}$/)
  const { apikeys, scopes, targets, events } = createdKeys()
  expect(apikeys).toHaveLength(1)
  const [key] = apikeys
  expect(key).toMatchObject({
    name: "Phone",
    configId: "opencode",
    key: await defaultKeyHasher(token),
  })
  expect(key.expiresAt - key.createdAt).toBe(7 * 86_400_000)
  expect(scopes).toEqual([
    expect.objectContaining({
      apiKeyId: key.id,
      creatorUserId: "user",
      workspaceId: "ws",
      organizationId: "org",
    }),
  ])
  expect(targets).toEqual([
    { apiKeyId: key.id, targetType: "agent", agentName: "alpha", workflowName: "" },
  ])
  expect(events).toEqual([
    expect.objectContaining({ action: "api_key.create", actorId: "user", targetId: key.id }),
  ])
  expect(revalidateTag).toHaveBeenCalledWith("api-keys", { expire: 0 })
})

test("the QR view learns when its code has been used, and not before", async () => {
  const { code } = await pairPhone()
  await pairPhone()
  expect(await openCodePairingRedeemedAction(code)).toBe(false)
  await redeem(code)
  expect(await openCodePairingRedeemedAction(code)).toBe(true)
})

test("an expired code returns an empty 404 without issuing a key", async () => {
  const { code } = await pairPhone()
  db.update(schema.openCodePairings)
    .set({ expiresAt: new Date(0) })
    .run()
  const response = await redeem(code)
  expect(response.status).toBe(404)
  expect(await response.text()).toBe("")
  expect(createdKeys().apikeys).toEqual([])
})

test("only one concurrent scan succeeds and later scans return 404", async () => {
  const { code } = await pairPhone()
  const responses = await Promise.all([redeem(code), redeem(code)])
  expect(responses.map((response) => response.status).sort()).toEqual([200, 404])
  const retry = await redeem(code)
  expect(retry.status).toBe(404)
  expect(await retry.text()).toBe("")
  expect(createdKeys().apikeys).toHaveLength(1)
  expect(revalidateTag).toHaveBeenCalledTimes(1)
})

test("a redemption that fails after consuming the code leaves it usable", async () => {
  const { code } = await pairPhone()
  const owners = db.select().from(schema.agentOwners).all()
  db.delete(schema.agentOwners).run()
  expect((await redeem(code)).status).toBe(404)
  expect(createdKeys().apikeys).toEqual([])

  db.insert(schema.agentOwners).values(owners).run()
  expect((await redeem(code)).status).toBe(200)
  expect(createdKeys().apikeys).toHaveLength(1)
})

test("an unknown code returns an empty 404", async () => {
  const response = await redeem("abcdefghijklmnopqrstuv")
  expect(response.status).toBe(404)
  expect(await response.text()).toBe("")
  expect(createdKeys().apikeys).toEqual([])
})

for (const [reason, revoke] of [
  ["Membership disabled", () => db.update(schema.members).set({ disabledAt: new Date() }).run()],
  ["Agent removed", () => db.delete(schema.agentOwners).run()],
  ["Workspace deleted", () => db.update(schema.workspaces).set({ deletedAt: new Date() }).run()],
]) {
  test(`a pairing issues no key or token after access changes (${reason})`, async () => {
    const { code } = await pairPhone()
    revoke()
    const response = await redeem(code)
    expect(response.status).toBe(404)
    expect(await response.text()).toBe("")
    expect(createdKeys().apikeys).toEqual([])
    expect(revalidateTag).not.toHaveBeenCalled()
  })
}

test("HEAD requests and HTML previews leave the pairing available for the app", async () => {
  const { code } = await pairPhone()
  expect((await redeem(code, "HEAD")).status).toBe(404)
  expect((await redeem(code, "GET", "text/html")).status).toBe(404)
  expect((await redeem(code)).status).toBe(200)
  expect(createdKeys().apikeys).toHaveLength(1)
})

test("a Workspace lists the viewer's active OpenCode keys, each with all its Agents", async () => {
  const laptop = await createKey({ type: "agent", name: "Laptop", agentNames: ["beta", "alpha"] })
  await createKey({ type: "agent", name: "Elsewhere", agentNames: ["beta"] })
  await createKey({
    type: "webhook",
    name: "CI",
    workflows: [{ agentName: "alpha", workflowName: "build" }],
  })
  const revoked = await createKey({ type: "agent", name: "Revoked", agentNames: ["alpha"] })
  await revoke(revoked.id)
  const others = await createKey({ type: "agent", name: "Others", agentNames: ["alpha"] })
  db.update(schema.apiKeyScopes)
    .set({ creatorUserId: "other" })
    .where(eq(schema.apiKeyScopes.apiKeyId, others.id))
    .run()

  const keys = await listOpenCodeAPIKeysCachedQuery("ws", "alpha")

  expect(keys.map((key) => key.name).toSorted()).toEqual(["Elsewhere", "Laptop"])
  expect(keys.find((key) => key.id === laptop.id)).toEqual({
    id: laptop.id,
    name: "Laptop",
    start: laptop.secret.slice(0, 10),
    createdAt: expect.any(Date),
    expiresAt: null,
    owned: true,
    owner: { name: "User", email: "user@example.com", image: null },
    targets: [
      { agentName: "alpha", workflowName: "" },
      { agentName: "beta", workflowName: "" },
    ],
  })
})

test("a workflow lists only the viewer's unrevoked webhook keys with all their targets", async () => {
  const build = { agentName: "alpha", workflowName: "build" }
  const deploy = { agentName: "beta", workflowName: "deploy" }
  const create = (workflows) => createKey({ type: "webhook", workflows })
  const shared = await create([deploy, build])
  await create([deploy])
  await createKey({ type: "agent", agentNames: ["alpha"] })
  const revoked = await create([build])
  await revoke(revoked.id)
  const other = await create([build])
  db.update(schema.apiKeyScopes)
    .set({ creatorUserId: "other" })
    .where(eq(schema.apiKeyScopes.apiKeyId, other.id))
    .run()

  const keys = await listWebhookAPIKeysCachedQuery("ws", "alpha", "build")
  expect(keys).toMatchObject([
    { id: shared.id, owned: true, start: shared.secret.slice(0, 10), targets: [build, deploy] },
  ])
  expect(keys).toHaveLength(1)
})

test("webhook keys stay visible when the trigger history is unavailable", async () => {
  const key = await createKey({
    type: "webhook",
    workflows: [{ agentName: "alpha", workflowName: "build" }],
  })
  webhookRuns.set(
    "/api/workflow/alpha/webhook/build",
    Response.json({ code: "internal", message: "Unavailable" }, { status: 500 })
  )

  const keys = await listWebhookAPIKeysCachedQuery("ws", "alpha", "build")
  expect(keys).toMatchObject([{ id: key.id }])
  expect(keys[0].lastTriggeredAt).toBeUndefined()
})

test("the owner revokes a key for every Agent it reaches and the event trail records it", async () => {
  const key = await createKey({ type: "agent", agentNames: ["alpha", "beta"] })

  expect(await revoke(key.id)).toEqual({ success: true })

  const { apikeys, scopes, events } = createdKeys()
  expect(apikeys[0].enabled).toBe(false)
  expect(scopes[0].revokedAt).toBeInstanceOf(Date)
  expect(scopes[0].revokedReason).toBe("Revoked by its owner.")
  expect(events.at(-1)).toMatchObject({
    action: "api_key.revoke",
    actorId: "user",
    targetId: key.id,
    before: [
      { field: "name", value: "Laptop" },
      { field: "state", value: "active" },
    ],
    after: [
      { field: "name", value: "Laptop" },
      { field: "state", value: "revoked" },
    ],
  })
  expect(await listOpenCodeAPIKeysCachedQuery("ws", "alpha")).toEqual([])
})

test("a member cannot revoke someone else's key", async () => {
  const key = await createKey({ type: "agent", agentNames: ["alpha"] })
  db.update(schema.apiKeyScopes).set({ creatorUserId: "other" }).run()

  expect(await revoke(key.id)).toEqual({
    error: { code: "INVALID_FORM", message: "Invalid API key." },
  })
  expect(createdKeys().scopes[0].revokedAt).toBeNull()
})

test("a superadmin lists every member's keys that reach the Agent, with owners", async () => {
  makeSuperadmin()
  const mine = await createKey({ type: "agent", name: "Mine", agentNames: ["beta"] })
  const theirs = await createKeyFor("other", {
    type: "agent",
    name: "Theirs",
    agentNames: ["alpha"],
  })
  await createKeyFor("other", { type: "agent", name: "Elsewhere", agentNames: ["beta"] })
  const revoked = await createKeyFor("other", { type: "agent", agentNames: ["alpha"] })
  await revoke(revoked.id)

  const keys = await listOpenCodeAPIKeysCachedQuery("ws", "alpha")

  expect(keys.map(({ id, owned, owner }) => [id, owned, owner.name]).toSorted()).toEqual(
    [
      [mine.id, true, "User"],
      [theirs.id, false, "Other"],
    ].toSorted()
  )
})

test("a superadmin lists every member's webhook keys that can start the workflow", async () => {
  makeSuperadmin()
  const build = { agentName: "alpha", workflowName: "build" }
  const deploy = { agentName: "beta", workflowName: "deploy" }
  const theirs = await createKeyFor("other", { type: "webhook", workflows: [build] })
  await createKeyFor("other", { type: "webhook", workflows: [deploy] })
  await createKey({ type: "webhook", workflows: [deploy] })

  const keys = await listWebhookAPIKeysCachedQuery("ws", "alpha", "build")

  expect(keys).toMatchObject([{ id: theirs.id, owned: false, owner: { name: "Other" } }])
  expect(keys).toHaveLength(1)
})

test("a superadmin revokes another member's key and the event trail records the superadmin", async () => {
  makeSuperadmin()
  const key = await createKeyFor("other", { type: "agent", agentNames: ["alpha", "beta"] })

  expect(await revoke(key.id)).toEqual({ success: true })

  const { apikeys, scopes, events } = createdKeys()
  expect(apikeys[0].enabled).toBe(false)
  expect(scopes[0].revokedAt).toBeInstanceOf(Date)
  expect(scopes[0].revokedReason).toBe("Revoked by an administrator.")
  expect(events.at(-1)).toMatchObject({
    action: "api_key.revoke",
    actorId: "user",
    actorType: "user",
    result: "succeeded",
    targetId: key.id,
    after: [
      { field: "name", value: "Laptop" },
      { field: "state", value: "revoked" },
    ],
  })
  expect(await listOpenCodeAPIKeysCachedQuery("ws", "alpha")).toEqual([])
})

test("a disabled superadmin cannot revoke someone else's key", async () => {
  makeSuperadmin()
  const key = await createKeyFor("other", { type: "agent", agentNames: ["alpha"] })
  db.update(schema.members)
    .set({ disabledAt: new Date() })
    .where(eq(schema.members.id, "member"))
    .run()

  expect(await revoke(key.id)).toEqual({
    error: { code: "INVALID_FORM", message: "Invalid API key." },
  })
  expect(createdKeys().scopes[0].revokedAt).toBeNull()
})

test("another Organisation's keys are never listed or revocable, even by a superadmin", async () => {
  makeSuperadmin()
  makeSuperadmin("member", "elsewhere")
  const agent = await createKeyFor("other", { type: "agent", agentNames: ["alpha"] })
  const webhook = await createKeyFor("other", {
    type: "webhook",
    workflows: [{ agentName: "alpha", workflowName: "build" }],
  })
  db.update(schema.apiKeyScopes).set({ organizationId: "elsewhere" }).run()

  expect(await listOpenCodeAPIKeysCachedQuery("ws", "alpha")).toEqual([])
  expect(await listWebhookAPIKeysCachedQuery("ws", "alpha", "build")).toEqual([])
  for (const key of [agent, webhook]) {
    expect(await revoke(key.id)).toEqual({
      error: { code: "INVALID_FORM", message: "Invalid API key." },
    })
  }
  expect(createdKeys().scopes.map((scope) => scope.revokedAt)).toEqual([null, null])
})

function setTargets(keyID, targets, previous = savedTargets(keyID)) {
  return setAPIKeyTargetsAction({ workspaceId: "ws" }, { keyID, previous, targets })
}

function savedTargets(keyID) {
  return createdKeys()
    .targets.filter((target) => target.apiKeyId === keyID)
    .map(({ agentName, workflowName }) => ({ agentName, workflowName }))
}

const agents = (...names) => names.map((agentName) => ({ agentName, workflowName: "" }))

function storedTargets() {
  return createdKeys()
    .targets.map(({ agentName, targetType, workflowName }) => [agentName, targetType, workflowName])
    .toSorted()
}

test("the owner changes which Agents a key reaches and the event trail records both lists", async () => {
  const key = await createKey({ type: "agent", agentNames: ["alpha"] })

  expect(await setTargets(key.id, agents("beta"))).toEqual({ success: true })

  expect(storedTargets()).toEqual([["beta", "agent", ""]])
  expect(createdKeys().events.at(-1)).toMatchObject({
    action: "api_key.update",
    actorId: "user",
    actorType: "user",
    category: "api_key",
    result: "succeeded",
    targetId: key.id,
    targetType: "api_key",
    workspaceId: "ws",
    before: [{ field: "targets", value: "alpha" }],
    after: [{ field: "targets", value: "beta" }],
  })
})

test("the owner changes which workflows a webhook key can start", async () => {
  const key = await createKey({
    type: "webhook",
    workflows: [{ agentName: "alpha", workflowName: "build" }],
  })

  const result = await setTargets(key.id, [
    { agentName: "beta", workflowName: "test" },
    { agentName: "alpha", workflowName: "build" },
  ])

  expect(result).toEqual({ success: true })
  expect(storedTargets()).toEqual([
    ["alpha", "workflow", "build"],
    ["beta", "workflow", "test"],
  ])
  expect(createdKeys().events.at(-1)).toMatchObject({
    action: "api_key.update",
    before: [{ field: "targets", value: "alpha/build" }],
    after: [{ field: "targets", value: "alpha/build, beta/test" }],
  })
  const keys = await listWebhookAPIKeysCachedQuery("ws", "beta", "test")
  expect(keys[0].id).toBe(key.id)
  const [current, other] = keys[0].targets
  expect(current).toEqual({ agentName: "beta", workflowName: "test" })
  expect(await setTargets(key.id, [other], keys[0].targets)).toEqual({ success: true })
  expect(await listWebhookAPIKeysCachedQuery("ws", "beta", "test")).toEqual([])
})

test("adding the current Agent to an existing key keeps the key and its secret", async () => {
  const key = await createKey({ type: "agent", name: "CLI", agentNames: ["beta"] })

  expect(await setTargets(key.id, agents("beta", "alpha"))).toEqual({ success: true })

  const [listed] = await listOpenCodeAPIKeysCachedQuery("ws", "alpha")
  expect(listed).toMatchObject({ id: key.id, start: key.secret.slice(0, 10) })
  expect(listed.targets).toEqual(agents("alpha", "beta"))
  const [onBeta] = await listOpenCodeAPIKeysCachedQuery("ws", "beta")
  expect(onBeta.targets).toEqual(agents("beta", "alpha"))
  expect(createdKeys().apikeys[0].key).toBe(await defaultKeyHasher(key.secret))
})

test("targets the owner cannot reach are refused and the key keeps its targets", async () => {
  const key = await createKey({ type: "agent", agentNames: ["alpha"] })
  const webhook = await createKey({
    type: "webhook",
    workflows: [{ agentName: "alpha", workflowName: "build" }],
  })

  expect(await setTargets(key.id, agents("alpha", "gamma"))).toEqual({
    error: { code: "INVALID_FORM", message: "Agent gamma is not accessible." },
  })
  expect(await setTargets(webhook.id, [{ agentName: "alpha", workflowName: "deploy" }])).toEqual({
    error: { code: "INVALID_FORM", message: "Workflow alpha/deploy is not accessible." },
  })
  expect(storedTargets()).toEqual([
    ["alpha", "agent", ""],
    ["alpha", "workflow", "build"],
  ])
  expect(createdKeys().events.map((event) => event.action)).not.toContain("api_key.update")
})

test("only the owner can change a key's targets, even as a superadmin", async () => {
  makeSuperadmin()
  const key = await createKeyFor("other", { type: "agent", agentNames: ["alpha"] })

  expect(await setTargets(key.id, agents("alpha", "beta"))).toEqual({
    error: { code: "INVALID_FORM", message: "Invalid API key." },
  })
  expect(storedTargets()).toEqual([["alpha", "agent", ""]])
})

test("a revoked key's targets can't be changed", async () => {
  const key = await createKey({ type: "agent", agentNames: ["alpha"] })
  await revoke(key.id)

  expect(await setTargets(key.id, agents("beta"))).toEqual({
    error: { code: "INVALID_FORM", message: "Invalid API key." },
  })
  expect(storedTargets()).toEqual([["alpha", "agent", ""]])
})

test("removing every target is refused, because the key should be revoked instead", async () => {
  const key = await createKey({ type: "agent", agentNames: ["alpha"] })

  const result = await setTargets(key.id, [])

  expect(result.error.code).toBe("INVALID_FORM")
  expect(result.error.message).toContain("Revoke")
  expect(storedTargets()).toEqual([["alpha", "agent", ""]])
})

test("setting the targets a key already has changes nothing and records nothing", async () => {
  const key = await createKey({ type: "agent", agentNames: ["alpha", "beta"] })
  gatewayRequests.length = 0

  expect(await setTargets(key.id, agents("beta", "alpha", "beta"))).toEqual({ success: true })

  expect(createdKeys().events.map((event) => event.action)).toEqual(["api_key.create"])
  expect(gatewayRequests).toEqual([])
})

test("removing a target needs no access check for the Agents that stay", async () => {
  const key = await createKey({ type: "agent", agentNames: ["alpha", "beta"] })
  db.delete(schema.agentOwners).where(eq(schema.agentOwners.agentName, "beta")).run()

  expect(await setTargets(key.id, agents("alpha"))).toEqual({ success: true })

  expect(storedTargets()).toEqual([["alpha", "agent", ""]])
})

test("an edit based on targets that changed since the page loaded is refused", async () => {
  const key = await createKey({ type: "agent", agentNames: ["alpha"] })
  const loaded = savedTargets(key.id)
  expect(await setTargets(key.id, agents("alpha", "beta"))).toEqual({ success: true })

  expect(await setTargets(key.id, agents("alpha", "gamma"), loaded)).toEqual({
    error: {
      code: "API_KEY_CHANGED",
      message: "This key changed since you opened it. Refresh and try again.",
    },
  })
  expect(storedTargets()).toEqual([
    ["alpha", "agent", ""],
    ["beta", "agent", ""],
  ])
})

test("retrying an edit that already landed succeeds without another change", async () => {
  const key = await createKey({ type: "agent", agentNames: ["alpha"] })
  const loaded = savedTargets(key.id)
  expect(await setTargets(key.id, agents("alpha", "beta"), loaded)).toEqual({ success: true })
  const events = createdKeys().events.length

  expect(await setTargets(key.id, agents("alpha", "beta"), loaded)).toEqual({ success: true })
  expect(createdKeys().events).toHaveLength(events)
})
