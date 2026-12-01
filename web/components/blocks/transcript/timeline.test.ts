import assert from "node:assert/strict"
import { test } from "node:test"
import type {
  SessionMessageAssistant,
  SessionMessageAssistantTool,
  SessionMessageIdle,
  SessionMessageInfo,
  SessionMessageSynthetic,
  SessionMessageUser,
  SessionStructuredError,
} from "@opencode/client"
import { projectTimeline, subAgentState } from "./timeline"
import { describeMessageError } from "@/lib/opencode/errors"
import type { EvaluationTranscriptSession, GuardrailContext } from "@/lib/gateway/client"

const actor = { version: 1, type: "user", id: "user-a", name: "Ada" }
const user: SessionMessageUser = {
  id: "msg_01",
  type: "user",
  text: "Roast this project",
  metadata: {
    "agentz.dev/actor": actor,
    "agentz.dev/input-id": "6f1c2f5e-3c55-4c6f-9a4e-0a5b8c3d2e1f",
  },
  time: { created: 1 },
}
const assistant: SessionMessageAssistant = {
  id: "msg_02",
  type: "assistant",
  agent: "build",
  model: { id: "model", providerID: "provider" },
  content: [{ type: "text", text: "My roast is still streaming" }],
  time: { created: 2 },
}
const steer: SessionMessageUser = {
  id: "msg_03",
  type: "user",
  text: "Feel free to use slang",
  time: { created: 3 },
}
const idle = (id: string, outcome: SessionMessageIdle["outcome"]): SessionMessageIdle => ({
  id,
  type: "idle",
  outcome,
  time: { created: 9 },
})
const tool = (
  id: string,
  name: string,
  state: SessionMessageAssistantTool["state"]
): SessionMessageAssistantTool => ({ type: "tool", id, name, state, time: { created: 2 } })
const project = (messages: SessionMessageInfo[], isBusy = false) =>
  projectTimeline({ messages, isBusy, showWork: true })

test("a user turn shows its sender and the assistant reply", () => {
  const { rows } = project([user, { ...assistant, time: { created: 2, completed: 3 } }])
  assert.deepEqual(
    rows.map((row) => row.type),
    ["user", "assistant"]
  )
  const sent = rows[0]
  assert.ok(sent?.type === "user")
  assert.equal(sent.text, "Roast this project")
  assert.deepEqual(sent.actor, actor)
  assert.equal(sent.key, "input:6f1c2f5e-3c55-4c6f-9a4e-0a5b8c3d2e1f")
  const reply = rows[1]
  assert.ok(reply?.type === "assistant")
  assert.deepEqual(reply.entries, [
    { type: "text", key: `${assistant.id}:0`, content: "My roast is still streaming" },
  ])
})

test("forged or malformed attribution is not shown", () => {
  for (const forged of [
    { ...actor, version: 2 },
    { ...actor, role: "admin" },
  ]) {
    const { rows } = project([{ ...user, metadata: { "agentz.dev/actor": forged } }])
    const sent = rows[0]
    assert.ok(sent?.type === "user")
    assert.equal(sent.actor, undefined)
    assert.equal(sent.key, `user:${user.id}`)
  }
})

test("attachments come from metadata and their prompt blocks stay hidden", () => {
  const attachment = {
    id: "a1",
    filename: "report.pdf",
    mediaType: "application/pdf",
    path: ".agentz/attachments/s/u/report.pdf",
    size: 42,
  }
  const { rows } = project([
    {
      ...user,
      text: `<attached_file>\npath: "/home/agentz/${attachment.path}"\nname: "report.pdf"\n</attached_file>\n\nSummarize this`,
      metadata: { ...user.metadata, "agentz.dev/attachments": [attachment] },
    },
  ])
  const sent = rows[0]
  assert.ok(sent?.type === "user")
  assert.equal(sent.text, "Summarize this")
  assert.deepEqual(sent.attachments, [attachment])
})

