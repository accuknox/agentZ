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
      resource_version: "1",
    })
  }
  return Response.json({ sandboxes: [], providers: [], mcp_connections: [], next_page_token: "" })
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
mock.module("@/lib/env", () => ({ getEnv: () => ({ MCP_OAUTH_COOKIE_SECRET: "test" }) }))
mock.module("@/lib/gateway/server-base-url", () => ({
  serverGatewayBaseURL: () => "https://gateway.test",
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
const startOAuth = mock()
mock.module("@/data/oauth", () => ({ startOAuth }))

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

test("provider deletion and both MCP reauthentication requests override the active organization", async () => {
  await deleteInferenceProviderAction({ organizationId: "a" }, "shared")
  const result = await reauthenticateMcpAction(
    { organizationId: "a", workspaceId: "ws" },
    "shared",
    "1",
    "replacement"
  )
  expect(result.success).toBe(true)
  expect(requests).toEqual([
    ["DELETE", "/api/inference/provider/shared", "Bearer action-a-org", null],
    ["GET", "/api/mcp-connection/shared", "Bearer action-a-ws", "ws"],
    ["POST", "/api/mcp-connection/shared/reauthenticate", "Bearer action-a-ws", "ws"],
  ])
})

test("a different organization cannot consume the page's pending provider sign-in", async () => {
  const scope = { organizationId: "a" }
  const start = await startInferenceProviderOAuthAction(scope, "ClaudeSubscription")
  expect(start.status).toBe("authorization")
  const state = new URL(start.verificationUri).searchParams.get("state")
  const callback = `http://localhost:54545/callback?code=test&state=${state}`
  const oauthFetch = mock(async () =>
    Response.json({ access_token: "access", refresh_token: "refresh", expires_in: 3600 })
  )
  globalThis.fetch = (url, init) =>
    new URL(url).hostname === "gateway.test" ? gatewayFetch(url, init) : oauthFetch()
  const wrong = await completeClaudeSubscriptionOAuthAction({ organizationId: "active" }, callback)
  expect(wrong.status).toBe("error")
  expect(oauthFetch).not.toHaveBeenCalled()
  const result = await completeClaudeSubscriptionOAuthAction(scope, callback)
  expect(result.status).toBe("connected")
  expect(requests).toEqual([
    ["PUT", "/api/tenant", "Bearer action-a-org", null],
    ["POST", "/api/inference/provider/oauth-ticket", "Bearer action-a-org", null],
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
  const created = await submitScopedMcpFormAction(scope, input)
  expect(created.success).toBe(true)
  const deleted = await deleteScopedMcpFormAction(scope, "shared", {}, new FormData())
  expect(deleted.success).toBe(true)
  expect(requests).toEqual([
    ["POST", "/api/mcp-connection", "Bearer action-a-ws", "ws"],
    ["DELETE", "/api/mcp-connection/shared", "Bearer action-a-ws", "ws"],
  ])
  expect(activateOrganization).not.toHaveBeenCalled()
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
  await submitScopedMcpFormAction(scope, { ...input, auth_mode: "oauth" })
  const { form } = startOAuth.mock.calls.at(-1)[0]
  expect(form.oauth.clientId).toBe("client")
  expect(form).not.toHaveProperty("bearerToken")
  expect(form).not.toHaveProperty("bearerLocation")

  const bodies = []
  globalThis.fetch = async (_, { body }) => {
    bodies.push(JSON.parse(body))
    return Response.json({})
  }
  for (const auth_mode of ["bearer", "none"]) {
    await submitScopedMcpFormAction(scope, { ...input, auth_mode })
  }
  expect(bodies[0].auth).toEqual({ bearer: { location: { header: { name: "X-Token" } } } })
  expect(bodies[0].credentials).toEqual({ bearer: { token: input.bearer_token } })
  expect(bodies[1].auth).toEqual({})
  expect(bodies[1].credentials).toEqual({})
})

test("invalid MCP input never switches organizations or writes to the gateway", async () => {
  const result = await submitScopedMcpFormAction(
    { organizationId: "a" },
    {
      name: "shared",
      endpoint_url: "https://mcp.test",
      extra_headers: [],
      auth_mode: "bearer",
    }
  )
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
    new FormData()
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
  for (const mode of ["create", "update"]) {
    expect(await saveSandboxAction(scope, mode, form)).toEqual({ success: true })
  }
  expect(await deleteSandboxFormAction(scope, "shared", {}, new FormData())).toEqual({
    success: true,
  })
  expect(requests.map((request) => request.slice(2))).toEqual([
    ["Bearer private-a-org", null],
    ...Array(4).fill(["Bearer action-a-org", null]),
  ])
})
