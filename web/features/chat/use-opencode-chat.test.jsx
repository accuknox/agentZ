import { afterEach, expect, mock, test } from "bun:test"

// React needs a window and a container, but this hook renders nothing.
const target = { addEventListener() {}, removeEventListener() {} }
globalThis.window = globalThis
globalThis.HTMLIFrameElement = class {}
globalThis.document = { ...target, nodeType: 9, hidden: false, activeElement: null }

const sessionID = "ses_1"
const user = { id: "msg_1", type: "user", text: "go", time: { created: 1 } }
const earlier = { ...user, id: "msg_0" }

// server saves every emitted event and sends it to the open streams. A read sees
// what was saved when its request arrived. Tests can delay each direction.
let server
const page = (data, next) => ({ data, cursor: { next } })
const client = {
  event: {
    subscribe: async ({ signal }) => {
      await server.connecting
      const stream = { events: [{ type: "server.connected", data: {} }], wake() {} }
      stream.close = () => {
        stream.closed = true
        stream.wake()
      }
      signal.addEventListener("abort", stream.close)
      server.streams.push(stream)
      return (async function* () {
        while (!stream.closed) {
          while (stream.events.length > 0) yield stream.events.shift()
          await new Promise((resolve) => (stream.wake = resolve))
        }
      })()
    },
  },
  message: {
    list: async ({ cursor }) => {
      if (cursor) return page([earlier])
      server.reads++
      if (server.failing) throw new Error("unreachable")
      await server.request
      const { messages } = saved(server.log)
      server.answered++
      await server.response
      return page(messages.toReversed(), "earlier")
    },
  },
  session: {
    // A busy agent keeps live events out of the cached history.
    active: async () => ({ [sessionID]: { type: "running" } }),
    get: async () => ({ id: sessionID, time: { updated: 1 }, location: { directory: "/w" } }),
    inbox: { list: async () => [] },
    list: async () => page([]),
  },
  form: { list: async () => page([]) },
  permission: { request: { list: async () => page([]) } },
}
mock.module("@/lib/opencode/client", () => ({ createAgentOpencodeClient: async () => client }))
mock.module("./cache", () => ({
  chatCache: { read: async () => undefined, clear: async () => {}, schedule() {} },
}))
const { QueryClient, QueryClientProvider } = await import("@tanstack/react-query")
const { createRoot } = await import("react-dom/client")
const { applyEvent, useOpencodeChat } = await import("./use-opencode-chat")
const { sessionActivityOptions } = await import("./session-activity")

let seq = 0
const event = (type, data) => {
  const created = ++seq
  const id = `evt_${String(created).padStart(4, "0")}`
  return { id, type: `session.${type}`, created, data: { sessionID, ...data } }
}
// One model call, as OpenCode announces it.
function step(assistantMessageID, { reasoning = [], texts = [], tools = [] }) {
  const on = (type, data) => event(type, { assistantMessageID, ...data })
  const written = (kind) => (text, ordinal) => [
    on(`${kind}.started`, { ordinal }),
    ...text.match(/.{1,3}/g).map((delta) => on(`${kind}.delta`, { ordinal, delta })),
    on(`${kind}.ended`, { ordinal, text }),
  ]
  return [
    on("step.started", { agent: "build", model: {}, started: seq }),
    ...reasoning.flatMap(written("reasoning")),
    ...texts.flatMap(written("text")),
    ...tools.flatMap((id) => [
      on("tool.input.started", { id, name: "bash" }),
      on("tool.called", { id, input: { id } }),
      on("tool.success", { id, content: [], metadata: {} }),
    ]),
    on("step.ended", { finish: "stop", cost: 0, tokens: {} }),
  ]
}
const prompt = { id: "msg_2", sessionID, type: "user", payload: { text: "more" } }
// The page asks for earlier turns only if the first read fills its limit of 20.
const prompts = Array.from({ length: 19 }, (_, i) => ({ ...user, id: `msg_1_${i}` }))
const start = { inbox: [{ ...prompt, time: { created: 1 } }], messages: [...prompts, user] }
const project = (events, store = start) => events.reduce(applyEvent, store)
// OpenCode saves everything except the deltas.
const saved = (events) => project(events.filter((item) => !item.type.endsWith(".delta")))
const transcript = (messages) =>
  messages.map(({ id, content = [] }) => [id, ...content.map((item) => item.id ?? item.text)])