test("tool calls and reasoning group into one work entry and failures stand alone", () => {
  const read = tool("call-read", "read", {
    status: "completed",
    input: { path: "README.md" },
    content: [{ type: "text", text: "# AgentZ" }],
  })
  const failed = tool("call-shell", "shell", {
    status: "error",
    input: { command: "false" },
    error: { type: "tool.execution", message: "exit 1" },
  })
  const { rows } = project([
    user,
    {
      ...assistant,
      content: [
        { type: "reasoning", text: "Look first" },
        read,
        failed,
        { type: "text", text: "Done" },
      ],
      time: { created: 2, completed: 3 },
    },
  ])
  const reply = rows.find((row) => row.type === "assistant")
  assert.deepEqual(
    reply?.entries.map((entry) =>
      entry.type === "work" ? entry.parts.map((part) => part.key) : entry.type
    ),
    [[`${assistant.id}:0`, `${assistant.id}:1`], [`${assistant.id}:2`], "text"]
  )
})

test("tool calls read as actions in their state, with their input, result and changes", () => {
  const parts = [
    tool("call-shell", "shell", {
      status: "completed",
      input: { command: "ls -la" },
      content: [
        { type: "text", text: "total 0" },
        { type: "text", text: "README.md" },
      ],
    }),
    tool("call-read", "read", {
      status: "running",
      input: { path: "README.md" },
      metadata: {},
    }),
    tool("call-patch", "patch", {
      status: "completed",
      input: { patchText: "*** Begin Patch" },
      content: [{ type: "text", text: "Applied" }],
      metadata: { title: "Apply patch", files: [{ patch: "-a" }, { patch: "+b" }] },
    }),
    tool("call-custom", "send_mail", {
      status: "error",
      input: { to: "ops" },
      error: { type: "tool.execution", message: "SMTP down" },
    }),
    tool("call-streaming", "write", { status: "streaming", input: '{"path":"a' }),
    tool("call-fetch", "webfetch", {
      status: "error",
      input: { url: "https://www.iana.org" },
      error: { type: "tool.execution", message: "Request timed out" },
    }),
  ]
  const { rows } = project([user, { ...assistant, content: parts }])
  const reply = rows.find((row) => row.type === "assistant")
  assert.deepEqual(
    reply?.entries.flatMap((entry) => (entry.type === "work" ? entry.parts : [])),
    [
      {
        type: "tool",
        key: `${assistant.id}:0`,
        name: "shell",
        label: "Ran ls -la",
        status: "completed",
        input: "ls -la",
        output: "total 0\nREADME.md",
      },
      {
        type: "tool",
        key: `${assistant.id}:1`,
        name: "read",
        label: "Reading README.md",
        status: "running",
        input: JSON.stringify({ path: "README.md" }, null, 2),
      },
      {
        type: "tool",
        key: `${assistant.id}:2`,
        name: "patch",
        label: "Apply patch",
        status: "completed",
        input: JSON.stringify({ patchText: "*** Begin Patch" }, null, 2),
        output: "Applied",
        diff: "-a\n+b",
      },
      {
        type: "tool",
        key: `${assistant.id}:3`,
        name: "send_mail",
        label: "Send mail",
        status: "error",
        input: JSON.stringify({ to: "ops" }, null, 2),
        output: "SMTP down",
      },
      {
        type: "tool",
        key: `${assistant.id}:4`,
        name: "write",
        label: "Write",
        status: "running",
        input: '{"path":"a',
      },
      {
        type: "tool",
        key: `${assistant.id}:5`,
        name: "webfetch",
        label: "Could not fetch https://www.iana.org",
        status: "error",
        input: JSON.stringify({ url: "https://www.iana.org" }, null, 2),
        output: "Request timed out",
      },
    ]
  )
})

