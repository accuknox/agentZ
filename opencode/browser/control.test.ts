import { test } from "node:test"
import assert from "node:assert/strict"
import { BrowserPaused, Control } from "./control.ts"

const tick = () => new Promise((resolve) => setTimeout(resolve, 0))

test("takeover lets current input settle, drops queued steps and admits one viewer", async () => {
  const control = new Control()
  const finish = Promise.withResolvers<void>()
  const click = control.run(null, async () => {
    await finish.promise
    return "clicked"
  })
  const queued = control.run(null, async () => assert.fail("queued step ran"))
  const dropped = assert.rejects(queued, BrowserPaused)
  await tick()
  const takeover = control.begin("viewer")
  assert.equal(control.ready("viewer"), false)
  await assert.rejects(control.begin("second"), /controlling/)
  await assert.rejects(
    control.run(null, async () => {}),
    BrowserPaused
  )
  finish.resolve()
  assert.equal(await click, "clicked")
  await dropped
  assert.ok(await takeover)
  assert.equal(await control.begin("viewer"), false)
  assert.equal(control.ready("second"), false)
  await assert.rejects(control.begin("second"), /controlling/)
})

test("takeover interrupts a slow action before private input starts", async () => {
  const control = new Control()
  const events: string[] = []
  const slow = control.run(null, async (signal) => {
    await new Promise((resolve) => signal.addEventListener("abort", resolve))
    events.push("stopped")
    throw new Error("driver closed")
  })
  const interrupted = assert.rejects(slow, BrowserPaused)
  await tick()
  await control.begin("viewer", async () => {
    events.push("prepare")
  })
  await interrupted
  assert.deepEqual(events, ["stopped", "prepare"])
  await control.run("viewer", async (signal) => assert.equal(signal.aborted, false))
})

const wait = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms))
const agentStep = (control: Control) => control.run(null, async () => {})

async function returned(control: Control) {
  while (control.paused) await wait(1)
}

test("only the same viewer recovers private work before it expires", async () => {
  const control = new Control()
  let connected = true
  const expired: string[] = []
  const expire = async () => {
    await assert.rejects(agentStep(control), BrowserPaused)
    expired.push("viewer")
  }
  await control.begin("viewer")
  control.recover("viewer", () => connected, expire, 1)
  await wait(20)
  assert.equal(control.viewer, "viewer")
  assert.deepEqual(expired, [])

  connected = false
  control.recover("viewer", () => connected, expire, 1)
  assert.equal(control.ready("second"), false)
  await returned(control)
  assert.deepEqual(expired, ["viewer"])
  await agentStep(control)
})

test("failed private cleanup keeps the agent out until a retry succeeds", async () => {
  const control = new Control()
  let attempts = 0
  await control.begin("viewer")
  const expire = async () => {
    await assert.rejects(agentStep(control), BrowserPaused)
    if (++attempts === 1) throw new Error("page is stuck")
  }
  control.recover("viewer", () => false, expire, 1)
  await returned(control)
  assert.equal(attempts, 2)
})

test("returning control cancels pending expiry", async () => {
  const control = new Control()
  await control.begin("viewer")
  control.recover(
    "viewer",
    () => false,
    async () => assert.fail("expired after handback"),
    50
  )
  assert.ok(await control.release("viewer", async () => {}))
  assert.equal(await control.release("viewer", async () => {}), false)
  await control.begin("second")
  await wait(60)
  assert.equal(control.viewer, "second")
})

test("privacy epochs separate frames on both sides of a takeover", async () => {
  const control = new Control()
  const before = control.epoch
  await control.begin("viewer")
  const during = control.epoch
  await control.release("viewer", async () => assert.equal(control.epoch, during))
  assert.equal(new Set([before, during, control.epoch]).size, 3)
})

test("Returning control waits for the current browser action and key reset", async () => {
  const control = new Control()
  const finish = Promise.withResolvers<void>()
  await control.begin("viewer")
  const events: string[] = []
  const key = control.run("viewer", async () => {
    await finish.promise
    events.push("key")
  })
  const done = control.release("viewer", async () => {
    events.push("reset")
  })
  await assert.rejects(
    control.run(null, async () => {}),
    BrowserPaused
  )
  assert.equal(control.ready("viewer"), false)
  finish.resolve()
  await Promise.all([key, done])
  await control.run(null, async () => {
    events.push("agent")
  })
  assert.deepEqual(events, ["key", "reset", "agent"])
})

test("a blocked tab does not delay another tab or invalidate its queued actions", async () => {
  const control = new Control()
  const finish = Promise.withResolvers<void>()
  const slow = control.run(null, () => finish.promise, Infinity, "slow")
  const stale = control.run(null, async () => assert.fail("stale action ran"), Infinity, "slow")
  const events: number[] = []
  const first = control.run(
    null,
    async () => {
      control.interrupt("slow")
      events.push(1)
    },
    Infinity,
    "other"
  )
  const second = control.run(null, async () => events.push(2), Infinity, "other")
  await Promise.all([first, second])
  assert.deepEqual(events, [1, 2])
  finish.resolve()
  await slow
  await assert.rejects(stale, /interrupted/)
})

test("takeover waits for recording to finish before accepting input", async () => {
  const control = new Control()
  const finish = Promise.withResolvers<void>()
  const takeover = control.begin("viewer", () => finish.promise)
  assert.equal(control.ready("viewer"), false)
  await assert.rejects(
    control.run("viewer", async () => {}),
    BrowserPaused
  )
  await assert.rejects(
    control.run(null, async () => {}),
    BrowserPaused
  )
  finish.reject(new Error("recording failed"))
  await assert.rejects(takeover, /recording failed/)
  assert.equal(control.viewer, null)
  assert.ok(await control.begin("viewer"))
})
