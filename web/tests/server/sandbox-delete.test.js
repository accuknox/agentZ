import { beforeEach, expect, mock, test } from "bun:test"
import { createClient, createConfig } from "@/lib/gateway/client/client"

const requests = []
const invalidated = []
let deleteResponse

const client = createClient(
  createConfig({
    baseUrl: "http://gateway.test",
    fetch: async (input, init) => {
      expect(new Headers(init?.headers).get("X-AgentZ-Workspace-ID")).toBe("ws-1")
      requests.push(`${init?.method} ${new URL(String(input)).pathname}`)
      return deleteResponse()
    },
  })
)

mock.module("server-only", () => ({}))
mock.module("next/cache", () => ({ updateTag: (tag) => invalidated.push(`tag:${tag}`) }))
mock.module("@/data/route-memory", () => ({
  invalidateRoute: async (path) => invalidated.push(`route:${path}`),
}))
mock.module("@/data/gateway", () => ({
  serverCall: ({ workspaceId }) => ({
    client,
    headers: workspaceId ? { "X-AgentZ-Workspace-ID": workspaceId } : undefined,
  }),
  gatewayAction: () => {
    throw new Error("unused")
  },
}))

const { deleteSandboxFormAction } = await import("@/features/sandboxes/actions")
const scope = { basePath: "/orgs/acme/sandboxes", workspaceId: "ws-1" }

beforeEach(() => {
  requests.length = 0
  invalidated.length = 0
})

test("successful delete makes one gateway request and invalidates caches and route", async () => {
  deleteResponse = () => new Response(null, { status: 204 })

  expect(await deleteSandboxFormAction(scope, "dev", {}, new FormData())).toEqual({ success: true })
  expect(requests).toEqual(["DELETE /api/sandbox/dev"])
  expect(invalidated).toEqual([
    "route:/orgs/acme/sandboxes/update/dev",
    "tag:sandboxes",
    "tag:skills",
  ])
})

test("referenced conflict surfaces the gateway error without invalidating", async () => {
  const error = { code: "sandbox_referenced", message: "sandbox is referenced by agent a" }
  deleteResponse = () => Response.json(error, { status: 409 })

  expect(await deleteSandboxFormAction(scope, "dev", {}, new FormData())).toEqual({ error })
  expect(requests).toEqual(["DELETE /api/sandbox/dev"])
  expect(invalidated).toEqual([])
})

test("invalid name never reaches the gateway", async () => {
  expect(await deleteSandboxFormAction(scope, "Not Valid", {}, new FormData())).toEqual({
    error: { code: "INVALID_FORM", message: "Invalid sandbox name" },
  })
  expect(requests).toEqual([])
  expect(invalidated).toEqual([])
})