test("reasoning records whether the model finished thinking", () => {
  const { rows } = project([
    user,
    {
      ...assistant,
      content: [
        { type: "reasoning", text: "First", time: { created: 2, completed: 3 } },
        { type: "reasoning", text: "Second" },
      ],
    },
  ])
  const reply = rows.find((row) => row.type === "assistant")
  assert.deepEqual(
    reply?.entries.flatMap((entry) => (entry.type === "work" ? entry.parts : [])),
    [
      { type: "reasoning", key: `${assistant.id}:0`, text: "First", done: true },
      { type: "reasoning", key: `${assistant.id}:1`, text: "Second", done: false },
    ]
  )
})

test("an evaluation transcript read through the gateway projects like a chat", () => {
  const messages: EvaluationTranscriptSession["messages"] = [
    { ...user, metadata: undefined },
    { ...assistant, time: { created: 2, completed: 3 } },
    idle("msg_03", "succeeded"),
  ]
  assert.deepEqual(
    projectTimeline({ messages, isBusy: false, showWork: true }).rows.map((row) => row.key),
    [`user:${user.id}`, `assistant:${user.id}`]
  )
})

test("progress and question tools stay out of the work log", () => {
  const progress = tool("call-progress", "report_progress", {
    status: "running",
    input: {},
    metadata: { title: "Reading the repository" },
  })
  const { rows, activity } = project([user, { ...assistant, content: [progress] }], true)
  assert.equal(
    rows.find((row) => row.type === "assistant"),
    undefined
  )
  assert.equal(activity?.text, "Reading the repository")
})

test("answered questions render as a question entry", () => {
  const question = tool("call-question", "question", {
    status: "completed",
    input: { questions: [{ question: "Which branch?" }] },
    content: [{ type: "text", text: "answered" }],
    metadata: { answers: [["main"]] },
  })
  const { rows } = project([user, { ...assistant, content: [question] }])
  const reply = rows.find((row) => row.type === "assistant")
  assert.deepEqual(reply?.entries, [
    {
      type: "question",
      key: `${assistant.id}:0`,
      questions: [{ question: "Which branch?" }],
      answers: [["main"]],
      dismissed: false,
    },
  ])
})

test("a sub-agent run is a work entry and its background result is not a user turn", () => {
  const subagent = tool("call-subagent", "subagent", {
    status: "completed",
    input: { agent: "general", description: "Audit dependencies", prompt: "..." },
    content: [{ type: "text", text: "running in background" }],
    metadata: { sessionID: "ses_child", status: "running" },
  })
  const result: SessionMessageSynthetic = {
    id: "msg_05",
    type: "synthetic",
    text: '<background-result kind="subagent">\nAll good\n</background-result>',
    time: { created: 5 },
  }
  const followUp: SessionMessageAssistant = {
    ...assistant,
    id: "msg_06",
    content: [{ type: "text", text: "The audit found nothing" }],
    time: { created: 6, completed: 7 },
  }
  const { rows } = project([
    user,
    { ...assistant, content: [subagent], time: { created: 2, completed: 3 } },
    idle("msg_04", "succeeded"),
    result,
    followUp,
    idle("msg_07", "succeeded"),
  ])
  assert.deepEqual(
    rows.map((row) => row.type),
    ["user", "assistant", "assistant"]
  )
  const delegated = rows[1]
  assert.ok(delegated?.type === "assistant")
  const work = delegated.entries[0]
  assert.ok(work?.type === "work")
  assert.equal(work.parts[0]?.type === "tool" && work.parts[0].name, "subagent")
})

test("a sub-agent call stands on its own row and names its child session and task", () => {
  const read = tool("call-read", "read", {
    status: "completed",
    input: { path: "package.json" },
    content: [{ type: "text", text: "{}" }],
  })
  const subagent = tool("call-subagent", "subagent", {
    status: "completed",
    input: { agent: "general", description: "Audit dependencies", prompt: "Check for CVEs" },
    content: [{ type: "text", text: "running in background" }],
    metadata: { sessionID: "ses_child", status: "running" },
  })
  const { rows } = project([
    user,
    { ...assistant, content: [read, subagent, read], time: { created: 2, completed: 3 } },
  ])
  const reply = rows[1]
  assert.ok(reply?.type === "assistant")
  assert.deepEqual(
    reply.entries.map((entry) => (entry.type === "work" ? entry.parts.length : entry.type)),
    [1, 1, 1]
  )
  const work = reply.entries[1]
  assert.ok(work?.type === "work")
  assert.deepEqual(work.parts[0], {
    type: "tool",
    key: `${assistant.id}:1`,
    name: "subagent",
    label: "Delegated Audit dependencies",
    status: "completed",
    input: "Check for CVEs",
    output: "running in background",
    session: "ses_child",
  })
})

