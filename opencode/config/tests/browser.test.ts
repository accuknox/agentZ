import assert from "node:assert/strict"
import { mkdtemp, rm, writeFile } from "node:fs/promises"
import { createServer } from "node:http"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { after, afterEach, before, beforeEach, test } from "node:test"
import { Agent, type Plugin } from "@opencode/plugin"
import { AssertInput } from "@opencode/plugin/permission"
import { CallID, type Info, type ToolContext, type ToolEditor } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import type { BrowserRequest, BrowserResult, BrowserTab } from "../lib/gateway/client/types.gen"
import browser from "../plugins/browser"

const page: BrowserTab = {
  id: "tab",
  url: "https://shop.example/checkout",
  title: "Checkout",
  owner: "agent",
  ownedByCaller: true,
  loading: false,
  width: 1280,
  height: 800,
  fileChooser: false,
}
const view = (extra: Partial<BrowserResult> = {}): BrowserResult => ({
  available: true,
  tabs: [page],
  tabId: "tab",
  ...extra,
})

type Reply = BrowserResult | { status: number; message: string } | "drop" | "partial"
let answer: (request: BrowserRequest) => Reply
let seen: BrowserRequest[] = []
let receipt = 404
const operations = () => seen.map((request) => request.operation)
const count = (operation: BrowserRequest["operation"]) =>
  seen.filter((request) => request.operation === operation).length

const worker = createServer(async (req, res) => {
  if (req.method === "HEAD") return res.writeHead(204).end()
  if (req.method === "GET") return res.writeHead(receipt).end()
  let raw = ""
  for await (const chunk of req) raw += chunk
  const request: BrowserRequest = JSON.parse(raw)
  seen.push(request)
  const reply = answer(request)
  if (reply === "drop") return req.socket.destroy()
  if (reply === "partial") {
    res.writeHead(200, { "content-length": 100 })
    res.write("{", () => res.destroy())
    return
  }
  const status = "status" in reply ? reply.status : 200
  const body = "status" in reply ? { code: "browser_error", message: reply.message } : reply
  res.writeHead(status, { "content-type": "application/json" }).end(JSON.stringify(body))
})

type Context = Plugin.Context
type Ended = { type: string; data: { sessionID: string } }
type Asked = Parameters<Context["permission"]["assert"]>[0]
let asked: Asked[] = []
let decide: (request: Asked) => Promise<void> | void
let metadata: Record<string, string>
let emit: (event: Ended) => void
let directory: string
let tools: Map<string, Info>
let dispose: unknown
let stop: AbortController

before(async () => {
  directory = await mkdtemp(join(tmpdir(), "browser-plugin-"))
  await writeFile(join(directory, "token"), "token")
  process.env.AGENTZ_BROWSER_TOKEN_PATH = join(directory, "token")
  await new Promise<void>((resolve, reject) => {
    worker.once("error", reject)
    worker.listen(0, "127.0.0.1", resolve)
  })
  const address = worker.address()
  assert.ok(address && typeof address === "object")
  process.env.AGENTZ_BROWSER_URL = `http://127.0.0.1:${address.port}/`
})
after(async () => {
  worker.closeAllConnections()
  worker.close()
  await rm(directory, { recursive: true })
})

beforeEach(async () => {
  seen = []
  asked = []
  receipt = 404
  metadata = {}
  decide = () => {}
  answer = () => view()
  tools = new Map()
  stop = new AbortController()
  const time = { created: 0, updated: 0 }
  const tokens = { input: 0, output: 0, reasoning: 0, cache: { read: 0, write: 0 } }
  const session: Partial<Context["session"]> = {
    get: async ({ sessionID }) => ({
      id: sessionID,
      projectID: "project",
      cost: 0,
      tokens,
      time,
      metadata,
      location: { directory },
    }),
  }
  const permission: Partial<Context["permission"]> = {
    assert: async (request) => {
      asked.push(request)
      await decide(request)
    },
  }
  const editor: Partial<ToolEditor> = { add: (tool: Info) => void tools.set(tool.name, tool) }
  const tool: Partial<Context["tool"]> = {
    transform: async (edit) => {
      edit(editor as ToolEditor)
      return { dispose: async () => {} }
    },
  }
  const event = {
    async *subscribe({ signal }: { signal: AbortSignal }) {
      while (!signal.aborted) yield await new Promise<Ended>((resolve) => (emit = resolve))
    },
  }
  const ctx: Partial<Context> = {
    location: { directory } as Context["location"],
    session: session as Context["session"],
    permission: permission as Context["permission"],
    tool: tool as Context["tool"],
    event: event as Context["event"],
  }
  dispose = await browser.setup(ctx as Context)
})
afterEach(() => {
  if (typeof dispose === "function") dispose()
})

