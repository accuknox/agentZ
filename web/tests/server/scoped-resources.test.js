import { afterEach, beforeEach, expect, mock, test } from "bun:test"
import { OrganizationAccessError } from "@/lib/gateway/errors"

const requests = []
const cookies = new Map()
const originalFetch = globalThis.fetch
const gatewayFetch = async (url, { method, headers }) => {
  const path = new URL(url).pathname
  requests.push([method, path, headers.get("Authorization"), headers.get("X-AgentZ-Workspace-ID")])
  if (path === "/api/event-trail-event")
    return Response.json({ events: [], filter_options: { actors: [] } })
  if (path === "/api/tenant") return Response.json({ allow_claude_subscription: true })
  if (path === "/api/mcp-connection/shared") {
    return Response.json({
      auth: { bearer: {} },
      can_reauthenticate: true,
      revision: "1",
    })
  }
  return Response.json({ sandboxes: [], providers: [], mcp_connections: [], next_page_token: "" })
}

function deletionForm(operation = crypto.randomUUID()) {
  const form = new FormData()
  form.set("operation", operation)
  form.set("revision", "1")
  return form
}

mock.module("server-only", () => ({}))
mock.module("next/cache", () => ({ cacheTag() {}, cacheLife() {}, updateTag() {} }))
mock.module("next/headers", () => ({
  headers: async () => new Headers(),
  cookies: async () => ({
    get: (name) => cookies.get(name),
    set: (name, value) => cookies.set(name, { value }),
    delete: (name) => cookies.delete(name),
  }),
}))
mock.module("@/lib/env", () => ({ getEnv: () => ({}) }))
mock.module("@/lib/gateway/server-base-url", () => ({
  serverGatewayBaseURL: () => "https://gateway.test",
  serverWebBaseURL: () => "https://app.test",
}))
mock.module("@/lib/gateway/auth", () => ({
  currentGatewayAuthToken: async (workspace, org = "active") => {
    if (org === "revoked") throw new OrganizationAccessError()
    return `action-${org}-${workspace ?? "org"}`
  },
  privateGatewayAuthToken: async (workspace, org = "active") =>
    `private-${org}-${workspace ?? "org"}`,
  currentGatewayAuthContext: async (organizationId = "active") => ({
    organizationId,
    sessionId: "session",
    userId: "user",
  }),
}))
const organization = { id: "a", superadmin: true }
const activateOrganization = mock(async () => organization)
mock.module("@/data/organizations", () => ({
  activateOrganization,
  resolveOrganizationSlug: async () => ({ kind: "ready", organization }),
}))
mock.module("@/data/workspaces", () => ({
  resolveWorkspace: async () => ({
    kind: "ready",
    scope: { organization },
    workspace: { id: "ws" },
  }),
}))
mock.module("@/db", () => ({ getDB: mock(), schema: {} }))
mock.module("@/data/route-memory", () => ({ invalidateRoute: mock() }))
mock.module("@/data/oauth", () => ({ startedAuthorization: async (_, result) => result }))

const { listInferenceProvidersPageCachedQuery } = await import("@/data/inference-provider.queries")
const { listMcpConnectionsCachedQuery } = await import("@/data/mcp.queries")
const {
  deleteInferenceProviderAction,
  startInferenceProviderOAuthAction,
  completeClaudeSubscriptionOAuthAction,
} = await import("@/features/inference/providers/actions")
const { reauthenticateMcpAction, submitScopedMcpFormAction, deleteScopedMcpFormAction } =
  await import("@/features/mcps/actions")

beforeEach(() => {
  globalThis.fetch = gatewayFetch
  requests.length = 0
  cookies.clear()
  activateOrganization.mockClear()
})

afterEach(() => {
  globalThis.fetch = originalFetch
})

const { serverCall, privateCall } = await import("@/data/gateway")
const { listInferenceProviders } = await import("@/lib/gateway/client")