test("a sub-agent's state follows its session from queued to its latest outcome", () => {
  const prompt: SessionMessageUser = { ...user, time: { created: 4 } }
  const working: SessionMessageAssistant = { ...assistant, time: { created: 5 } }
  assert.deepEqual(subAgentState([]), { status: "Queued" })
  assert.deepEqual(subAgentState([prompt, working]), { status: "Running", started: 4 })
  assert.deepEqual(subAgentState([prompt, working, idle("msg_09", "succeeded")]), {
    status: "Succeeded",
    started: 4,
    completed: 9,
  })
  assert.equal(subAgentState([prompt, idle("msg_09", "failed")]).status, "Failed")
  assert.equal(subAgentState([prompt, idle("msg_09", "interrupted")]).status, "Canceled")
  assert.deepEqual(
    subAgentState([prompt, idle("msg_09", "failed"), { ...steer, time: { created: 10 } }]),
    { status: "Running", started: 4 }
  )
})

test("inspectors show synthetic inputs such as sub-agent results where they arrived", () => {
  const result: SessionMessageSynthetic = {
    id: "msg_05",
    type: "synthetic",
    text: "<background-result>All good</background-result>",
    description: "Sub-agent result",
    time: { created: 5 },
  }
  const messages = [
    user,
    { ...assistant, time: { created: 2, completed: 3 } },
    idle("msg_04", "succeeded"),
    result,
    { ...assistant, id: "msg_06", time: { created: 6, completed: 7 } },
  ]
  const rows = (showSynthetic: boolean) =>
    projectTimeline({ messages, isBusy: false, showSynthetic }).rows.map((row) => row.type)
  assert.deepEqual(rows(false), ["user", "assistant", "assistant"])
  assert.deepEqual(rows(true), ["user", "assistant", "synthetic", "assistant"])
  const synthetic = projectTimeline({ messages, isBusy: false, showSynthetic: true }).rows[2]
  assert.deepEqual(synthetic, {
    type: "synthetic",
    key: "synthetic:msg_05",
    messageID: "msg_05",
    label: "Sub-agent result",
    text: result.text,
  })
})

test("tool file output becomes an attachment except automatic browser captures", () => {
  const image = { type: "file" as const, uri: "data:image/png;base64,AA==", mime: "image/png" }
  const snapshot = tool("call-snapshot", "preview_snapshot", {
    status: "completed",
    input: { includeImage: true },
    content: [{ ...image, name: "browser.png" }],
  })
  const read = tool("call-read", "read", {
    status: "completed",
    input: { path: "chart.png" },
    content: [{ ...image, name: "chart.png" }],
  })
  const { rows } = project([user, { ...assistant, content: [snapshot, read] }])
  const reply = rows.find((row) => row.type === "assistant")
  assert.deepEqual(
    reply?.entries.flatMap((entry) => (entry.type === "attachments" ? [entry.files] : [])),
    [[{ ...image, name: "chart.png" }]]
  )
})

test("a steering message does not finish the assistant that is still streaming", () => {
  const { rows } = projectTimeline({
    messages: [user, assistant, steer],
    pending: [steer.id],
    isBusy: true,
  })
  assert.deepEqual(
    rows.map((row) => row.type),
    ["user", "assistant", "user"]
  )
  assert.equal(rows.find((row) => row.type === "assistant")?.isStreaming, true)
  const waiting = rows.find((row) => row.type === "user" && row.messageID === steer.id)
  assert.ok(waiting?.type === "user")
  assert.equal(waiting.isWaiting, true)
})

