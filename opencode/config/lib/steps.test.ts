import assert from "node:assert/strict"
import { createServer, type IncomingMessage } from "node:http"
import { after, before, test } from "node:test"

import { client } from "./gateway/client/client.gen"
import type {
  GetStepsResponse,
  ReceiveStepsRequest,
  ReceiveStepsResponse,
  RunStep,
  StepStatus,
} from "./gateway/client/types.gen"
import {
  budget,
  latestOf,
  operation,
  receive,
  renderStep,
  waitFor,
  waitSummary,
  type Writer,
} from "./steps"

function step(id: string, status: StepStatus, extra: Partial<RunStep> = {}): RunStep {
  return {
    id,
    batch_id: id.split(".")[0]!,
    name: id.split(".")[1]!,
    kind: "script",
    status,
    depends_on: [],
    outputs: [],
    timeout_seconds: 600,
    created_at: "2026-12-13T12:00:00Z",
    ...extra,
  }
}

interface Seen {
  method: string
  url: URL
  headers: IncomingMessage["headers"]
  body: unknown
}

let seen: Seen[] = []
let answer: (request: Seen) => unknown = () => ({})
const server = createServer(async (req, res) => {
  let raw = ""
  for await (const chunk of req) raw += chunk
  const request = {
    method: req.method!,
    url: new URL(req.url!, "http://gateway"),
    headers: req.headers,
    body: raw ? JSON.parse(raw) : undefined,
  }
  seen.push(request)
  res.setHeader("Content-Type", "application/json")
  res.end(JSON.stringify(answer(request)))
})

before(async () => {
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve))
  const address = server.address()
  assert.ok(address !== null && typeof address === "object")
  client.setConfig({ baseUrl: `http://127.0.0.1:${address.port}` })
})
after(() => server.close())

const input = "0b7e3b0e-8f0a-4c55-9d1e-2f6f5a1c0a01"
const chat: Writer = {
  path: { agentName: "analyst", scope: "chat", scopeId: "ses_root" },
  headers: { "X-AgentZ-Session-ID": "ses_root", "X-AgentZ-Input-ID": input },
  signal: new AbortController().signal,
  call: { message_id: "msg_1", call_id: "call_1" },
}

test("receiving claims finished attempts for the exact tool call", async () => {
  seen = []
  const ids = Array.from({ length: 150 }, (_, i) => `steps-a.s${i}`)
  answer = ({ body }) => {
    const { step_ids } = body as ReceiveStepsRequest
    return {
      steps: step_ids.map((id) => step(id, id.endsWith("s1") ? "Running" : "Succeeded")),
      notified: step_ids.filter((id) => id.endsWith("s2")),
    } satisfies ReceiveStepsResponse
  }
  const got = await receive(chat, ids.toReversed())

  assert.equal(seen.length, 2)
  for (const { method, url, headers, body } of seen) {
    assert.equal(method, "POST")
    assert.equal(url.pathname, "/api/agent/analyst/steps/chat/ses_root/receive")
    assert.equal(headers["x-agentz-session-id"], "ses_root")
    assert.equal(headers["x-agentz-input-id"], input)
    assert.equal((body as ReceiveStepsRequest).message_id, "msg_1")
    assert.equal((body as ReceiveStepsRequest).call_id, "call_1")
  }
  assert.deepEqual(
    got.steps.map((s) => s.id),
    ids.toReversed()
  )
  assert.ok(!got.received.includes("steps-a.s1"), "running attempts are not received")
  assert.ok(!got.received.includes("steps-a.s2"), "a continuation already carried s2")
  assert.equal(got.received.length, 148)
})

