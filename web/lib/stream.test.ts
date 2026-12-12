import assert from "node:assert/strict"
import { afterEach, test } from "node:test"
import { setImmediate } from "node:timers/promises"
import { follow } from "./stream"

const originalDocument = Object.getOwnPropertyDescriptor(globalThis, "document")
afterEach(() => {
  if (originalDocument) Object.defineProperty(globalThis, "document", originalDocument)
  else Reflect.deleteProperty(globalThis, "document")
})

// A document whose visibility the test controls.
function page() {
  const listeners = new Set<() => void>()
  const doc = {
    hidden: false,
    addEventListener: (_: string, listener: () => void) => listeners.add(listener),
    removeEventListener: (_: string, listener: () => void) => listeners.delete(listener),
  }
  Object.assign(globalThis, { document: doc })
  return (hidden: boolean) => {
    doc.hidden = hidden
    for (const listener of [...listeners]) listener()
  }
}

// A stream that yields its events, then stays open until its signal aborts.
async function* held(signal: AbortSignal, events: string[]) {
  yield* events
  if (!signal.aborted) await new Promise((resolve) => signal.addEventListener("abort", resolve))
}

test("a hidden page closes its stream and reopens it once shown, without an outage", async () => {
  const show = page()
  const controller = new AbortController()
  const connections: AbortSignal[] = []
  const outages: boolean[] = []
  const events = follow(
    controller.signal,
    async (signal) => {
      connections.push(signal)
      return held(signal, [`open ${connections.length}`])
    },
    (down) => outages.push(down)
  )
  assert.equal((await events.next()).value, "open 1")
  const next = events.next()
  show(true)
  await setImmediate()
  assert.equal(connections[0]?.aborted, true)
  assert.equal(connections.length, 1)
  show(false)
  assert.equal((await next).value, "open 2")
  assert.deepEqual(outages, [])
  controller.abort()
  assert.equal((await events.next()).done, true)
  assert.equal(connections[1]?.aborted, true)
})

test("a stream stopped while its page is hidden never opens", async () => {
  const show = page()
  show(true)
  const controller = new AbortController()
  let opened = 0
  const events = follow(controller.signal, async (signal) => {
    opened++
    return held(signal, ["event"])
  })
  const next = events.next()
  controller.abort()
  assert.equal((await next).done, true)
  assert.equal(opened, 0)
})

test("a follower that stops reading closes its stream", async () => {
  page()
  const connections: AbortSignal[] = []
  const events = follow(new AbortController().signal, async (signal) => {
    connections.push(signal)
    return held(signal, ["event"])
  })
  for await (const _ of events) break
  assert.equal(connections[0]?.aborted, true)
})
