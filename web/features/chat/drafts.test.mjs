import assert from "node:assert/strict"
import { setImmediate } from "node:timers/promises"
import { mock, test } from "bun:test"

mock.module("sonner", () => ({ toast: { error: assert.fail } }))

const channels = []
Object.assign(globalThis, {
  window: new EventTarget(),
  document: new EventTarget(),
  BroadcastChannel: class {
    constructor() {
      channels.push(this)
    }
    postMessage(data) {
      this.last = data
    }
  },
})

function store() {
  const rows = new Map()
  return {
    rows,
    get: (key) => rows.get(JSON.stringify(key)),
    getKey: (key) => (rows.has(JSON.stringify(key)) ? key : undefined),
    put: (value, key = [value.scope, value.id]) => rows.set(JSON.stringify(key), value),
    delete: (key) => rows.delete(JSON.stringify(key)),
    clear: () => rows.clear(),
  }
}
const stores = { drafts: store(), discarded: store() }
mock.module("idb", () => ({
  openDB: async () => ({
    get: (name, key) => stores[name].get(key),
    getAllFromIndex: (name, index, value) =>
      [...stores[name].rows.values()].filter((row) => row[index] === value),
    transaction: () => ({
      objectStore: (name) => stores[name],
      done: Promise.resolve(),
    }),
  }),
}))

async function openTab(scope) {
  const { sessionDrafts } = await import(`./drafts.ts?tab=${channels.length}`)
  await sessionDrafts.load(scope)
  const channel = channels.at(-1)
  return {
    ...sessionDrafts,
    get last() {
      return channel.last
    },
    receive: (change) => channel.onmessage({ data: change }),
    async save(id, text) {
      sessionDrafts.update(scope, id, { message: { text, files: [] } })
      sessionDrafts.flush(scope, id)
      await setImmediate()
      return channel.last
    },
  }
}

test("an open session can save again after another tab empties its draft", async () => {
  const scope = "user:workspace:agent:session"
  const first = await openTab(scope)
  await first.start(scope, "", "agent", "session")
  await first.save("session", "original")
  const second = await openTab(scope)
  const leave = second.activate(scope, "session")
  const inactive = await openTab(scope)

  const empty = await first.save("session", "")
  await inactive.receive(empty)
  assert.equal(inactive.get(scope, "session"), undefined)
  await second.receive(empty)
  assert.equal(second.get(scope, "session")?.message.text, "")
  await second.save("session", "next")
  leave()
  const reopened = await openTab(scope)
  assert.equal(reopened.get(scope, "session")?.message.text, "next")
})

test("editing a cleared draft in another tab cannot overwrite a new chat", async () => {
  const scope = "user:workspace:new"
  const first = await openTab(scope)
  const { id } = await first.start(scope, "", "agent")
  const leave = first.activate(scope, id)
  await first.save(id, "original")
  const second = await openTab(scope)
  const close = second.activate(scope, id)
  await second.receive(await first.save(id, ""))
  leave()

  const next = await first.start(scope, "", "agent")
  await second.receive(await first.save(next.id, "new chat"))
  await second.save(id, "original edited")
  close()
  const reopened = await openTab(scope)
  assert.equal(reopened.get(scope, next.id)?.message.text, "new chat")
  assert.equal(reopened.get(scope, id)?.message.text, "original edited")
})

test("a pending edit survives an empty save even before its broadcast arrives", async () => {
  const scope = "user:workspace:agent:pending"
  const first = await openTab(scope)
  await first.start(scope, "", "agent", "pending")
  await first.save("pending", "original")
  const second = await openTab(scope)
  const leave = second.activate(scope, "pending")

  const empty = await first.save("pending", "")
  await second.save("pending", "newer")
  await second.receive(empty)
  assert.equal(second.get(scope, "pending")?.message.text, "newer")
  leave()
  const reopened = await openTab(scope)
  assert.equal(reopened.get(scope, "pending")?.message.text, "newer")
})