test("concurrent server requests share transport and keep their own authorization", async () => {
  const calls = [serverCall("one"), privateCall("two", "b"), serverCall(undefined, "a")]
  await Promise.all(calls.map((call) => listInferenceProviders(call)))
  expect(requests.map((request) => request.slice(2)).sort()).toEqual([
    ["Bearer action-a-org", null],
    ["Bearer action-active-one", "one"],
    ["Bearer private-b-two", "two"],
  ])
  expect(new Set(calls.map((call) => call.client)).size).toBe(1)
})

test("server calls bind the organization and route only organization resources to a cluster", async () => {
  const scope = { organizationId: "a", installationId: "cluster" }
  const cluster = serverCall(scope)
  expect(cluster.headers).toEqual({ "X-AgentZ-Installation-ID": "cluster" })
  expect(await cluster.auth()).toBe("action-a-org")
  const workspace = serverCall({ ...scope, workspaceId: "ws" })
  expect(workspace.headers).toEqual({ "X-AgentZ-Workspace-ID": "ws" })
  expect(await workspace.auth()).toBe("action-a-ws")
})

test("event trail page and chart both use the resolved scope", async () => {
  const { listOrganizationEventTrailEvents, listWorkspaceEventTrailEvents } =
    await import("@/data/event-trail")
  await listOrganizationEventTrailEvents("acme", { filters: [] })
  await listWorkspaceEventTrailEvents("acme", "main", { filters: [] })
  expect(requests.map((request) => request.slice(2))).toEqual([
    ["Bearer action-a-org", null],
    ["Bearer action-a-org", null],
    ["Bearer action-a-ws", "ws"],
    ["Bearer action-a-ws", "ws"],
  ])
})

test("private lists use the page organization and retain the workspace scope", async () => {
  await listInferenceProvidersPageCachedQuery({ limit: 50 }, { organizationId: "a" })
  await listMcpConnectionsCachedQuery({ limit: 50 }, "ws", "a")
  expect(requests).toEqual([
    ["GET", "/api/inference/provider", "Bearer private-a-org", null],
    ["GET", "/api/mcp-connection", "Bearer private-a-ws", "ws"],
  ])
})

test("provider deletion binds the page organization, installation, revision and operation", async () => {
  const installationId = crypto.randomUUID()
  const operation = crypto.randomUUID()
  const scope = { organizationId: "a", installationId }
  let headers
  globalThis.fetch = (url, init) => {
    headers = init.headers
    return gatewayFetch(url, init)
  }
  const result = await deleteInferenceProviderAction(scope, "shared", "rev", operation)
  expect(result.error).toBeUndefined()
  expect(requests).toEqual([
    ["DELETE", "/api/inference/provider/shared", "Bearer action-a-org", null],
  ])
  expect(headers.get("X-AgentZ-Installation-ID")).toBe(installationId)
  expect(headers.get("If-Match")).toBe("rev")
  expect(headers.get("Idempotency-Key")).toBe(operation)
})

test("both MCP reauthentication requests override the active organization", async () => {
  const result = await reauthenticateMcpAction(
    { organizationId: "a", workspaceId: "ws" },
    "shared",
    crypto.randomUUID(),
    "1",
    "replacement"
  )
  expect(result.success).toBe(true)
  expect(requests).toEqual([
    ["GET", "/api/mcp-connection/shared", "Bearer action-a-ws", "ws"],
    ["POST", "/api/mcp-connection/shared/reauthenticate", "Bearer action-a-ws", "ws"],
  ])
})