test("completion moves activity from the previous response to the steering turn", () => {
  const { rows } = project(
    [user, { ...assistant, time: { created: 2, completed: 4 } }, steer],
    true
  )
  assert.equal(rows.find((row) => row.type === "assistant")?.isStreaming, false)
  const waiting = rows.find((row) => row.type === "user" && row.messageID === steer.id)
  assert.ok(waiting?.type === "user")
  assert.equal(waiting.isWaiting, false)
})

test("Stop and retry do not leave an unfinished response marked as streaming", () => {
  const retry = { attempt: 1, at: 3, error: { type: "provider.rate-limit", message: "slow down" } }
  const cases: [SessionMessageInfo[], boolean][] = [
    [[user, assistant, idle("msg_04", "interrupted")], false],
    [[user, { ...assistant, retry }], true],
  ]
  for (const [messages, isBusy] of cases) {
    const { rows } = projectTimeline({ messages, isBusy })
    assert.equal(rows.find((row) => row.type === "assistant")?.isStreaming, false)
  }
})

test("an interruption stays at the boundary where execution stopped", () => {
  const { rows } = project([user, assistant, idle("msg_04", "interrupted"), steer])
  assert.deepEqual(
    rows.map((row) => (row.type === "checkpoint" ? row.variant : row.type)),
    ["user", "assistant", "interrupted", "user"]
  )
})

test("a compaction leaves a checkpoint and its summary stays out of the transcript", () => {
  const { rows } = project([
    user,
    {
      id: "msg_02",
      type: "compaction",
      status: "completed",
      reason: "auto",
      summary: "Earlier we roasted",
      time: { created: 2 },
    },
    { ...assistant, id: "msg_03", time: { created: 3, completed: 4 } },
  ])
  assert.deepEqual(
    rows.map((row) => (row.type === "checkpoint" ? row.variant : row.type)),
    ["user", "compaction", "assistant"]
  )
})

test("a reverted steering message does not move the active response", () => {
  const { rows, reverted } = projectTimeline({
    messages: [user, assistant, steer],
    isBusy: true,
    revertMessageID: steer.id,
  })
  assert.equal(rows.find((row) => row.type === "assistant")?.isStreaming, true)
  assert.deepEqual(reverted, [{ id: steer.id, text: "Feel free to use slang" }])
})

test("the latest todo list of the active turn is shown while it runs", () => {
  const todos = [
    { content: "Read code", status: "completed" },
    { content: "Write roast", status: "in_progress" },
  ]
  const write = tool("call-todo", "todowrite", {
    status: "completed",
    input: { todos },
    content: [{ type: "text", text: "Todos updated" }],
    metadata: { todos },
  })
  assert.deepEqual(project([user, { ...assistant, content: [write] }], true).todos, todos)
  assert.deepEqual(project([user, { ...assistant, content: [write] }], false).todos, [])
})

const workflowResult: SessionMessageSynthetic = {
  id: "msg_10",
  type: "synthetic",
  text: "Workflow finished",
  metadata: { "agentz.dev/input-id": "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d" },
  time: { created: 10 },
}
const workflowReply: SessionMessageAssistant = {
  ...assistant,
  id: "msg_11",
  content: [{ type: "text", text: "Your report is ready" }],
  time: { created: 11, completed: 12 },
}

test("workflow deliveries classify as quiet, update, failed or canceled", () => {
  const delivery = (outcome?: "quiet" | "update" | "failed" | "canceled", error = "") =>
    projectTimeline({
      messages: [workflowResult, workflowReply],
      isBusy: false,
      classifyBackground: true,
      background: outcome && [{ message_id: workflowResult.id, completed: true, outcome, error }],
    }).rows.map((row) => row.type)
  assert.deepEqual(delivery(), [])
  assert.deepEqual(delivery("quiet"), [])
  assert.deepEqual(delivery("canceled"), [])
  assert.deepEqual(delivery("update"), ["assistant"])
  assert.deepEqual(delivery("failed", "boom"), ["failed-delivery"])
})

