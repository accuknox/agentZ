/// <reference types="bun-types/test" />
import assert from "node:assert/strict"
import { createHash, randomUUID } from "node:crypto"
import { test } from "node:test"
import { PGlite } from "@electric-sql/pglite"
import { mock } from "bun:test"
import { eq, type SQL } from "drizzle-orm"
import { drizzle } from "drizzle-orm/pglite"
import { migrate } from "drizzle-orm/pglite/migrator"
import type { z } from "zod"
import * as schema from "@/db/schema"
import type { DelegationModel } from "@/lib/gateway/client"
import { apiKeyGrantType, applicationType, oauthApplicationInput } from "./schema"

// The data layer runs against the real schema in an in-process PostgreSQL.
// Only the request session, the gateway, and Next.js server boundaries are faked.
const db = drizzle(new PGlite(), { schema })
await migrate(db, { migrationsFolder: `${import.meta.dirname}/../db/migrations` })
let signedIn = { id: "", name: "" }
const organizationId = "organization"
mock.module("server-only", () => ({}))
mock.module("@/db", () => ({ getDB: () => db, schema }))
mock.module("@/lib/env", () => ({ getEnv: () => ({ BETTER_AUTH_URL: "https://agentz.example" }) }))
mock.module("@/lib/auth", () => ({
  getAuth: () => ({}),
  getAuthSession: async () => ({
    requestHeaders: new Headers(),
    session: { user: signedIn, session: { id: "session", activeOrganizationId: organizationId } },
  }),
}))
mock.module("@/lib/gateway/auth", () => ({ getGatewayAuthToken: async () => "token" }))
process.env.INTERNAL_GATEWAY_BASE_URL = "http://gateway.example"
const model = {
  id: "model",
  workspace_id: "workspace",
  namespace: "workspace",
  provider: "provider",
  provider_display_name: "Provider",
  uid: "uid",
  model: "gpt",
  model_display_name: "GPT",
} satisfies DelegationModel
globalThis.fetch = async () => Response.json({ models: [model], mcp: [] })
const { approveDelegation, listAPIKeys, revokeAPIKey, rotateAPIKey, saveOAuthApplication } =
  await import("./delegations")

const browser = {
  name: "Browser",
  type: "browser",
  redirectUris: ["https://app.example/callback"],
  scopes: ["openid"],
  authorizedOrigins: ["https://app.example"],
} satisfies z.input<typeof oauthApplicationInput>

test("browser origins are canonical, distinct, and independent of callbacks", () => {
  const result = oauthApplicationInput.parse({
    ...browser,
    authorizedOrigins: [
      "https://APP.example:443/",
      "https://app.example",
      "http://localhost:5173",
      "http://127.0.0.1:5173",
      "http://[::1]:5173",
    ],
  })
  assert.deepEqual(result.authorizedOrigins, [
    "https://app.example",
    "http://localhost:5173",
    "http://127.0.0.1:5173",
    "http://[::1]:5173",
  ])
  assert.deepEqual(result.redirectUris, browser.redirectUris)
})

test("browser origins reject ambiguous URLs and insecure remote origins", () => {
  for (const origin of [
    "null",
    "*",
    "https://*.example",
    "https://%2a.example",
    "https://app.example/path",
    "https://app.example?",
    "https://app.example#",
    "https://user@app.example",
    "https://@app.example",
    "https://:@app.example",
    "https://app.example\\",
    "https://app.example\n",
    "https://app.example\u0001",
    "https://app.example\u007f",
    "http://app.example",
    "http://localhost.evil",
    "http://localhost.",
    "http://127.1",
    "http://2130706433",
    "http://0x7f000001",
    "http://%6cocalhost",
    "file:///",
    "https://app.example https://other.example",
  ]) {
    assert.equal(
      oauthApplicationInput.safeParse({ ...browser, authorizedOrigins: [origin] }).success,
      false,
      origin
    )
  }
})

test("only browser clients register origins, with one to ten entries", () => {
  assert.equal(
    oauthApplicationInput.safeParse({ ...browser, authorizedOrigins: [] }).success,
    false
  )
  assert.equal(
    oauthApplicationInput.safeParse({
      ...browser,
      authorizedOrigins: Array.from({ length: 11 }, (_, i) => `https://app${i}.example`),
    }).success,
    false
  )
  for (const type of ["native", "confidential"]) {
    assert.equal(oauthApplicationInput.safeParse({ ...browser, type }).success, false)
    assert.equal(
      oauthApplicationInput.safeParse({ ...browser, type, authorizedOrigins: [] }).success,
      true
    )
  }
  assert.equal(
    oauthApplicationInput.safeParse({ ...browser, redirectUris: ["https://app.example/callback#"] })
      .success,
    false
  )
})