async function use(name: string, input: object) {
  const tool = tools.get(name)
  assert.ok(tool, name)
  const progress: object[] = []
  const context: ToolContext = {
    sessionID: AssertInput.fields.sessionID.make("ses"),
    messageID: "msg" as ToolContext["messageID"],
    id: CallID.make("call"),
    agent: Agent.ID.make("build"),
    tool: {
      call() {
        throw new Error("Unexpected nested tool call")
      },
    },
    signal: stop.signal,
    progress: async (update: object) => void progress.push(update),
  }
  const result = await tool.execute(input, context)
  assert.ok(Array.isArray(result.content))
  const [first] = result.content
  assert.ok(first.type === "text")
  return { output: JSON.parse(first.text), metadata: result.metadata, progress }
}

const fill = (ref: string) => ({ action: "type", locator: `aria-ref=${ref}`, text: "x" })

test("waits for private use to end and returns a fresh page without replaying", async () => {
  let polls = 0
  answer = ({ operation }) => {
    if (operation === "click") return { status: 423, message: "paused" }
    if (operation === "status") return view({ private: ++polls < 2, tabs: polls < 2 ? [] : [page] })
    return view({ accessibilityTree: "after handback" })
  }
  const { output, progress } = await use("preview_act", { action: "click", x: 1, y: 1 })
  assert.deepEqual(operations(), ["click", "status", "status", "snapshot"])
  assert.equal(output.accessibilityTree, "after handback")
  assert.match(output.notice, /do not repeat/)
  assert.deepEqual(progress.at(-1), {
    title: "Waiting for you to return the browser",
    tabId: undefined,
    waiting: "control",
  })
})

test("Stop ends a wait for the person", async () => {
  answer = ({ operation }) =>
    operation === "status" ? view({ private: true }) : { status: 423, message: "paused" }
  const pending = use("preview_snapshot", {})
  setTimeout(() => stop.abort(new Error("stopped")), 100)
  const started = Date.now()
  await assert.rejects(pending)
  assert.ok(Date.now() - started < 600)
})

test("reconciles a lost reply against the page instead of sending it again", async () => {
  for (const [status, failure, notice] of [
    [204, "drop", /completed but its reply was lost/],
    [204, "partial", /completed but its reply was lost/],
    [404, "drop", /may have completed/],
  ] as const) {
    seen = []
    receipt = status
    answer = ({ operation }) =>
      operation === "click" ? failure : view({ accessibilityTree: "now" })
    const { output } = await use("preview_act", { action: "click", x: 1, y: 1 })
    assert.equal(count("click"), 1)
    assert.equal(output.accessibilityTree, "now")
    assert.match(output.notice, notice)
  }
})

test("runs predictable steps together and observes once", async () => {
  const { output } = await use("preview_act", {
    steps: [fill("1-e1"), fill("1-e2"), { action: "press", key: "Enter" }],
  })
  assert.deepEqual(operations(), ["status", "type", "type", "waitFor", "press"])
  assert.deepEqual(
    seen.filter(({ operation }) => operation !== "status").map(({ observe }) => observe),
    [false, false, false, true]
  )
  assert.equal(output.completedSteps, 3)
  assert.equal(output.stopped, undefined)
})

test("stops a group when the page navigates, a step fails or someone takes control", async () => {
  const steps = [fill("1-e1"), fill("1-e2"), fill("1-e3")]
  const moved = view({ tabs: [{ ...page, url: "https://shop.example/other" }] })
  for (const [reply, completed, stopped] of [
    [moved, 1, /navigating/],
    [{ status: 409, message: "Element reference is stale." }, 0, /Step 1 stopped: .*stale/],
    [{ status: 423, message: "paused" }, 0, /Step 1 stopped: Someone used the browser/],
  ] as const) {
    seen = []
    answer = ({ operation }) => (operation === "type" ? reply : view({ accessibilityTree: "now" }))
    const { output } = await use("preview_act", { steps })
    assert.equal(count("type"), 1)
    assert.equal(output.completedSteps, completed)
    assert.match(output.stopped, stopped)
    assert.equal(output.accessibilityTree, "now")
  }
})