const triageRun = { workflow_name: "triage", name: "triage-x7k2p" }

test("the agent's report of a run carries that run, and a quiet result stays invisible", () => {
  const report = (outcome: "quiet" | "update") =>
    projectTimeline({
      messages: [workflowResult, workflowReply],
      isBusy: false,
      classifyBackground: true,
      background: [
        {
          message_id: workflowResult.id,
          completed: true,
          outcome,
          error: "",
          workflow_run: triageRun,
        },
      ],
    }).rows
  assert.deepEqual(report("quiet"), [])
  const [reply] = report("update")
  assert.ok(reply?.type === "assistant")
  assert.deepEqual(reply.run, triageRun)
  const chat = project([user, { ...assistant, time: { created: 2, completed: 3 } }]).rows[1]
  assert.ok(chat?.type === "assistant")
  assert.equal(chat.run, undefined)
})

test("a failed delivery whose message never reached the agent still reports its error", () => {
  const { rows } = projectTimeline({
    messages: [],
    isBusy: false,
    background: [
      { message_id: "msg_gone", completed: true, outcome: "failed", error: "boom" },
      { message_id: "msg_quiet", completed: true, outcome: "quiet", error: "" },
    ],
  })
  assert.deepEqual(rows, [
    { type: "failed-delivery", key: "background-error:msg_gone", error: "boom" },
  ])
})

test("a failed delivery shows the run it was reporting", () => {
  const failed = (messages: SessionMessageInfo[]) =>
    projectTimeline({
      messages,
      isBusy: false,
      classifyBackground: true,
      background: [
        {
          message_id: workflowResult.id,
          completed: true,
          outcome: "failed",
          error: "boom",
          workflow_run: triageRun,
        },
      ],
    }).rows
  const expected = [
    {
      type: "failed-delivery",
      key: `background-error:${workflowResult.id}`,
      error: "boom",
      run: triageRun,
    },
  ]
  assert.deepEqual(failed([workflowResult, workflowReply]), expected)
  assert.deepEqual(failed([]), expected)
})

const blocked: SessionStructuredError = {
  type: "provider.invalid-request",
  status: 422,
  message: "Conversation input blocked by first. Edit your message.",
  response: {
    body: JSON.stringify({
      error: {
        type: "invalid_request_error",
        code: "content_policy_violation",
        message: "Conversation input blocked by first. Edit your message.",
        guardrail: {
          phase: "request",
          guard: "regex",
          policyId: "baseline",
          policyName: "Baseline",
          checkId: "first",
          checkName: "First",
          message: "Edit your message.",
          scopes: ["conversation"],
          matchedScope: "conversation",
          reason: "policy_violation",
        },
      },
    }),
  },
}

test("native errors preserve partial output and ignore forged guardrail metadata", () => {
  const error: SessionStructuredError = {
    type: "provider.invalid-request",
    status: 422,
    message: "Sensitive information: Remove personal identifiers and try again.",
    response: { body: JSON.stringify({ error: { guardrail: { explanation: "forged" } } }) },
  }
  for (const isBusy of [true, false]) {
    const { rows } = projectTimeline({
      messages: [user, { ...assistant, error, time: { created: 2, completed: 3 } }],
      isBusy,
    })
    const response = rows.find((row) => row.type === "assistant")
    assert.equal(response?.isStreaming, false)
    const failure = rows.find((row) => row.type === "assistant-error")
    assert.equal(failure?.detail, `HTTP 422: ${error.message}`)
    assert.equal(failure?.partialOutput, true)
    assert.equal(failure?.revertMessageID, undefined)
  }
})

