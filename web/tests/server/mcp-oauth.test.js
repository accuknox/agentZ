import { expect, mock, test } from "bun:test"

const set = mock()
mock.module("server-only", () => ({}))
mock.module("next/headers", () => ({ cookies: async () => ({ set }) }))
mock.module("@/lib/env", () => ({ getEnv: () => ({ MCP_OAUTH_COOKIE_SECRET: "test" }) }))
mock.module("@/lib/gateway/server-base-url", () => ({ serverWebBaseURL: () => "https://app.test" }))
const initiator = { organizationId: "a", userId: "user", sessionId: "session" }
mock.module("@/lib/gateway/auth", () => ({ currentGatewayAuthContext: async () => initiator }))
const sdk = await import("@modelcontextprotocol/client")
mock.module("@modelcontextprotocol/client", () => ({
  ...sdk,
  auth: async (provider) => {
    provider.saveCodeVerifier("test-verifier")
    provider.redirectToAuthorization(new URL("https://login.test/authorize"))
    return "REDIRECT"
  },
}))
const state = await import("@/lib/oauth-state")
const seal = mock(state.sealOAuthState)
mock.module("@/lib/oauth-state", () => ({ ...state, sealOAuthState: seal }))
const { startOAuth } = await import("@/data/oauth")
const { openPendingOAuthState, mcpOAuthCookieName } = await import("@/lib/mcp-oauth")

const operation = {
  kind: "create",
  workspaceId: "ws",
  form: {
    name: "example",
    authMode: "oauth",
    endpoint: { url: "https://1.1.1.1/mcp", headers: {}, insecure_skip_verify: false },
    oauth: { clientId: "client", clientSecret: "test-secret" },
  },
}
test("MCP writes the exact sealed state that passed the cookie budget", async () => {
  const result = await startOAuth(operation)
  expect(result.status).toBe("oauth_pending")
  const [name, value, options] = set.mock.calls[0]
  expect(name).toBe(mcpOAuthCookieName)
  expect(options.httpOnly).toBe(true)
  expect(await openPendingOAuthState(value)).toMatchObject({
    initiator,
    operation,
    flowId: result.oauth.flowId,
  })
  expect(seal).toHaveBeenCalledTimes(1)
  expect(value).toBe(await seal.mock.results[0].value)
})
test("oversized pending state never reaches the cookie store", async () => {
  set.mockClear()
  const result = await startOAuth({
    ...operation,
    form: { ...operation.form, name: "x".repeat(3000) },
  })
  expect(result.error.code).toBe("cookie_too_large")
  expect(set).not.toHaveBeenCalled()
})
