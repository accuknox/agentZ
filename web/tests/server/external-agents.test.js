import { beforeEach, describe, expect, mock, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { drizzle } from "drizzle-orm/pg-proxy"
import * as schema from "@/db/schema"

const studio = "microsoft-copilot-studio"
const integrationId = randomUUID()
const refusal = "Copilot Studio is only available in Hosted workspaces."
const organization = { id: "org", superadmin: true }
const all = { read: true, create: true, modify: true, delete: true }
let workspace
let statements

// Answers like a workspace that has a Codex agent and, from earlier, a Copilot Studio one.
const db = drizzle(async (sql, params) => {
  statements.push(sql)
  const excluded = sql.includes('"kind" <>')
  const byClient = /"client_id" (=|in) \(?\$/.test(sql)
  const named = ["codex", studio].filter(
    (kind) => !(excluded && kind === studio) && (!byClient || params.includes(kind))
  )
  const at = "2026-03-21 17:57:00+00"
  const user = ["user", "User", "user@example.test", null]
  if (sql.startsWith("delete")) return { rows: [] }
  if (sql.startsWith('select "enabled" from "organization_delegation"')) return { rows: [[true]] }
  if (sql.includes('from "delegation_grants"')) return { rows: [] }
  if (sql.includes('"guardrail_client_access"."policies"'))
    return { rows: named.slice(0, 1).map(() => [[], at, null]) }
  if (/^select .* from "copilot_studio_integrations"/.test(sql))
    return sql.includes("for update")
      ? { rows: [[integrationId]] }
      : { rows: [[integrationId, "Studio", true, at, at, "", 1, ...user]] }
  if (sql.includes('inner join "oauth_clients"'))
    return {
      rows: named.map((kind) => {
        const linked = kind === studio
        return [kind, kind, kind, at, false, linked || null, linked ? "bot" : null, null, ...user]
      }),
    }
  if (sql.includes('from "external_agents"'))
    return { rows: named.slice(0, 1).map((kind) => [kind, "org", "ws", "user", kind, at]) }
  return { rows: [] }
})
db.transaction = (work) => work(db)

const integration = {
  id: integrationId,
  name: "Studio",
  tenant_id: randomUUID(),
  application_id: randomUUID(),
  environment_id: "environment",
  enabled: true,
  failure_mode: "closed",
  assignment: { policies: [] },
}
const calls = []
const gatewayCall = (name) => async () => {
  calls.push(name)
  return { data: integration }
}

mock.module("server-only", () => ({}))
mock.module("next/cache", () => ({ refresh() {}, revalidatePath() {} }))
mock.module("@/db", () => ({ getDB: () => db, schema }))
mock.module("@/lib/auth", () => ({
  getAuth: () => ({
    api: { adminCreateOAuthClient: async () => ({ client_id: "created" }) },
  }),
  getAuthSession: async () => ({ requestHeaders: {}, session: { user: { id: "user" } } }),
}))
mock.module("@/data/workspaces", () => ({
  resolveWorkspace: async () => ({ kind: "ready", scope: { organization }, workspace }),
}))
mock.module("@/data/delegations", () => ({ revokeOAuthApplication: async () => {} }))
mock.module("@/data/page-selection", () => ({ invalidateResource: async () => {} }))
mock.module("@/data/gateway", () => ({ serverCall: () => ({}) }))
const client = await import("@/lib/gateway/client")
mock.module("@/lib/gateway/client", () => ({
  ...client,
  getCopilotStudioIntegration: gatewayCall("get"),
  createCopilotStudioIntegration: gatewayCall("create"),
  updateCopilotStudioIntegration: gatewayCall("update"),
}))

const { getExternalAgentGuardrails, listExternalAgents } = await import("@/data/external-agents")
const actions = await import("@/features/external-agents/actions")
const save = (id) => {
  const { id: _, ...input } = integration
  return actions.saveCopilotStudioAction("org", "ws", input, id)
}
const enable = (enabled) =>
  actions.setCopilotStudioEnabledAction("org", "ws", integrationId, enabled)
const change = (agent, operation) =>
  actions.changeExternalAgentAction("org", "ws", agent, operation, "Renamed")

describe.each([
  ["Hosted", undefined],
  ["a cluster", randomUUID()],
])("a workspace on %s", (_, installationId) => {
  const placed = installationId !== undefined
  beforeEach(() => {
    statements = []
    calls.length = 0
    workspace = {
      id: "ws",
      state: "ready",
      installation_id: installationId,
      capabilities: { administer: true, external_agents: all },
    }
  })

  test("lists Copilot Studio only on Hosted", async () => {
    const { agents, integrations } = await listExternalAgents("org", "ws")
    expect(agents.map((agent) => agent.kind)).toEqual(["codex"])
    expect(integrations.map(({ id }) => id)).toEqual(placed ? [] : [integrationId])
  })

  test("resolves Copilot Studio agents by ID only on Hosted", async () => {
    const { agents } = await listExternalAgents("org", "ws", ["codex", studio])
    expect(agents.map((agent) => agent.kind)).toEqual(placed ? ["codex"] : ["codex", studio])
  })

  test("reads Copilot Studio agent guardrails only on Hosted", async () => {
    expect(await getExternalAgentGuardrails("org", "ws", "codex")).toBeDefined()
    const guardrails = await getExternalAgentGuardrails("org", "ws", studio)
    expect(guardrails === undefined).toBe(placed)
  })

  test("saves and switches connections only on Hosted", async () => {
    const results = [await save(), await save(integrationId), await enable(true)]
    expect(results).toEqual(Array(3).fill(placed ? { error: refusal } : { data: integration }))
    expect(calls).toEqual(placed ? [] : ["create", "update", "get", "update"])
  })

  test("renames and reconnects Copilot Studio agents only on Hosted", async () => {
    for (const operation of ["rename", "reconnect"]) {
      statements = []
      expect(await change(studio, operation)).toEqual(
        placed ? { error: refusal } : { updated: true }
      )
      expect(statements.some((sql) => sql.startsWith("update"))).toBe(!placed)
    }
  })

  test("still retires what exists", async () => {
    expect(await change(studio, "disconnect")).toEqual({ updated: true })
    expect(await change(studio, "delete")).toEqual({ updated: true })
    expect(await actions.deleteCopilotStudioAction("org", "ws", integrationId)).toEqual({
      deleted: true,
    })
  })

  test("adds and changes every other agent", async () => {
    for (const kind of schema.externalAgentKind.enumValues.filter((kind) => kind !== studio))
      expect(await actions.createExternalAgentAction("org", "ws", { name: kind, kind })).toEqual({
        clientId: "created",
      })
    for (const operation of ["rename", "disconnect", "delete"])
      expect(await change("codex", operation)).toEqual({ updated: true })
  })
})