test("a remote clear preserves unflushed input and leaves another scope alone", async () => {
  const scope = "user:workspace:agent:local"
  const first = await openTab(scope)
  await first.start(scope, "", "agent", "local")
  await first.save("local", "original")
  const second = await openTab(scope)
  const leave = second.activate(scope, "local")
  const other = await second.start("other", "", "agent", "local")
  second.update(scope, "local", { message: { text: "typing", files: [] } })
  await second.receive(await first.save("local", ""))
  assert.equal(second.get("other", "local"), other)
  leave()
  await setImmediate()
  const reopened = await openTab(scope)
  assert.equal(reopened.get(scope, "local")?.message.text, "typing")
})

test("discard still retires a draft with pending edits even if a tab misses the broadcast", async () => {
  const scope = "user:workspace"
  const first = await openTab(scope)
  await first.start(scope, "", "agent", "draft")
  await first.save("draft", "original")
  const second = await openTab(scope)
  const third = await openTab(scope)
  second.update(scope, "draft", { message: { text: "pending", files: [] } })
  first.remove(scope, "draft")
  await setImmediate()
  await second.receive(first.last)
  assert.equal(second.get(scope, "draft"), undefined)
  await third.save("draft", "late")
  assert.equal(third.get(scope, "draft"), undefined)
  const reopened = await openTab(scope)
  assert.notEqual((await reopened.start(scope, "", "agent", "draft")).id, "draft")
})

test("sign-out prevents stale writes from a suspended tab", async () => {
  const scope = "user:workspace:agent:logout"
  const first = await openTab(scope)
  await first.start(scope, "", "agent", "logout")
  await first.save("logout", "original")
  const second = await openTab(scope)
  await second.save("logout", "")
  await first.clear()
  await second.save("logout", "late")
  assert.equal(second.get(scope, "logout"), undefined)
})

test("an older sync finishing after promotion cannot resurrect a submitted draft", async () => {
  const scope = "user:workspace"
  const first = await openTab(scope)
  await first.start(scope, "", "agent", "send")
  const second = await openTab(scope)
  first.update(scope, "send", { submission: { text: "sending", files: [] } })
  const submitting = await first.save("send", "")
  const read = Promise.withResolvers()
  const original = stores.drafts.get
  const saved = original([scope, "send"])
  stores.drafts.get = () => read.promise
  const syncing = second.receive(submitting)
  await setImmediate()
  stores.drafts.get = original

  first.remove(scope, "send")
  await setImmediate()
  await second.receive(first.last)
  read.resolve(saved)
  await syncing
  assert.equal(second.get(scope, "send"), undefined)
})

test("a refresh after a lost reply preserves the exact prepared request", async () => {
  const scope = "user:workspace:agent:lost-reply"
  const first = await openTab(scope)
  const { id } = await first.start(scope, "", "agent", "lost-reply")
  const submission = { requestID: "one", text: "ask again", files: [] }
  const prepared = {
    sessionID: id,
    body: {
      id: submission.requestID,
      delivery: "steer",
      content: {
        text: submission.text,
        model: { modelID: "chosen", providerID: "local" },
        attachments: [{ path: "uploads/one/file" }],
        time_zone: "Pacific/Auckland",
      },
    },
  }
  first.update(scope, id, { sessionID: id, submission, prepared })
  await first.flush(scope, id)
  const reopened = await openTab(scope)
  assert.equal(reopened.get(scope, id)?.message.requestID, submission.requestID)
  assert.deepEqual(reopened.get(scope, id)?.prepared, prepared)
  await reopened.save(id, "different request")
  assert.equal(reopened.get(scope, id)?.prepared, undefined)
  assert.equal(
    (await openTab("other:workspace:agent:lost-reply")).get("other:workspace:agent:lost-reply", id),
    undefined
  )
})