test("a subscription sign-in stays on the page's organization and cluster", async () => {
  const id = crypto.randomUUID()
  const cluster = crypto.randomUUID()
  const scope = { installationId: cluster, organizationId: "a" }
  const calls = []
  globalThis.fetch = async (url, { body, headers, method }) => {
    const path = new URL(url).pathname
    calls.push([
      method,
      path,
      headers.get("Authorization"),
      headers.get("X-AgentZ-Installation-ID"),
      body ? JSON.parse(body) : undefined,
    ])
    return Response.json(
      path === "/api/authorization/complete"
        ? { id, message: "Signed in.", models: [], state: "completed" }
        : { challenge: { url: "https://claude.ai/authorize" }, id, message: "", state: "waiting" }
    )
  }
  const start = await startInferenceProviderOAuthAction(scope, id, "ClaudeSubscription")
  expect(start).toEqual({
    id,
    status: "authorization",
    verificationUri: "https://claude.ai/authorize",
  })
  const elsewhere = "https://attacker.test/callback?code=code-1&state=state-1"
  expect((await completeClaudeSubscriptionOAuthAction(scope, elsewhere)).status).toBe("error")
  const callback = "http://localhost:54545/callback?code=code-1&state=state-1"
  const result = await completeClaudeSubscriptionOAuthAction(scope, callback)
  expect(result).toEqual({ connection: { models: [], ticket: id }, status: "connected" })
  const kind = "ClaudeSubscription"
  expect(calls).toEqual([
    ["POST", "/api/inference/provider/authorization", "Bearer action-a-org", cluster, { id, kind }],
    [
      "POST",
      "/api/authorization/complete",
      "Bearer action-a-org",
      null,
      { code: "code-1", state: "state-1" },
    ],
  ])
})

test("the sandbox editor follows the page scope across page boundaries", async () => {
  const { findSandbox } = await import("@/data/sandbox.queries")
  const inherited = { scope: "Organisation", name: "shared", can_modify: false }
  const local = { scope: "Workspace", name: "shared", can_modify: true }
  globalThis.fetch = async (url) =>
    Response.json(
      new URL(url).searchParams.has("page_token")
        ? { sandboxes: [local], next_page_token: "" }
        : { sandboxes: [inherited], next_page_token: "more" }
    )
  expect(await findSandbox("shared", { organizationId: "a", workspaceId: "ws" })).toEqual({
    sandbox: local,
  })
  expect(await findSandbox("shared", { organizationId: "a" })).toEqual({ sandbox: inherited })
})

test("ordinary MCP writes keep the active organization unchanged", async () => {
  const scope = { organizationId: "a", workspaceId: "ws" }
  const input = {
    name: "shared",
    endpoint_url: "https://mcp.test",
    extra_headers: [],
    auth_mode: "none",
  }
  const created = await submitScopedMcpFormAction(scope, crypto.randomUUID(), input)
  expect(created.success).toBe(true)
  const deleted = await deleteScopedMcpFormAction(scope, "shared", {}, deletionForm())
  expect(deleted.success).toBe(true)
  expect(requests).toEqual([
    ["POST", "/api/mcp-connection", "Bearer action-a-ws", "ws"],
    ["DELETE", "/api/mcp-connection/shared", "Bearer action-a-ws", "ws"],
  ])
  expect(activateOrganization).not.toHaveBeenCalled()
})

test("MCP writes name the selected cluster and the exact change", async () => {
  const cluster = crypto.randomUUID()
  const scope = { installationId: cluster, organizationId: "a" }
  const operation = crypto.randomUUID()
  const calls = []
  globalThis.fetch = async (_, { headers, method }) => {
    calls.push([
      method,
      headers.get("X-AgentZ-Installation-ID"),
      headers.get("Idempotency-Key"),
      headers.get("If-Match"),
    ])
    return Response.json({})
  }
  const input = {
    name: "shared",
    endpoint_url: "https://mcp.corp.internal/mcp",
    extra_headers: [],
    auth_mode: "none",
  }
  expect((await submitScopedMcpFormAction(scope, operation, input)).success).toBe(true)
  const deleted = await deleteScopedMcpFormAction(scope, "shared", {}, deletionForm(operation))
  expect(deleted.success).toBe(true)
  expect(calls).toEqual([
    ["POST", cluster, operation, null],
    ["DELETE", cluster, operation, "1"],
  ])
})

