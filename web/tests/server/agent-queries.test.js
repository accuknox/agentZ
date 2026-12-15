import assert from "node:assert/strict"
import { mock, test } from "bun:test"

const calls = []
const agent = { name: "test", capabilities: { share: true } }
const client = {
  get({ url, query }) {
    calls.push([url.split("/").at(-1), query?.page_token])
    return { data: { agents: [agent], targets: [], shares: [], owner_user_id: "owner" } }
  },
}

mock.module("server-only", () => ({}))
mock.module("next/cache", () => ({ cacheTag() {}, cacheLife() {} }))
mock.module("@/data/gateway", () => ({ privateCall: () => ({ client }), gatewayPage() {} }))

const { getWorkspaceAgent, getWorkspaceAgentDetail } = await import("@/data/agent.queries")
test("management only loads shares for authorized sharing requests", async () => {
  await getWorkspaceAgent("ws", "test")
  assert.deepEqual(calls.splice(0), [["agent", undefined]])

  const detail = await getWorkspaceAgentDetail("ws", "test")
  assert.equal(detail.data.ownerLabel, "owner")
  assert.deepEqual(
    calls.splice(0).map(([name]) => name),
    ["agent", "owner", "access-targets"]
  )

  for (const pageToken of [undefined, "next"]) {
    await getWorkspaceAgentDetail("ws", "test", { pageToken })
    assert.deepEqual(
      calls.splice(0).filter(([name]) => name === "share"),
      [["share", pageToken]]
    )
  }

  agent.capabilities.share = false
  await getWorkspaceAgentDetail("ws", "test", {})
  assert.deepEqual(
    calls.map(([name]) => name),
    ["agent", "owner"]
  )
})