test("OAuth applications need a login method", () => {
  const result = oauthApplicationInput.safeParse({ ...browser, loginMethods: [] })
  assert.deepEqual(
    result.error?.issues.map((issue) => issue.path.join(".")),
    ["loginMethods"]
  )
})

test("browser callbacks reject insecure hosts and ambiguous URLs", () => {
  for (const uri of [
    "invalid URL",
    "http://app.example/callback",
    "http://localhost.evil/callback",
    "http://localhost./callback",
    "http://127.1/callback",
    "http://2130706433/callback",
    "http://0x7f000001/callback",
    "http://%6cocalhost/callback",
    "http://[0:0:0:0:0:0:0:1]/callback",
    "http://user:password@localhost/callback",
    "http://@localhost/callback",
    "http://localhost/callback#",
    "http://localhost/callback*",
    "http://localhost/callback\\other",
    "http://localhost/callback\n",
    "http://localhost/callback\u0001",
    "http://localhost/callback\u007f",
  ]) {
    assert.equal(
      oauthApplicationInput.safeParse({ ...browser, redirectUris: [uri] }).success,
      false,
      uri
    )
  }
})

test("API key applications register no callbacks, origins, or scopes beyond inference", () => {
  const apiKey = {
    name: "Continue",
    type: "api_key",
    redirectUris: [],
    authorizedOrigins: [],
    scopes: ["inference:use"],
  } satisfies z.input<typeof oauthApplicationInput>
  assert.equal(oauthApplicationInput.safeParse(apiKey).success, true)
  // A saved API key application has no OAuth grants, so editing it submits no login methods.
  assert.equal(oauthApplicationInput.safeParse({ ...apiKey, loginMethods: [] }).success, true)
  for (const invalid of [
    { redirectUris: ["https://app.example/callback"] },
    { authorizedOrigins: ["https://app.example"] },
    { scopes: ["inference:use", "offline_access"] },
    { scopes: ["mcp:use"] },
  ]) {
    assert.equal(
      oauthApplicationInput.safeParse({ ...apiKey, ...invalid }).success,
      false,
      JSON.stringify(invalid)
    )
  }
  assert.equal(
    applicationType({
      tokenEndpointAuthMethod: "none",
      applicationType: null,
      grantTypes: [apiKeyGrantType],
    }),
    "api_key"
  )
})