test("switching MCP authentication keeps only the chosen credentials", async () => {
  const scope = { organizationId: "a" }
  const input = {
    name: "shared",
    endpoint_url: "https://mcp.test",
    extra_headers: [],
    bearer_token: "unused-in-oauth",
    bearer_location_header_name: "X-Token",
    oauth_client_id: "client",
    oauth_client_secret: "unused-in-bearer",
  }
  const bodies = []
  globalThis.fetch = async (_, { body }) => {
    bodies.push(JSON.parse(body))
    return Response.json({})
  }
  for (const auth_mode of ["bearer", "none"]) {
    await submitScopedMcpFormAction(scope, crypto.randomUUID(), { ...input, auth_mode })
  }
  expect(bodies[0].auth).toEqual({ bearer: { location: { header: { name: "X-Token" } } } })
  expect(bodies[0].credentials).toEqual({ bearer: { token: input.bearer_token } })
  expect(bodies[1].auth).toEqual({})
  expect(bodies[1].credentials).toEqual({})
})

test("invalid MCP input never switches organizations or writes to the gateway", async () => {
  const result = await submitScopedMcpFormAction({ organizationId: "a" }, crypto.randomUUID(), {
    name: "shared",
    endpoint_url: "https://mcp.test",
    extra_headers: [],
    auth_mode: "bearer",
  })
  expect(result.error.errors).toContainEqual({
    field: "bearer_token",
    message: "Token is required",
  })
  expect(requests).toHaveLength(0)
  expect(activateOrganization).not.toHaveBeenCalled()
})

test("revoked organization returns a serializable form error without issuing a request", async () => {
  const result = await deleteScopedMcpFormAction(
    { organizationId: "revoked" },
    "shared",
    {},
    deletionForm()
  )
  expect(JSON.parse(JSON.stringify(result))).toEqual({
    error: { code: "forbidden", message: "Organization access is unavailable" },
  })
  expect(requests).toHaveLength(0)
})

test("the sandbox list, editor and mutations stay on the page organization after a tab switch", async () => {
  const { deleteSandboxFormAction, saveSandboxAction } =
    await import("@/features/sandboxes/actions")
  const { findSandbox, listSandboxesCachedQuery } = await import("@/data/sandbox.queries")
  const scope = { organizationId: "a", basePath: "/orgs/acme/sandboxes" }
  const writes = []
  globalThis.fetch = (url, init) => {
    if (init.method !== "GET") {
      writes.push([init.headers.get("Idempotency-Key"), init.headers.get("If-Match")])
    }
    return gatewayFetch(url, init)
  }
  const model = { scope: "Organisation", provider: "shared", model: "small" }
  const form = {
    name: "shared",
    packages: [],
    skills: [],
    allowedHosts: [],
    mcpConnectionRefs: [],
    inference: { models: [model], default_model: model },
  }
  await listSandboxesCachedQuery({}, scope)
  await findSandbox("shared", scope)
  const create = crypto.randomUUID()
  const update = crypto.randomUUID()
  const remove = crypto.randomUUID()
  const revision = '"original"'
  expect(await saveSandboxAction(scope, "create", form, create)).toEqual({ success: true })
  expect(await saveSandboxAction({ ...scope, revision }, "update", form, update)).toEqual({
    success: true,
  })
  const deletion = new FormData()
  deletion.set("operation", remove)
  deletion.set("revision", revision)
  expect(await deleteSandboxFormAction(scope, "shared", {}, deletion)).toEqual({ success: true })
  expect(writes).toEqual([
    [create, null],
    [update, revision],
    [remove, revision],
  ])
  expect(requests.map((request) => request.slice(2))).toEqual([
    ["Bearer private-a-org", null],
    ...Array(4).fill(["Bearer action-a-org", null]),
  ])
})
