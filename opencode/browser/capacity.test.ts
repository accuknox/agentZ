import { afterEach, beforeEach, mock, test } from "node:test"
import assert from "node:assert/strict"
import { Capacity, type Memory } from "./capacity.ts"

import { workingSet } from "../config/lib/working-set.ts"

const MiB = 1024 * 1024
const never = new AbortController().signal

function pod(memory: Partial<Memory> = {}) {
  const host = { open: 1, idle: 0 }
  const reading: Memory = {
    limit: 2048 * MiB,
    used: 300 * MiB,
    nodeFree: 9999 * MiB,
    ...memory,
  }
  const capacity = new Capacity(
    {
      pages: () => host.open,
      reclaim: async () => {
        if (!host.idle) return
        host.idle--
        host.open--
        if (reading.used) reading.used -= 200 * MiB
      },
    },
    () => reading
  )
  return { capacity, host, reading }
}

beforeEach(() => mock.timers.enable({ apis: ["Date", "setTimeout", "setInterval"] }))
afterEach(() => mock.timers.reset())

test("working set leaves out cache the kernel can drop and rejects malformed reports", () => {
  assert.equal(workingSet("4000\n", "anon 1\ninactive_file 3000\n"), 1000)
  assert.equal(workingSet("max", "inactive_file 1"), undefined)
  assert.equal(workingSet("123", "anon 3"), undefined)
})

test("an exhausted pod refuses even the first page while the worker reads ample memory", async () => {
  const { capacity, host, reading } = pod({ used: 11 * MiB })
  host.open = 0
  capacity.reportAgent(1807 * MiB)
  const refused = assert.rejects(capacity.acquire("a", never, 8000), /memory is low/)
  assert.equal(capacity.admitPopup("a"), undefined)
  mock.timers.tick(8000)
  await refused
  reading.used = 11 * MiB
  capacity.reportAgent(400 * MiB)
  ;(await capacity.acquire("a", never, 8000))()
})

test("concurrent opens cannot spend the same memory", async () => {
  const { capacity } = pod()
  capacity.reportAgent(500 * MiB)
  // 1248 MiB are free, 992 above the headroom: room for three reservations.
  const releases: (() => void)[] = []
  for (let i = 0; i < 5; i++)
    void capacity.acquire("caller" + i, never, 8000).then((release) => releases.push(release))
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(releases.length, 3)
  releases[0]()
  releases[0]()
  await Promise.resolve()
  await Promise.resolve()
  assert.equal(releases.length, 4)
})

test("callers take turns regardless of how much each has queued", async () => {
  const { capacity, reading } = pod({ used: 1700 * MiB })
  const order: string[] = []
  const open = async (caller: string) => {
    const release = await capacity.acquire(caller, never, 8000)
    order.push(caller)
    await Promise.resolve()
    release()
  }
  const all = ["a", "a", "a", "b", "c"].map(open)
  // Leaves room for one reservation at a time.
  reading.used = 1148 * MiB
  capacity.reportAgent(300 * MiB)
  await Promise.all(all)
  assert.deepEqual(order, ["a", "b", "c", "a", "a"])
})

test("a cancelled wait never takes the room it was waiting for", async () => {
  const { capacity } = pod()
  capacity.reportAgent(1400 * MiB)
  const stop = new AbortController()
  const stopped = assert.rejects(capacity.acquire("a", stop.signal, 8000), /stopped/)
  stop.abort(new Error("stopped"))
  await stopped
  // Exactly one reservation fits.
  capacity.reportAgent(1200 * MiB)
  ;(await capacity.acquire("b", never, 8000))()
  await assert.rejects(capacity.acquire("a", stop.signal, 8000), /stopped/)
})

test("queued work reclaims an idle page", async () => {
  const { capacity, host } = pod({ used: 1000 * MiB })
  host.open = 5
  host.idle = 3
  capacity.reportAgent(700 * MiB)
  const waiting = capacity.acquire("a", never, 8000)
  await new Promise<void>((resolve) => setImmediate(resolve))
  mock.timers.tick(1000)
  ;(await waiting)()
  assert.equal(host.idle, 2)
})

test("growth after navigation reclaims idle pages until the headroom returns, then sleeps", async () => {
  const { capacity, host, reading } = pod()
  host.open = 4
  host.idle = 3
  capacity.reportAgent(500 * MiB)
  capacity.reserve()()
  reading.used = 1600 * MiB
  const step = async () => {
    mock.timers.tick(1000)
    await new Promise<void>((resolve) => setImmediate(resolve))
    capacity.reportAgent(500 * MiB)
  }
  for (let i = 0; i < 6; i++) await step()
  // 1600 MiB to 1200 leaves 348 free, so the third idle page survives.
  assert.equal(host.idle, 1)
  host.open = 0
  await step()
  host.idle = 9
  reading.used = 2000 * MiB
  await step()
  assert.equal(host.idle, 9)
})

test("a popup storm is throttled without blocking ordinary opens or other callers", async () => {
  const { capacity } = pod()
  capacity.reportAgent(100 * MiB)
  const storm = (caller: string) => {
    let admitted = 0
    for (let i = 0; i < 100; i++) {
      const release = capacity.admitPopup(caller)
      if (release) admitted++
      release?.()
    }
    return admitted
  }
  assert.equal(storm("a"), 10)
  assert.equal(storm("b"), 10)
  mock.timers.tick(5000)
  assert.equal(storm("a"), 1)
  ;(await capacity.acquire("a", never, 8000))()
})

test("without a current report half of the budget stays with the agent", async () => {
  const { capacity, reading } = pod({ used: 300 * MiB })
  ;(await capacity.acquire("a", never, 8000))()
  reading.used = 700 * MiB
  const refused = assert.rejects(capacity.acquire("a", never, 2000), /memory is low/)
  mock.timers.tick(2000)
  await refused
  capacity.reportAgent(300 * MiB)
  ;(await capacity.acquire("a", never, 2000))()
  mock.timers.tick(10_000)
  assert.equal(capacity.admitPopup("a"), undefined)
})

test("an unreadable cgroup bounds pages by estimate and a busy node by its free memory", () => {
  const { capacity, host, reading } = pod({ used: undefined })
  host.open = 1
  assert.ok(capacity.admitPopup("a"))
  const other = pod({ used: undefined })
  other.host.open = 2
  assert.equal(other.capacity.admitPopup("a"), undefined)
  reading.used = 300 * MiB
  reading.nodeFree = 300 * MiB
  assert.equal(capacity.admitPopup("a"), undefined)
})