test("API key lifecycle stores only hashes and honors each owner's authority", async () => {
  const owner = { id: "owner", name: "Owner" }
  const superadmin = { id: "superadmin", name: "Superadmin" }
  const other = { id: "other", name: "Other" }
  await db
    .insert(schema.users)
    .values(
      [owner, superadmin, other].map((user) => ({ ...user, email: `${user.id}@agentz.example` }))
    )
  await db.insert(schema.organizations).values({
    id: organizationId,
    name: "Organization",
    slug: "organization",
    createdAt: new Date(),
  })
  await db.insert(schema.members).values(
    [owner, superadmin, other].map((user) => ({
      id: user.id,
      organizationId,
      userId: user.id,
      createdAt: new Date(),
    }))
  )
  await db
    .insert(schema.organizationRoles)
    .values({ id: "superadmin", organizationId, role: "superadmin", permission: "{}" })
  await db.insert(schema.roleScopes).values({
    roleId: "superadmin",
    organizationId,
    displayName: "Superadmin",
    systemRole: "superadmin",
    immutable: true,
  })
  await db
    .insert(schema.memberRoles)
    .values({ memberId: superadmin.id, roleId: "superadmin", organizationId })
  await db.insert(schema.organizationDelegation).values({ organizationId, enabled: true })

  signedIn = superadmin
  const application = {
    name: "Continue",
    type: "api_key",
    redirectUris: [],
    authorizedOrigins: [],
    scopes: ["inference:use"],
  } satisfies z.input<typeof oauthApplicationInput>
  const { clientId } = await saveOAuthApplication(organizationId, application)
  const [client] = await db
    .select()
    .from(schema.oauthClients)
    .where(eq(schema.oauthClients.clientId, clientId))
  assert.ok(client)
  assert.equal(applicationType(client), "api_key")
  assert.deepEqual(
    [client.name, client.scopes, client.grantTypes, client.responseTypes],
    ["Continue", ["inference:use"], [apiKeyGrantType], []]
  )
  await saveOAuthApplication(
    organizationId,
    { ...application, name: "Renamed", loginMethods: [] },
    clientId
  )
  const [renamed] = await db
    .select({ name: schema.oauthClients.name })
    .from(schema.oauthClients)
    .where(eq(schema.oauthClients.clientId, clientId))
  assert.ok(renamed)
  assert.equal(renamed.name, "Renamed")

  signedIn = owner
  const hash = (key: string) => createHash("sha256").update(key).digest("base64url")
  const stored = async (where: SQL) => {
    const [row] = await db.select().from(schema.delegationAPIKeys).where(where)
    assert.ok(row)
    return row
  }
  const lifetime = (row: { createdAt: Date; expiresAt: Date | null }) =>
    row.expiresAt && row.expiresAt.getTime() - row.createdAt.getTime()
  const issue = async (expiresInDays: "30" | "90" | "365" | "never") => {
    const { key } = await approveDelegation(
      { type: "api_key", clientId, expiresInDays, requestId: randomUUID() },
      organizationId,
      { models: [model], mcp: [] }
    )
    assert.ok(key)
    assert.match(key, /^azk_/)
    const row = await stored(eq(schema.delegationAPIKeys.hash, hash(key)))
    assert.ok(!JSON.stringify(row).includes(key))
    assert.equal(row.start, key.slice(0, 12))
    return row
  }
  const monthly = await issue("30")
  const quarterly = await issue("90")
  const yearly = await issue("365")
  const lasting = await issue("never")
  for (const [row, days] of [
    [monthly, 30],
    [quarterly, 90],
    [yearly, 365],
  ] as const)
    assert.ok(Math.abs((lifetime(row) ?? 0) - days * 86_400_000) < 60_000)
  assert.equal(lifetime(lasting), null)
  const ids = (keys: { id: string }[]) => keys.map((key) => key.id).sort()

  // A retry after a lost response must not leave a second live key. The first
  // secret cannot be shown again, so the retry is refused.
  const retried = {
    type: "api_key",
    clientId,
    expiresInDays: "30",
    requestId: randomUUID(),
  } as const
  const grants = async () =>
    (
      await db
        .select()
        .from(schema.delegationGrants)
        .where(eq(schema.delegationGrants.clientId, clientId))
    ).length
  const before = await grants()
  const attempts = await Promise.allSettled([
    approveDelegation(retried, organizationId, { models: [model], mcp: [] }),
    approveDelegation(retried, organizationId, { models: [model], mcp: [] }),
  ])
  assert.deepEqual(attempts.map((attempt) => attempt.status).sort(), ["fulfilled", "rejected"])
  await assert.rejects(
    approveDelegation(retried, organizationId, { models: [model], mcp: [] }),
    /already created/
  )
  assert.equal(await grants(), before + 1)
  const reissued = await stored(eq(schema.delegationAPIKeys.id, retried.requestId))
  await revokeAPIKey(reissued.id)

  const listed = await listAPIKeys({ userId: owner.id })
  assert.deepEqual(ids(listed), ids([monthly, quarterly, yearly, lasting]))
  assert.deepEqual(listed[0]?.models, [
    { id: "model", label: "Unknown workspace / Provider / GPT" },
  ])
  assert.deepEqual(ids(await listAPIKeys({ organizationId })), ids(listed))
  assert.deepEqual(await listAPIKeys({ userId: other.id }), [])

  const current = () => stored(eq(schema.delegationAPIKeys.id, monthly.id))
  for (const user of [superadmin, other]) {
    signedIn = user
    await assert.rejects(rotateAPIKey(monthly.id, monthly.start), /no longer available/)
  }
  signedIn = owner
  const rotations = await Promise.allSettled([
    rotateAPIKey(monthly.id, monthly.start),
    rotateAPIKey(monthly.id, monthly.start),
  ])
  const rotated = rotations.flatMap((result) =>
    result.status === "fulfilled" ? [result.value.key] : []
  )
  const after = await current()
  assert.deepEqual(rotated.map(hash), [after.hash], "a stale rotation must not replace the key")
  assert.equal(lifetime(after), lifetime(monthly))
  await assert.rejects(rotateAPIKey(monthly.id, monthly.start), /changed/)
  assert.equal((await current()).hash, after.hash)

  await db
    .update(schema.delegationAPIKeys)
    .set({ expiresAt: new Date(Date.now() - 1000) })
    .where(eq(schema.delegationAPIKeys.id, quarterly.id))
  await assert.rejects(rotateAPIKey(quarterly.id, quarterly.start), /no longer available/)

  signedIn = other
  await assert.rejects(revokeAPIKey(monthly.id), /not found/)
  signedIn = superadmin
  await revokeAPIKey(monthly.id)
  signedIn = owner
  await revokeAPIKey(lasting.id)
  assert.deepEqual(ids(await listAPIKeys({ userId: owner.id })), ids([quarterly, yearly]))
  await assert.rejects(rotateAPIKey(monthly.id, after.start), /no longer available/)
})
