import { afterEach, expect, mock, test } from "bun:test"
import { drizzle } from "drizzle-orm/bun-sqlite"
import { sqliteTable, text } from "drizzle-orm/sqlite-core"
import { UnsecuredJWT } from "jose"
import { browserCall } from "@/lib/gateway/call"
import {
  clearGatewayTokens,
  getGatewayToken,
  gatewayAuthenticatedFetch,
} from "@/lib/gateway/browser-runtime"
import { getInferenceProvider, watchInferenceProviders } from "@/lib/gateway/client"

const redirect = mock()
mock.module("@/lib/sign-in-redirect", () => ({ clientRedirectToSignIn: redirect }))

const session = {
  activeOrganizationId: "b",
  organizations: [{ id: "a" }, { id: "b" }],
  session: { session: { id: "session" }, user: { id: "user", name: "User" } },
}

mock.module("server-only", () => ({}))
const db = drizzle(":memory:")
const workspaces = sqliteTable("workspaces", {
  id: text("id"),
  organizationId: text("organization_id"),
  deletedAt: text("deleted_at"),
})
db.run("CREATE TABLE workspaces (id TEXT, organization_id TEXT, deleted_at TEXT)")
db.run(
  "INSERT INTO workspaces VALUES ('ws-a', 'a', NULL), ('ws-b', 'b', NULL), ('old', 'a', 'deleted')"
)
mock.module("@/db", () => ({ getDB: () => db, schema: { workspaces } }))
mock.module("@/data/organizations", () => ({
  getOrganizationSession: async () => session,
  getPrivateOrganizationSession: async () => session,
}))
mock.module("@/lib/auth", () => ({
  getAuth: () => ({ $context: { getPlugin: () => ({}) } }),
}))
mock.module("better-auth/plugins/jwt", () => ({
  resolveSigningKey: async () => null,
  signJWT: async (_, { payload }) =>
    new UnsecuredJWT(payload).setJti(crypto.randomUUID()).setExpirationTime("5m").encode(),
}))

const { GET } = await import("@/app/api/gateway/token/route")
const originalFetch = globalThis.fetch

afterEach(() => {
  clearGatewayTokens()
  redirect.mockClear()
  globalThis.fetch = originalFetch
})

function mint(query) {
  return GET(new Request(`https://web.test/api/gateway/token?${query}`))
}

function serveGateway(respond, tokenEndpoint = GET) {
  globalThis.fetch = async (input) => {
    if (input === "/api/gateway/base-url") return Response.json({ baseUrl: "https://gateway.test" })
    if (typeof input === "string")
      return tokenEndpoint(new Request(new URL(input, "https://web.test")))
    const bearer = input.headers.get("Authorization").split(" ")[1]
    return respond(input, UnsecuredJWT.decode(bearer).payload)
  }
}

test("revoked membership fails without falling back to the active organization", async () => {
  expect((await mint("organization_id=revoked")).status).toBe(403)
  serveGateway(() => {
    throw new Error("unexpected gateway call")
  })
  await expect(getGatewayToken(undefined, "revoked")).rejects.toThrow(
    "Failed to load gateway token"
  )
  expect(redirect).not.toHaveBeenCalled()
})

test("a cancelled mint cannot redirect the next page, while a live caller still handles session expiry", async () => {
  const controller = new AbortController()
  const pending = Promise.withResolvers()
  serveGateway(mock(), () => pending.promise)
  const invoke = (signal) =>
    gatewayAuthenticatedFetch("https://gateway.test/watch", { signal }, "a")
  const cancelled = invoke(controller.signal)
  const live = invoke()
  controller.abort()
  pending.resolve(new Response(null, { status: 401 }))
  const [aborted, expired] = await Promise.allSettled([cancelled, live])
  expect(aborted.reason.name).toBe("AbortError")
  expect(expired.reason.message).toBe("Unauthorized")
  expect(redirect).toHaveBeenCalledTimes(1)
})

test("private token minting checks the requested organization and defaults to the active one", async () => {
  const { privateGatewayAuthToken } = await import("@/lib/gateway/auth")
  const token = await privateGatewayAuthToken(undefined, "a")
  expect(UnsecuredJWT.decode(token).payload).toMatchObject({
    organization_id: "a",
    scope_type: "organization",
    scope_id: "a",
    browser_session_id: "session",
  })
  await expect(privateGatewayAuthToken(undefined, "revoked")).rejects.toThrow(
    "Organization access is unavailable"
  )
  expect(UnsecuredJWT.decode(await privateGatewayAuthToken()).payload.organization_id).toBe("b")
})

