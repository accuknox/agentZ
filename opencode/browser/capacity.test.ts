import { test } from "node:test"
import assert from "node:assert/strict"
import { Capacity } from "./capacity.ts"

const MiB = 1024 * 1024
const never = new AbortController().signal

function pod(pages = 1) {
  return new Capacity({ pages: () => pages, reclaim: async () => {} }, () => ({
    limit: 2048 * MiB,
    used: 100 * MiB,
    nodeFree: 9999 * MiB,
  }))
}

test("the agent can exhaust the pod before the browser opens its first page", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout", "setInterval"] })
  const capacity = pod(0)
  capacity.reportAgent(1900 * MiB)
  const refused = assert.rejects(capacity.acquire("a", never, 8000), /memory is low/)
  assert.equal(capacity.admitPopup("a"), undefined)
  t.mock.timers.tick(8000)
  await refused
})

test("queued callers take turns as memory becomes available", async () => {
  const capacity = pod()
  capacity.reportAgent(1900 * MiB)
  const order: string[] = []
  const open = async (caller: string) => {
    const release = await capacity.acquire(caller, never, 8000)
    order.push(caller)
    release()
  }
  const waiting = ["a", "a", "a", "b", "c"].map(open)
  capacity.reportAgent(300 * MiB)
  await Promise.all(waiting)
  assert.deepEqual(order, ["a", "b", "c", "a", "a"])
})

test("a popup storm is throttled without blocking ordinary opens or other callers", async () => {
  const capacity = pod()
  for (let i = 0; i < 100; i++) capacity.admitPopup("a")?.()
  assert.equal(capacity.admitPopup("a"), undefined)
  const other = capacity.admitPopup("b")
  assert.ok(other)
  other()
  const release = await capacity.acquire("a", never, 8000)
  release()
})
