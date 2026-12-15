import assert from "node:assert/strict"
import { test } from "node:test"
import { setImmediate } from "node:timers/promises"
import { QueryClient, QueryObserver } from "@tanstack/react-query"
import { follow } from "./stream"
import { streamedRowsOptions } from "./use-streamed-rows"

// A page whose visibility the test controls.
function page() {
  const target = Object.assign(new EventTarget(), { hidden: false })
  const show = (hidden: boolean) => {
    target.hidden = hidden
    target.dispatchEvent(new Event("visibilitychange"))
  }
  return { target, show }
}

// A stream that yields its events, then stays open until its signal aborts.
async function* held<T>(signal: AbortSignal, events: T[]) {
  yield* events
  if (!signal.aborted) await new Promise((resolve) => signal.addEventListener("abort", resolve))
}

test("a hidden page closes its stream and reopens it once shown, without an outage", async () => {
  const { target, show } = page()
  const controller = new AbortController()
  const connections: AbortSignal[] = []
  const outages: boolean[] = []
  const events = follow(
    controller.signal,
    async (signal) => {
      connections.push(signal)
      return held(signal, [`open ${connections.length}`])
    },
    (down) => outages.push(down),
    target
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
  const { target, show } = page()
  show(true)
  const controller = new AbortController()
  let opened = 0
  const events = follow(
    controller.signal,
    async (signal) => {
      opened++
      return held(signal, ["event"])
    },
    undefined,
    target
  )
  const next = events.next()
  controller.abort()
  assert.equal((await next).done, true)
  assert.equal(opened, 0)
})

test("a follower that stops reading closes its stream", async () => {
  const connections: AbortSignal[] = []
  const events = follow(
    new AbortController().signal,
    async (signal) => {
      connections.push(signal)
      return held(signal, ["event"])
    },
    undefined,
    page().target
  )
  for await (const _ of events) break
  assert.equal(connections[0]?.aborted, true)
})

test("streamed rows keep live values while hidden and resync on the next connection", async () => {
  const { target, show } = page()
  const client = new QueryClient()
  const connections: AbortSignal[] = []
  const attempts: number[] = []
  const options = (inherited: number) =>
    streamedRowsOptions(
      {
        queryKey: ["watch", "local"],
        rows: [
          { id: "local", value: 0 },
          { id: "org", value: inherited },
        ],
        id: (row) => row.id,
        updates: (rows: { id: string; value: number }[]) => rows,
        watch: async ({ signal, sseMaxRetryAttempts }) => {
          connections.push(signal)
          attempts.push(sseMaxRetryAttempts)
          return { stream: held(signal, [[{ id: "local", value: connections.length }]]) }
        },
      },
      target
    )
  const observer = new QueryObserver(client, options(0))
  const values = () => observer.getCurrentResult().data?.map((row) => row.value)
  const unsubscribe = observer.subscribe(() => {})
  try {
    await setImmediate()
    assert.deepEqual(values(), [1, 0])
    show(true)
    await setImmediate()
    assert.equal(connections[0]?.aborted, true)
    observer.setOptions(options(7))
    assert.deepEqual(values(), [1, 7])
    assert.equal(connections.length, 1)
    show(false)
    await setImmediate()
    assert.deepEqual(values(), [2, 7])
    assert.deepEqual(attempts, [1, 1])
    unsubscribe()
    assert.equal(connections[1]?.aborted, true)
  } finally {
    client.clear()
  }
})