test("organization and workspace IDs must be nonempty and bounded when supplied", async () => {
  for (const id of ["", "a".repeat(129)]) {
    expect((await mint(`organization_id=${id}`)).status).toBe(400)
    expect((await mint(`workspace_id=${id}`)).status).toBe(400)
  }
})

test("concurrent reads of a same-named provider use separate organization tokens", async () => {
  serveGateway((request, claims) => {
    expect(request.headers.has("X-AgentZ-Organization-ID")).toBe(false)
    return Response.json({ owner: claims.organization_id, tokenId: claims.jti })
  })
  const read = async (organizationId) => {
    const { data } = await getInferenceProvider({
      ...browserCall(organizationId ? { organizationId } : undefined),
      path: { providerName: "shared" },
      throwOnError: true,
    })
    return data
  }
  const [a, b, repeated, active] = await Promise.all([read("a"), read("b"), read("a"), read()])
  expect(a.owner).toBe("a")
  expect(b.owner).toBe("b")
  expect(repeated).toEqual(a)
  expect(active.owner).toBe("b")
  expect(active.tokenId).not.toBe(b.tokenId)
})

test("a 401 refreshes only the rejected watch's organization and replays its body", async () => {
  const attempts = []
  serveGateway(async (request, claims) => {
    attempts.push([claims.organization_id, claims.jti, await request.json()])
    return attempts.length === 1
      ? new Response(null, { status: 401 })
      : new Response("data: {}\n\n")
  })
  const other = await getGatewayToken(undefined, "b")
  const { stream } = await watchInferenceProviders({
    ...browserCall({ organizationId: "a" }),
    baseUrl: "https://gateway.test",
    body: {},
    sseMaxRetryAttempts: 1,
  })
  expect(await Array.fromAsync(stream)).toEqual([{}])
  expect(attempts.map(([org, , body]) => [org, body])).toEqual([
    ["a", {}],
    ["a", {}],
  ])
  expect(attempts[1][1]).not.toBe(attempts[0][1])
  expect(await getGatewayToken(undefined, "b")).toBe(other)
})

test("workspace tokens require a live workspace in the requested or active organization", async () => {
  serveGateway((request, claims) => {
    expect(request.headers.get("X-AgentZ-Workspace-ID")).toBe(claims.scope_id)
    return Response.json(claims)
  })
  for (const [workspace, org] of [
    ["ws-a", "a"],
    ["ws-b", undefined],
  ]) {
    const { data } = await getInferenceProvider({
      ...browserCall(org ? { workspaceId: workspace, organizationId: org } : workspace),
      path: { providerName: "shared" },
      throwOnError: true,
    })
    expect(data).toMatchObject({
      organization_id: org ?? "b",
      scope_type: "workspace",
      scope_id: workspace,
    })
  }
  expect((await mint("workspace_id=ws-b&organization_id=a")).status).toBe(401)
  expect((await mint("workspace_id=old&organization_id=a")).status).toBe(401)
  expect((await mint("workspace_id=ws-a")).status).toBe(401)
})

test("a token endpoint that ignores organization_id cannot redirect a pinned request", async () => {
  const gateway = mock(() => Response.json({}))
  serveGateway(gateway, () => mint("")) // Older replicas ignore organization_id.
  const read = () =>
    getInferenceProvider({
      ...browserCall({ organizationId: "a" }),
      path: { providerName: "shared" },
      throwOnError: true,
    })
  await expect(read()).rejects.toThrow("Gateway token belongs to a different organization")
  expect(gateway).not.toHaveBeenCalled()
  serveGateway((_, claims) => Response.json({ owner: claims.organization_id }))
  expect((await read()).data.owner).toBe("a")
})

test("a rejected request is not replayed with an older replica's active-organization token", async () => {
  const gateway = mock(() => new Response(null, { status: 401 }))
  let mints = 0
  serveGateway(gateway, (request) => (++mints === 1 ? GET(request) : mint("")))
  await expect(
    gatewayAuthenticatedFetch("https://gateway.test/watch", { method: "POST" }, "a")
  ).rejects.toThrow("Gateway token belongs to a different organization")
  expect(gateway).toHaveBeenCalledTimes(1)
})
