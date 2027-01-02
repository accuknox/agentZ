import assert from "node:assert/strict"
import { mkdtemp, rm, writeFile } from "node:fs/promises"
import { createServer } from "node:http"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { after, afterEach, before, beforeEach, test } from "node:test"
import { Agent, type Plugin } from "@opencode/plugin"
import { AssertInput } from "@opencode/plugin/permission"
import { CallID, type Info, type ToolContext, type ToolEditor } from "@opencode/plugin/promise/tool"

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

type Reply = BrowserResult | { status: number; message: string } | "drop"
let answer: (request: BrowserRequest) => Reply
let seen: BrowserRequest[] = []
let receipt = 404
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
  const status = "status" in reply ? reply.status : 200
  const body = "status" in reply ? { code: "browser_error", message: reply.message } : reply
  res.writeHead(status, { "content-type": "application/json" }).end(JSON.stringify(body))
})

type Context = Plugin.Context
type Asked = Parameters<Context["permission"]["assert"]>[0]
let asked: Asked[] = []
let decide: (request: Asked) => Promise<void> | void
let metadata: Record<string, string>
let directory: string
let tools: Map<string, Info>
let dispose: unknown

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
  const ctx: Partial<Context> = {
    location: { directory } as Context["location"],
    session: session as Context["session"],
    permission: permission as Context["permission"],
    tool: tool as Context["tool"],
    event: { async *subscribe() {} },
  }
  dispose = await browser.setup(ctx as Context)
})
afterEach(() => {
  if (typeof dispose === "function") dispose()
})

async function use(name: string, input: object) {
  const tool = tools.get(name)
  assert.ok(tool, name)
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
    signal: new AbortController().signal,
    progress: async () => {},
  }
  const result = await tool.execute(input, context)
  assert.ok(Array.isArray(result.content))
  const [first] = result.content
  assert.ok(first.type === "text")
  return JSON.parse(first.text)
}

const fill = (ref: string) => ({ action: "type", locator: `aria-ref=${ref}`, text: "x" })

test("waits for private use to end and returns a fresh page without replaying", async () => {
  let polls = 0
  answer = ({ operation }) => {
    if (operation === "click") return { status: 423, message: "paused" }
    if (operation === "status") return view({ private: ++polls < 2, tabs: polls < 2 ? [] : [page] })
    return view({ accessibilityTree: "after handback" })
  }
  const output = await use("preview_click", { locator: "1,1" })
  assert.equal(count("click"), 1)
  assert.equal(output.accessibilityTree, "after handback")
  assert.match(output.notice, /do not repeat/)
})

test("reconciles a lost reply against the page instead of sending it again", async () => {
  for (const [status, notice] of [
    [204, /completed but its reply was lost/],
    [404, /may have completed/],
  ] as const) {
    seen = []
    receipt = status
    answer = ({ operation }) =>
      operation === "click" ? "drop" : view({ accessibilityTree: "now" })
    const output = await use("preview_click", { locator: "1,1" })
    assert.equal(count("click"), 1)
    assert.equal(output.accessibilityTree, "now")
    assert.match(output.notice, notice)
  }
})

test("stops a group when the page navigates, a step fails or someone takes control", async () => {
  const steps = [fill("1-e1"), fill("1-e2"), fill("1-e3")]
  const moved = view({ tabs: [{ ...page, url: "https://shop.example/other" }] })
  for (const [reply, completed] of [
    [moved, 1],
    [{ status: 409, message: "Element reference is stale." }, 0],
    [{ status: 423, message: "paused" }, 0],
  ] as const) {
    seen = []
    answer = ({ operation }) => (operation === "type" ? reply : view({ accessibilityTree: "now" }))
    const output = await use("preview_steps", { steps })
    assert.equal(count("type"), 1)
    assert.equal(output.completedSteps, completed)
    assert.ok(output.stopped)
    assert.equal(output.accessibilityTree, "now")
  }
})

const purchase = {
  locator: "aria-ref=1-e9",
  approval: { effect: "Pay for 2 tickets", details: ["Total 700"] },
}

test("asks once with the actual destination, then acts once", async () => {
  answer = () => view({ accessibilityTree: "Total 700" })
  decide = ({ action }) => {
    if (action === "browser.submit") assert.equal(count("click"), 0)
  }
  await use("preview_click", purchase)
  assert.equal(count("click"), 1)
  const approvals = asked.filter(({ action }) => action === "browser.submit")
  assert.equal(approvals.length, 1)
  const [approval] = approvals
  assert.deepEqual(approval.resources, ["shop.example"])
  assert.deepEqual(approval.save, [])
  assert.deepEqual(approval.metadata, { tabId: page.id, url: page.url, ...purchase.approval })
})

test("a denial or changed terms prevent the action", async () => {
  let total = "Total 700"
  answer = () => view({ accessibilityTree: total })
  decide = ({ action }) => {
    if (action === "browser.submit") throw new Error("denied")
  }
  await assert.rejects(use("preview_click", purchase), /denied/)
  decide = ({ action }) => {
    if (action === "browser.submit") total = "Total 7000"
  }
  const output = await use("preview_click", purchase)
  assert.match(output.stopped, /no longer applies/)
  assert.equal(count("click"), 0)
})

test("sign-in links the OpenCode client to the chat until help arrives", async (t) => {
  const chat = "https://agentz.example/sessions/ses"
  let link: string | undefined
  let withdrawn = false
  t.mock.method(globalThis, "fetch", async (url: string, init?: RequestInit) => {
    if (url.includes("/message?"))
      return Response.json({ data: [{ metadata: { "agentz.dev/chat-url": chat } }] })
    if (init?.method === "POST") link = JSON.parse(String(init.body)).fields[0].url
    if (init?.method === "DELETE") withdrawn = true
    return Response.json({ data: { state: { status: "pending" } } })
  })
  let waiting = true
  answer = ({ operation }) => {
    if (operation === "login") return view({ needsHelp: true })
    if (operation === "status") {
      const needsHelp = waiting
      waiting = false
      return view({ needsHelp })
    }
    return view({ accessibilityTree: "Signed in" })
  }
  const output = await use("preview_login", { tabId: "tab" })
  assert.equal(link, chat)
  assert.equal(withdrawn, true)
  assert.equal(count("login"), 1)
  assert.equal(output.accessibilityTree, "Signed in")
})

test("a workflow run reports a blocker instead of waiting for a person", async () => {
  metadata = { "agentz.dev/workflow-run": "run" }
  answer = () => view({ needsHelp: true })
  await assert.rejects(use("preview_login", { tabId: "tab" }), /shop\.example needs a person/)
  assert.equal(count("status"), 0)
  await assert.rejects(use("preview_click", purchase), /needs a person's approval/)
  assert.equal(count("click"), 0)
  assert.ok(asked.every(({ action }) => action !== "browser.submit"))
})