let root
let chat
let queryClient
function Viewer() {
  chat = useOpencodeChat("helper", "ws", sessionID, "me", { live: true, accessConfirmed: true })
  return null
}
async function until(ready) {
  for (let i = 0; i < 150 && !ready(); i++) await Bun.sleep(10)
  return ready()
}
function open(state) {
  server = { answered: 0, log: [], reads: 0, streams: [], ...state }
  root = createRoot({ ...target, nodeType: 1, tagName: "MAIN", ownerDocument: document })
  queryClient = new QueryClient()
  root.render(
    <QueryClientProvider client={queryClient}>
      <Viewer />
    </QueryClientProvider>
  )
}
async function opened() {
  open()
  await until(() => chat?.loaded && server.streams.length === 1 && server.reads === 2)
  await Bun.sleep(50)
}
async function emit(...events) {
  server.log.push(...events)
  for (const stream of server.streams) {
    stream.events.push(...events)
    stream.wake()
  }
  await Bun.sleep(50)
}
// The page equals history once the turn is over, without another reconnect.
async function converges(before = []) {
  const want = transcript([...before, ...saved(server.log).messages])
  await until(() => Bun.deepEquals(transcript(chat.messages), want))
  expect(transcript(chat.messages)).toEqual(want)
}
// Starts a read with startRead, then emits asked before the request arrives and
// answered before the response does.
async function readMidTurn(startRead, asked, answered) {
  const request = Promise.withResolvers()
  const response = Promise.withResolvers()
  Object.assign(server, { request: request.promise, response: response.promise })
  const { reads } = server
  await startRead()
  await until(() => server.reads > reads)
  await emit(...asked)
  request.resolve()
  await until(() => server.answered === server.reads)
  await emit(...answered)
  response.resolve()
}
async function reconnect() {
  const { length } = server.streams
  server.streams.at(-1).close()
  await until(() => server.streams.length > length)
}
afterEach(() => {
  root?.unmount()
  root = chat = undefined
})

test("any overlap between history and live events ends in OpenCode's transcript", () => {
  const events = [
    ...step("msg_3", { reasoning: ["think", "again"], texts: ["one", "two"], tools: ["a", "b"] }),
    event("compaction.started", { reason: "auto" }),
    event("compaction.ended", { reason: "auto", text: "summary" }),
    ...step("msg_4", { texts: ["three", "four"], tools: ["a"] }),
    event("execution.succeeded", {}),
  ]
  const want = project(events)
  const final = transcript(want.messages)
  for (let read = 0; read <= events.length; read++) {
    const history = saved(events.slice(0, read))
    const rows = transcript(history.messages)
    for (let from = 0; from <= read; from++) {
      expect(project(events.slice(from), history)).toEqual(want)
      // Until the rest arrives, only the text that history leaves empty may differ.
      const replayed = transcript(project(events.slice(from, read), history).messages)
      const matches = (text, i, j) =>
        text === rows[i][j] || (!rows[i][j] && final[i][j].includes(text))
      expect(replayed.map((row) => row.length)).toEqual(rows.map((row) => row.length))
      expect(replayed.every((row, i) => row.every((text, j) => matches(text, i, j)))).toBe(true)
    }
  }
})

const turn = () => [
  ...step("msg_3", { texts: ["first"], tools: ["a"] }),
  ...step("msg_4", { reasoning: ["hm"], texts: ["second"], tools: ["b"] }),
  ...step("msg_5", { texts: ["third"] }),
  event("execution.succeeded", {}),
]
for (const [asked, answered] of [
  [0, 12],
  [6, 12],
  [12, 12],
  [12, 23],
])
  test(`a reconnect repeats and loses nothing: ${asked} events, history, ${answered} events`, async () => {
    await opened()
    const events = turn()
    await readMidTurn(reconnect, events.slice(0, asked), events.slice(asked, answered))
    await emit(...events.slice(answered))
    await converges()
  })

