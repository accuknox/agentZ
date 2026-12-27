import { beforeEach, expect, mock, test } from "bun:test"

const jar = new Map()
const set = mock((name, value) => jar.set(name, value))
const getAll = () => [...jar].map(([name, value]) => ({ name, value }))
const remove = mock(({ name }) => jar.delete(name))
mock.module("server-only", () => ({}))
mock.module("next/headers", () => ({ cookies: async () => ({ delete: remove, getAll, set }) }))
const revalidateTag = mock()
mock.module("next/cache", () => ({ revalidateTag }))
mock.module("@/data/gateway", () => ({
  serverCall: (workspaceId, organizationId) => ({ scope: { organizationId, workspaceId } }),
}))
const completeAuthorization = mock()
const getAuthorization = mock()
const cancelAuthorization = mock()
mock.module("@/lib/gateway/client", () => ({
  cancelAuthorization,
  completeAuthorization,
  getAuthorization,
}))
mock.module("@/data/cache", () => ({ mcpsTag: "mcps", secretsTag: "secrets" }))
const { startedAuthorization } = await import("@/data/oauth")
const callback = await import("@/app/mcps/oauth/callback/route")
const pendingRoute = await import("@/app/mcps/oauth/pending/route")

const id = "0193f0a0-0000-4000-8000-000000000001"
const cookieName = `agentz-oauth-${id}`
const scope = { organizationId: "org-1", workspaceId: "ws-1" }
const url = "https://login.test/authorize?state=synthetic-state"
const code = "synthetic-code-1"

beforeEach(async () => {
  for (const fn of [completeAuthorization, getAuthorization, cancelAuthorization, revalidateTag])
    fn.mockReset()
  set.mockClear()
  remove.mockClear()
  jar.clear()
  await startedAuthorization(scope, { challenge: { url }, id, message: "", state: "waiting" })
})

async function answer(query) {
  const response = await callback.GET(
    new Request(`https://app.test/mcps/oauth/callback?${new URLSearchParams(query)}`)
  )
  expect(response.headers.get("cache-control")).toBe("no-store")
  expect(response.headers.get("referrer-policy")).toBe("no-referrer")
  const location = response.headers.get("location")
  expect(location).not.toContain(code)
  return new URLSearchParams(location.split("?")[1])
}

test("the browser keeps only which sign-in it started", () => {
  const [name, value, options] = set.mock.calls[0]
  expect(name).toBe(cookieName)
  expect(JSON.parse(value)).toEqual({ id, state: "synthetic-state", ...scope })
  expect(options).toMatchObject({ httpOnly: true, maxAge: 900, path: "/mcps/oauth" })
})

test("the callback relays the code once, for the scope that started it", async () => {
  completeAuthorization.mockResolvedValueOnce({
    data: { message: "Signed in.", state: "completed" },
  })
  const result = await answer({ code, iss: "https://login.test", state: "synthetic-state" })
  expect(result.get("status")).toBe("success")
  expect(result.get("flowId")).toBe(id)
  expect(completeAuthorization).toHaveBeenCalledTimes(1)
  expect(completeAuthorization.mock.calls[0][0]).toMatchObject({
    body: { code, issuer: "https://login.test", state: "synthetic-state" },
    scope,
  })
  expect(jar.has(cookieName)).toBe(false)
  expect(remove).toHaveBeenCalledWith({ name: cookieName, path: "/mcps/oauth" })
})

test("a lost response is looked up without sending the code again", async () => {
  const error = { code: "cluster_unavailable", message: "The connection was lost" }
  completeAuthorization.mockResolvedValueOnce({ error, response: { status: 503 } })
  getAuthorization.mockResolvedValueOnce({ data: { message: "Signed in.", state: "completed" } })
  const result = await answer({ code, state: "synthetic-state" })
  expect(result.get("status")).toBe("success")
  expect(completeAuthorization).toHaveBeenCalledTimes(1)
  expect(getAuthorization.mock.calls[0][0].path).toEqual({ authorizationId: id })
})

