import assert from "node:assert/strict"
import { test } from "node:test"
import { setImmediate } from "node:timers/promises"
import { focusManager, QueryClient, QueryObserver } from "@tanstack/react-query"
import { createSseClient } from "./gateway/client/core/serverSentEvents.gen"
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

type Row = { id: string; value: number; inherited?: boolean }

const local = { id: "local", value: 1 }
const shared = { id: "org", value: 0, inherited: true }

function watchRows(events: "snapshots" | "changes", rows: Row[]) {
  const { target, show } = page()
  const signals: AbortSignal[] = []
  const attempts: number[] = []
  const client = new QueryClient()
  let sender: ReadableStreamDefaultController<Uint8Array>
  const options = (rows: Row[], key = "watch") =>
    streamedRowsOptions(
      {
        queryKey: [key],
        rows,
        events,
        id: (row) => row.id,
        watched: (row) => !row.inherited,
        updates: (items: Row[]) => items,
        watch: async (options) => {
          signals.push(options.signal)
          attempts.push(options.sseMaxRetryAttempts)
          return createSseClient<Row[]>({
            ...options,
            method: "POST",
            url: "https://gateway.test/watch",
            fetch: async () =>
              new Response(
                new ReadableStream<Uint8Array>({
                  start(controller) {
                    sender = controller
                  },
                })
              ),
          })
        },
      },
      target
    )
  const observer = new QueryObserver(client, options(rows))
  const unsubscribe = observer.subscribe(() => {})
  return {
    signals,
    attempts,
    shown: () => observer.getCurrentResult().data ?? rows,
    refresh: (next: Row[], key?: string) => observer.setOptions(options(next, key)),
    async hidden(value: boolean) {
      show(value)
      await setImmediate()
    },
    async send(items: Row[], event = "") {
      const frame =
        (event ? "event: " + event + "\n" : "") + "data: " + JSON.stringify(items) + "\n\n"
      sender.enqueue(new TextEncoder().encode(frame))
      await setImmediate()
    },
    close() {
      unsubscribe()
      client.clear()
    },
  }
}

test("snapshots replace owned rows on this page and leave inherited rows to the server", async () => {
  const view = watchRows("snapshots", [local, shared])
  try {
    await setImmediate()
    assert.deepEqual(view.shown(), [local, shared])
    const update = { ...local, value: 2 }
    await view.send([update, { id: "off-page", value: 3 }])
    assert.deepEqual(view.shown(), [update, shared])
    const inherited = { ...shared, value: 7 }
    view.refresh([local, inherited])
    assert.deepEqual(view.shown(), [update, inherited])
    await view.send([])
    assert.deepEqual(view.shown(), [inherited])
    await view.send([local])
    assert.deepEqual(view.shown(), [local, inherited])
  } finally {
    view.close()
  }
})

test("a DELETE removes only that row and a later update restores it", async () => {
  const other = { id: "b", value: 1 }
  const view = watchRows("changes", [local, other])
  try {
    await setImmediate()
    await view.send([local, other])
    await view.send([local], "DELETE")
    assert.deepEqual(view.shown(), [other])
    const recreated = { ...local, value: 2 }
    await view.send([recreated])
    assert.deepEqual(view.shown(), [recreated, other])
  } finally {
    view.close()
  }
})

test("hidden views retain live values and resync even from an empty opening snapshot", async () => {
  const view = watchRows("changes", [local, shared])
  try {
    await setImmediate()
    const update = { ...local, value: 2 }
    await view.send([update])
    await view.hidden(true)
    assert.equal(view.signals[0]?.aborted, true)
    assert.deepEqual(view.shown(), [update, shared])
    await view.hidden(false)
    assert.deepEqual(view.attempts, [1, 1])
    await view.send([])
    assert.deepEqual(view.shown(), [shared])
  } finally {
    view.close()
  }
  assert.equal(view.signals[1]?.aborted, true)
})

test("a mounted watch resumes when it returns to earlier rows, and only then", async () => {
  const watch = watchRows("changes", [local])
  await setImmediate()
  await watch.send([{ ...local, value: 2 }])
  watch.refresh([{ ...local, value: 3 }])
  focusManager.setFocused(false)
  focusManager.setFocused(true)
  await setImmediate()
  assert.equal(watch.signals.length, 1)

  watch.refresh([], "disconnected")
  await setImmediate()
  assert.equal(watch.signals[0]?.aborted, true)
  assert.equal(watch.signals.length, 1)

  watch.refresh([local])
  await setImmediate()
  assert.equal(watch.signals.length, 2)
  await watch.send([{ ...local, value: 4 }])
  assert.deepEqual(watch.shown(), [{ ...local, value: 4 }])
  watch.close()
})

test("inherited-only pages need no connection", async () => {
  const view = watchRows("changes", [shared])
  try {
    await setImmediate()
    assert.equal(view.signals.length, 0)
    assert.deepEqual(view.shown(), [shared])
  } finally {
    view.close()
  }
})