test("reports a download that has started but received nothing", async () => {
  answer = () => view({ tabs: [{ ...page, downloadingBytes: 0 }] })
  const { output } = await use("preview_status", {})
  assert.equal(output.tabs[0].downloadingBytes, 0)
})

test("groups accept only snapshot references", () => {
  const { input } = tools.get("preview_act")!
  assert.ok(input instanceof z.ZodType)
  const valid = (value: object) => input.safeParse(value).success
  assert.ok(valid({ steps: [fill("1-e1")] }))
  assert.ok(!valid({ steps: [{ action: "click", locator: "#pay" }] }))
  assert.ok(!valid({ steps: [{ action: "click" }] }))
  assert.ok(!valid({ steps: [fill("1-e1")], action: "click" }))
  assert.ok(!valid({}))
})

const purchase = {
  action: "click",
  locator: "aria-ref=1-e9",
  approval: { effect: "Pay for 2 tickets", details: ["Total 700"] },
}

test("routine actions ask nothing beyond their tool policy", async () => {
  await use("preview_act", { action: "click", x: 1, y: 1 })
  assert.deepEqual(
    asked.map(({ action }) => action),
    ["preview_act"]
  )
})

test("asks once with the actual destination, then acts once", async () => {
  answer = () => view({ accessibilityTree: "Total 700" })
  decide = ({ action }) => {
    if (action === "browser.submit") assert.equal(count("click"), 0)
  }
  await use("preview_act", purchase)
  assert.equal(count("click"), 1)
  assert.deepEqual(asked.slice(1), [
    {
      ...asked[1],
      action: "browser.submit",
      resources: ["shop.example"],
      save: [],
      metadata: { tabId: "tab", url: page.url, ...purchase.approval },
    },
  ])
})

test("all terms of a submission are checked together on each side of approval", async () => {
  const details = ["Total 700", "2 tickets", "19:10"]
  answer = () => view({ accessibilityTree: details.join("\n") })
  await use("preview_act", { ...purchase, approval: { ...purchase.approval, details } })
  const checks = seen.filter(({ operation }) => operation === "snapshot")
  assert.deepEqual(
    checks.map((check) => check.values),
    [details, details]
  )
  assert.equal(count("click"), 1)
})

test("a denial or changed terms prevent the action", async () => {
  let total = "Total 700"
  answer = () => view({ accessibilityTree: total })
  decide = ({ action }) => {
    if (action === "browser.submit") throw new Error("denied")
  }
  await assert.rejects(use("preview_act", purchase), /denied/)
  decide = ({ action }) => {
    if (action === "browser.submit") total = "Total 7000"
  }
  const { output } = await use("preview_act", purchase)
  assert.match(output.stopped, /no longer applies/)
  assert.equal(count("click"), 0)
})

test("sign-in waits for the person's help", async () => {
  let polls = 0
  answer = ({ operation }) => {
    if (operation === "login") return view({ needsHelp: true })
    if (operation === "status") return view({ needsHelp: ++polls < 2 })
    return view({ accessibilityTree: "Signed in" })
  }
  const { output, progress } = await use("preview_login", { tabId: "tab" })
  assert.deepEqual(operations(), ["login", "status", "status", "snapshot"])
  assert.deepEqual(progress.at(-1), {
    title: "Waiting for your help",
    tabId: "tab",
    waiting: "help",
  })
  assert.equal(output.accessibilityTree, "Signed in")
})

test("a workflow run reports a blocker instead of waiting for a person", async () => {
  metadata = { "agentz.dev/workflow-run": "run" }
  answer = () => view({ needsHelp: true })
  await assert.rejects(use("preview_login", { tabId: "tab" }), /shop\.example needs a person/)
  assert.deepEqual(operations(), ["login"])
  await assert.rejects(use("preview_act", purchase), /needs a person's approval/)
  assert.equal(count("click"), 0)
  assert.ok(asked.every(({ action }) => action !== "browser.submit"))
})

test("ending a turn finishes the caller's tabs and deletion closes the session", async () => {
  for (const [type, operation] of [
    ["session.execution.succeeded", "finish"],
    ["session.execution.failed", "finish"],
    ["session.execution.interrupted", "finish"],
    ["session.deleted", "closeSession"],
  ]) {
    seen = []
    emit({ type, data: { sessionID: "ses" } })
    for (let i = 0; i < 100 && !seen.length; i++) await new Promise((r) => setTimeout(r, 5))
    assert.deepEqual(operations(), [operation])
  }
})