test("an uncertain save is looked up until it is decided", async () => {
  const error = { code: "configuration_unavailable", message: "Not saved yet." }
  const unavailable = { error, response: { status: 503 } }
  completeAuthorization.mockResolvedValueOnce(unavailable)
  getAuthorization.mockResolvedValueOnce(unavailable)
  getAuthorization.mockResolvedValueOnce({ data: { message: "Signed in.", state: "completed" } })
  const result = await answer({ code, state: "synthetic-state" })
  expect(result.get("status")).toBe("success")
  expect(completeAuthorization).toHaveBeenCalledTimes(1)
  expect(getAuthorization).toHaveBeenCalledTimes(2)
})

test("a lookup that is refused ends the sign-in", async () => {
  const lost = { code: "internal_error", message: "Unexpected error" }
  const refused = { code: "configuration_conflict", message: "Review it." }
  completeAuthorization.mockResolvedValueOnce({ error: lost, response: { status: 500 } })
  getAuthorization.mockResolvedValueOnce({ error: refused, response: { status: 409 } })
  const result = await answer({ code, state: "synthetic-state" })
  expect(result.get("status")).toBe("error")
  expect(result.get("message")).toBe("Review it.")
  expect(getAuthorization).toHaveBeenCalledTimes(1)
})

test("a refused sign-in is final", async () => {
  const error = { code: "oauth_failed", message: "Start again." }
  completeAuthorization.mockResolvedValueOnce({ error, response: { status: 409 } })
  const result = await answer({ error: "access_denied", state: "synthetic-state" })
  expect(result.get("status")).toBe("error")
  expect(result.get("message")).toBe("Start again.")
  expect(completeAuthorization.mock.calls[0][0].body).toEqual({
    code: undefined,
    error: "refused",
    issuer: undefined,
    state: "synthetic-state",
  })
  expect(getAuthorization).not.toHaveBeenCalled()
})

test("a callback in another browser is refused", async () => {
  jar.clear()
  const result = await answer({ code, state: "synthetic-state" })
  expect(result.get("status")).toBe("error")
  expect(completeAuthorization).not.toHaveBeenCalled()
})

async function cancel(flowId = id) {
  const response = await pendingRoute.POST(
    new Request(`https://app.test/mcps/oauth/pending?flowId=${flowId}`, { method: "POST" })
  )
  expect(response.headers.get("cache-control")).toBe("no-store")
  return response
}

test("a canceled sign-in is forgotten", async () => {
  cancelAuthorization.mockResolvedValueOnce({ data: { message: "Canceled.", state: "failed" } })
  const response = await cancel()
  expect(await response.json()).toEqual({ message: "Canceled.", state: "failed" })
  expect(cancelAuthorization.mock.calls[0][0]).toMatchObject({
    path: { authorizationId: id },
    scope,
  })
  expect(jar.has(cookieName)).toBe(false)
  expect(revalidateTag).not.toHaveBeenCalled()
})

test("a sign-in that was saved before its cancellation is reported as completed", async () => {
  cancelAuthorization.mockResolvedValueOnce({
    data: { message: "Signed in.", state: "completed", warning: { message: "Unused host." } },
  })
  const response = await cancel()
  expect(await response.json()).toEqual({
    message: "Signed in.",
    state: "completed",
    warning: "Unused host.",
  })
  expect(jar.has(cookieName)).toBe(false)
  expect(revalidateTag.mock.calls.map(([tag]) => tag)).toEqual(["mcps", "secrets"])
})

test.each([
  ["a running exchange", "conflict", 409],
  ["a server error", "internal_error", 500],
  ["an unavailable target", "cluster_unavailable", 503],
  ["a lost response", "network_error", undefined],
])("%s keeps the sign-in pending until it is decided", async (_, code, status) => {
  const cookie = jar.get(cookieName)
  cancelAuthorization.mockResolvedValueOnce({
    error: { code, message: "Not yet." },
    response: status && { status },
  })
  expect((await cancel()).status).toBe(409)
  expect(jar.get(cookieName)).toBe(cookie)
  cancelAuthorization.mockResolvedValueOnce({ data: { message: "Signed in.", state: "completed" } })
  expect(await (await cancel()).json()).toMatchObject({ state: "completed" })
  expect(jar.has(cookieName)).toBe(false)
})