// The page cannot know this prompt, so its delivery starts a read.
const deliver = () => emit(event("inbox.delivered", { inboxID: "msg_unknown" }))
test("a prompt that only history has keeps the events that follow it", async () => {
  await opened()
  const events = step("msg_3", { texts: ["one", "two"], tools: ["a"] })
  await readMidTurn(deliver, [], events.slice(0, 5))
  await emit(...events.slice(5))
  await converges()
})

test("retrying a failed read keeps the events that arrive meanwhile", async () => {
  await opened()
  server.failing = true
  await reconnect()
  await until(() => chat.loadError)
  server.failing = false
  const events = turn()
  await readMidTurn(() => chat.reload(), events.slice(0, 2), events.slice(2, 12))
  await emit(...events.slice(12))
  await converges()
})

test("opening a chat mid-turn keeps events from before its stream", async () => {
  const connecting = Promise.withResolvers()
  const response = Promise.withResolvers()
  open({ connecting: connecting.promise, response: response.promise })
  await until(() => server.answered === 1)
  const events = turn()
  await emit(...events.slice(0, 5))
  connecting.resolve()
  await until(() => server.streams.length === 1)
  await Bun.sleep(50)
  response.resolve()
  await emit(...events.slice(5))
  await converges()
})

test("a compaction that settles without its start is read from history", async () => {
  await opened()
  const { reads } = server
  await emit(event("compaction.failed", { reason: "auto", error: {} }))
  expect(server.reads).toBe(reads + 1)
})

test("approvals and other chats do not wait for a history read", async () => {
  await opened()
  const other = "ses_2"
  const activity = () =>
    queryClient.getQueryData(sessionActivityOptions("ws", "helper", other).queryKey)
  const events = step("msg_3", { texts: ["one"], tools: ["a"] })
  const response = Promise.withResolvers()
  server.response = response.promise
  await deliver()
  await emit(...events.slice(0, 4))
  await emit(event("execution.started", { sessionID: other }))
  expect(activity()).toBe("Working")
  const ask = (id, sessionID) => ({
    id: `evt_${id}`,
    type: "permission.asked",
    data: { id, sessionID },
  })
  await emit(ask("per_1", other), ask("per_2", sessionID))
  expect(activity()).toBe("Approval")
  expect(chat.permissionRequest?.id).toBe("per_2")
  expect(chat.messages.some((message) => message.id === "msg_3")).toBe(false)
  response.resolve()
  await emit(...events.slice(4))
  await converges()
  expect(activity()).toBe("Approval")
})

for (const [cause, restart] of [
  ["lost", () => server.streams.at(-1).close()],
  ["restarted", () => chat.reconnectStream()],
])
  test(`a stream ${cause} during a history read does not replay held events late`, async () => {
    await opened()
    const events = turn()
    server.response = new Promise(() => {})
    await deliver()
    // The first text is announced and half written.
    await emit(...events.slice(0, 3))
    server.response = undefined
    server.log.push(...events.slice(3, 12))
    restart()
    await until(() => server.streams.length === 2)
    await emit(...events.slice(12))
    await converges()
  })

test("earlier turns load before and after live events", async () => {
  await opened()
  await chat.loadEarlier()
  await converges([earlier])
  await emit(...turn())
  await converges([earlier])
  root.unmount()
  await opened()
  const events = turn()
  await emit(...events.slice(0, 5))
  await chat.loadEarlier()
  await emit(...events.slice(5))
  await converges([earlier])
})

for (const during of [true, false])
  test(`loading earlier turns ${during ? "during" : "right after"} a history read loses nothing`, async () => {
    await opened()
    const events = turn()
    await emit(...events.slice(0, 3))
    // The page has not rendered the new history when it calls this.
    const { loadEarlier } = chat
    let loading
    await readMidTurn(
      async () => {
        await deliver()
        if (during) loading = loadEarlier()
      },
      events.slice(3, 8),
      events.slice(8, 12)
    )
    if (!during) {
      await Bun.sleep(30)
      loading = loadEarlier()
    }
    await loading
    await emit(...events.slice(12))
    await converges(during ? [] : [earlier])
  })
