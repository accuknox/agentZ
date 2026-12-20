import { test } from "node:test"
import assert from "node:assert/strict"
import { Control } from "./control.ts"

test("first human input pauses only between agent actions", async () => {
  const control = new Control()
  const finish = Promise.withResolvers<void>()
  const running = control.run(null, () => finish.promise)
  assert.equal(control.ready("viewer"), false)
  await assert.rejects(control.begin("viewer"), /busy/)
  finish.resolve()
  await running
  assert.ok(control.ready("viewer"))
  await control.begin("viewer")
  assert.equal(control.ready("second"), false)
  await assert.rejects(control.begin("second"), /busy/)
  await assert.rejects(
    control.run(null, async () => {}),
    /paused/
  )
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
    /paused/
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
  assert.equal(control.ready("viewer"), false)
  finish.resolve()
  await slow
  await assert.rejects(stale, /interrupted/)
  assert.ok(control.ready("viewer"))
})

test("takeover waits for recording to finish before accepting input", async () => {
  const control = new Control()
  const finish = Promise.withResolvers<void>()
  const takeover = control.begin("viewer", () => finish.promise)
  assert.equal(control.ready("viewer"), false)
  await assert.rejects(
    control.run("viewer", async () => {}),
    /paused/
  )
  await assert.rejects(
    control.run(null, async () => {}),
    /paused/
  )
  finish.reject(new Error("recording failed"))
  await assert.rejects(takeover, /recording failed/)
  assert.equal(control.viewer, null)
  assert.ok(await control.begin("viewer"))
})
