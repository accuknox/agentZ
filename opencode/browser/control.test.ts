import { test } from "node:test"
import assert from "node:assert/strict"
import { Control } from "./control.ts"

test("first human input pauses only between agent actions", async () => {
  const control = new Control()
  const started = Promise.withResolvers<void>()
  const finish = Promise.withResolvers<void>()
  const running = control.run(null, async () => {
    started.resolve()
    await finish.promise
  })
  await started.promise
  assert.equal(control.ready("viewer"), false)
  assert.throws(() => control.begin("viewer"), /busy/)
  finish.resolve()
  await running
  assert.ok(control.ready("viewer"))
  control.begin("viewer")
  assert.equal(control.ready("second"), false)
  assert.throws(() => control.begin("second"), /busy/)
  await assert.rejects(
    control.run(null, async () => {}),
    /paused/
  )
  await control.run("viewer", async () => {})
  await control.release("viewer")
  await control.run(null, async () => {})
})

test("Done drains input and resets held keys before the agent can act", async () => {
  const control = new Control()
  const finish = Promise.withResolvers<void>()
  control.begin("viewer")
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