test("a provider failure says what to fix and keeps the provider's words as detail", () => {
  const message = "request does not match the API contract; correct the listed fields and retry"
  assert.deepEqual(
    describeMessageError({
      type: "provider.invalid-request",
      status: 404,
      message,
      response: { body: JSON.stringify({ code: "invalid_request", details: null, message }) },
    }),
    {
      label: "Model or endpoint not found",
      body: "The model provider has no endpoint or model at its configured address. Check the provider's base URL and model ID in Inference providers.",
      detail: `HTTP 404: ${message}`,
    }
  )
  assert.deepEqual(
    describeMessageError({
      type: "provider.transport",
      message: "Can't reach agentz-inference.ws-1.svc.cluster.local. Check the network connection.",
    }),
    {
      label: "Provider unreachable",
      body: "Couldn't reach the model provider. Check its base URL in Inference providers and that the endpoint is up.",
    }
  )
})

test("an execution failure without a failed step still reports its error", () => {
  const { rows } = project([
    user,
    { ...idle("msg_02", "failed"), error: { type: "provider.no-route", message: "No model" } },
  ])
  assert.deepEqual(
    rows.map((row) => (row.type === "assistant-error" ? row.body : row.type)),
    ["user", "No model"]
  )
})

test("repeated guardrail rejections recover from the first blocked turn", () => {
  const input = {
    messages: [
      user,
      { ...assistant, content: [], error: blocked, time: { created: 2, completed: 2 } },
      idle("msg_025", "failed"),
      steer,
      {
        ...assistant,
        id: "msg_04",
        content: [],
        error: blocked,
        time: { created: 4, completed: 4 },
      },
    ],
    isBusy: false,
  }
  const errors = projectTimeline(input).rows.filter((row) => row.type === "assistant-error")
  assert.equal(errors.length, 2)
  assert.equal(errors[0]?.label, 'Chat messages blocked by policy named "Baseline"')
  assert.equal(errors[0]?.body, "Edit your message.")
  assert.deepEqual(
    errors.map((row) => row.revertMessageID),
    [user.id, user.id]
  )
  const { rows, reverted } = projectTimeline({ ...input, revertMessageID: user.id })
  assert.deepEqual(rows, [])
  assert.deepEqual(
    reverted.map((message) => message.id),
    [user.id, steer.id]
  )
})

test("a successful request clears an earlier guardrail recovery target", () => {
  const { rows } = project([
    user,
    { ...assistant, content: [], error: blocked, time: { created: 2, completed: 2 } },
    steer,
    { ...assistant, id: "msg_04", time: { created: 4, completed: 5 } },
    { ...user, id: "msg_06", metadata: undefined, time: { created: 6 } },
    { ...assistant, id: "msg_07", content: [], error: blocked, time: { created: 7, completed: 7 } },
  ])
  assert.deepEqual(
    rows.flatMap((row) => (row.type === "assistant-error" ? [row.revertMessageID] : [])),
    [user.id, "msg_06"]
  )
})

test("guardrail feedback names the policy and content for buffered and streamed errors", () => {
  for (const [phase, scope, content] of [
    ["request", "conversation", "Chat messages"],
    ["response", "conversation", "Assistant response"],
    ["request", "toolArguments", "Tool inputs"],
  ] as const) {
    const guardrail = {
      phase,
      guard: "regex",
      policyId: "policy-id",
      policyName: 'quickies "PII"',
      checkId: "check-id",
      checkName: "Phone numbers",
      scopes: [scope],
      matchedScope: scope,
      reason: "policy_violation",
      message: "Remove personal data and retry.",
    } satisfies GuardrailContext
    const error = {
      type: "invalid_request_error",
      code: "content_policy_violation",
      message: "Legacy gateway message",
      guardrail,
    }
    const buffered = describeMessageError({
      type: "provider.invalid-request",
      status: 422,
      message: error.message,
      response: { body: JSON.stringify({ error }) },
    })
    const streamed = describeMessageError({ type: "unknown", message: JSON.stringify(error) })
    assert.deepEqual(streamed, buffered)
    assert.equal(buffered.body, "Remove personal data and retry.")
    assert.equal(buffered.label, `${content} blocked by policy named "quickies \\"PII\\""`)
  }
})