test.each([
  ["oauth_failed", 409],
  ["oauth_foreign", 403],
  ["not_found", 404],
])("a cancellation refused with %s ends the sign-in", async (code, status) => {
  const error = { code, message: "Start again." }
  cancelAuthorization.mockResolvedValueOnce({ error, response: { status } })
  expect(await (await cancel()).json()).toEqual({ message: "Start again.", state: "failed" })
  expect(jar.has(cookieName)).toBe(false)
})

test("a sign-in this browser does not hold cannot be canceled", async () => {
  const response = await cancel("0193f0a0-0000-4000-8000-000000000009")
  expect(await response.json()).toMatchObject({ state: "failed" })
  expect(cancelAuthorization).not.toHaveBeenCalled()
  expect(jar.has(cookieName)).toBe(true)
})

const second = "0193f0a0-0000-4000-8000-000000000002"
const secondScope = { organizationId: "org-2", workspaceId: "ws-2" }
const startSecond = () =>
  startedAuthorization(secondScope, {
    challenge: { url: "https://login.test/authorize?state=second-state" },
    id: second,
    message: "",
    state: "waiting",
  })
const signedIn = { data: { message: "Signed in.", state: "completed" } }

test.each([
  ["cancellation", cancelAuthorization, () => cancel()],
  ["callback", completeAuthorization, () => answer({ code, state: "synthetic-state" })],
])("a late %s response leaves a newer sign-in alone", async (_, call, request) => {
  const { promise, resolve } = Promise.withResolvers()
  call.mockReturnValueOnce(promise)
  const late = request()
  await startSecond()
  resolve(signedIn)
  await late
  expect([...jar.keys()]).toEqual([`agentz-oauth-${second}`])
  completeAuthorization.mockResolvedValueOnce(signedIn)
  const result = await answer({ code, state: "second-state" })
  expect(result.get("status")).toBe("success")
  expect(result.get("flowId")).toBe(second)
  expect(completeAuthorization.mock.lastCall[0].scope).toEqual(secondScope)
  expect(jar.size).toBe(0)
})

test.each([
  ["first", [id, second]],
  ["second", [second, id]],
])("each callback finishes its own sign-in when the %s answers first", async (_, order) => {
  await startSecond()
  const flows = { [id]: ["synthetic-state", scope], [second]: ["second-state", secondScope] }
  for (const [index, flowId] of order.entries()) {
    const [state, owner] = flows[flowId]
    completeAuthorization.mockResolvedValueOnce(signedIn)
    expect((await answer({ code, state })).get("flowId")).toBe(flowId)
    expect(completeAuthorization.mock.lastCall[0]).toMatchObject({ body: { state }, scope: owner })
    expect(jar.size).toBe(1 - index)
  }
})

test.each([{ code, state: "unknown-state" }, { error: "access_denied" }])(
  "a callback that names no sign-in from this browser ends none: %j",
  async (query) => {
    const result = await answer(query)
    expect(result.get("status")).toBe("error")
    expect(result.has("flowId")).toBe(false)
    expect(completeAuthorization).not.toHaveBeenCalled()
    expect(jar.has(cookieName)).toBe(true)
  }
)

test("a malformed cookie does not hide a valid sign-in", async () => {
  const valid = jar.get(cookieName)
  jar.clear()
  jar.set("agentz-oauth-broken", "{").set(cookieName, valid)
  completeAuthorization.mockResolvedValueOnce(signedIn)
  expect((await answer({ code, state: "synthetic-state" })).get("flowId")).toBe(id)
})

test("a cluster that needs an encrypted client opens no popup yet", async () => {
  jar.clear()
  const pending = { cluster_name: "East", descriptor: "", encryption_key: {}, fingerprint: "", id }
  const start = await startedAuthorization(scope, {
    id,
    message: "",
    prepared: pending,
    state: "client_required",
  })
  expect(start).toEqual({ prepared: pending, status: "client_required" })
  expect(jar.size).toBe(0)
})