test("a wait polls without claiming, then receives once the condition holds", async () => {
  seen = []
  let polls = 0
  answer = ({ url, body }) => {
    if (url.pathname.endsWith("/receive")) {
      const { step_ids } = body as ReceiveStepsRequest
      return { steps: step_ids.map((id) => step(id, "Succeeded")), notified: [] }
    }
    polls++
    const ids = url.searchParams.getAll("step_id")
    return {
      batches: [],
      steps: ids.map((id) => step(id, polls > 1 && id === "steps-a.x" ? "Succeeded" : "Running")),
    } satisfies GetStepsResponse
  }
  const got = await waitFor(chat, ["steps-a.x", "steps-a.y"], "any", 10)

  assert.equal(polls, 2)
  assert.deepEqual(
    seen.map(({ method }) => method),
    ["GET", "GET", "POST"]
  )
  assert.equal(seen[0]!.headers["x-agentz-input-id"], input, "reads act for the participant")
  assert.deepEqual(got.received, ["steps-a.x", "steps-a.y"])
})

test("names resolve to their latest attempt, and unknown names are reported", async () => {
  answer = ({ url }) =>
    ({
      batches: [],
      steps: url.searchParams.getAll("name").includes("extract")
        ? [
            step("steps-a.extract", "Failed", { retried_by: ["steps-b.extract"] }),
            step("steps-b.extract", "Succeeded", { retry_of: "steps-a.extract" }),
          ]
        : [],
    }) satisfies GetStepsResponse
  const [latest] = await latestOf(chat, ["extract"])
  assert.equal(latest?.id, "steps-b.extract")
  await assert.rejects(latestOf(chat, ["report"]), /No step named report in this conversation/)
})

test("a tool call's operation key is stable and distinct per call", () => {
  const call = { sessionID: "ses_root", messageID: "msg_1", id: "call_1" }
  assert.equal(operation(call), operation({ ...call }))
  assert.match(operation(call), /^[0-9a-f]{64}$/)
  assert.notEqual(operation(call), operation({ ...call, id: "call_2" }))
})

test("an attempt shows lineage, resolved inputs, outputs and a bounded result", () => {
  const room = budget()
  const shown = renderStep(
    step("steps-b.extract", "Failed", {
      exit_code: 2,
      reason: "Exited with status 2",
      retry_of: "steps-a.extract",
      inputs: [
        { name: "docs.tar", from: { upload: "ab".repeat(32) } },
        { name: "rows.json", from: { step_id: "steps-a.split", output: "rows.json" } },
      ],
      outputs: [{ name: "pages", type: "directory" }],
      result: "x".repeat(600),
    }),
    room
  )
  assert.match(shown, /^- steps-b\.extract \[Failed\] exit 2: Exited with status 2$/m)
  assert.match(shown, /retries steps-a\.extract/)
  assert.match(
    shown,
    /inputs: docs\.tar <- upload:(ab){32}, rows\.json <- steps-a\.split\/rows\.json/
  )
  assert.match(shown, /outputs: pages\//)
  assert.match(shown, /truncated: use get_steps with step_ids \["steps-b\.extract"\] and detail/)
  assert.ok(room.left < 8 << 10)

  const detailed = renderStep(
    step("steps-b.extract", "Succeeded", {
      script: { interpreter: "python3", source: "print(1)" },
      environment: "registry/env@sha256:1",
      result: "x".repeat(600),
    }),
    undefined,
    true
  )
  assert.match(detailed, /python3 script:\n {4}print\(1\)/)
  assert.match(detailed, /environment: registry\/env@sha256:1/)
  assert.match(detailed, new RegExp(`result: x{600}$`))
})

test("a wait that cannot finish tells the Agent to yield instead of polling", () => {
  const steps = [step("steps-a.x", "Succeeded"), step("steps-a.y", "Running")]
  const ids = ["steps-a.x", "steps-a.y"]
  assert.equal(waitSummary(ids, steps, "any"), "1 of 2 finished.")
  assert.match(waitSummary(ids, steps, "all"), /^1 of 2 finished\. Do not wait again/)
  assert.equal(waitSummary(["steps-a.x"], steps, "all"), "All 1 finished.")
})
