import assert from "node:assert/strict"
import { test } from "node:test"
import type {
  ChatBackground,
  SessionMessageAssistant,
  SessionMessageAssistantTool,
  SessionMessageIdle,
  SessionMessageInfo,
  SessionMessageSynthetic,
  SessionMessageUser,
  SessionStructuredError,
  GuardrailContext,
} from "@/lib/gateway/client"
import { projectTimeline, subAgentState, type WorkPart } from "./timeline"
import { describeMessageError } from "@/lib/opencode/errors"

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

test("an admitted first prompt is not waiting on a previous step", () => {
  const { rows } = projectTimeline({ messages: [user], pending: [user.id], isBusy: true })
  const [prompt] = rows
  assert.ok(prompt?.type === "user")
  assert.equal(prompt.isWaiting, false)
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
  assert.deepEqual(delivery("update"), ["assistant"])
  assert.deepEqual(delivery("failed", "boom"), ["assistant", "failed-delivery"])
})

const triageRun = { workflow_name: "triage", name: "triage-x7k2p" }

test("the agent's report of a run carries that run", () => {
  const [reply] = projectTimeline({
    messages: [workflowResult, workflowReply],
    isBusy: false,
    classifyBackground: true,
    background: [
      {
        message_id: workflowResult.id,
        completed: true,
        outcome: "update",
        error: "",
        workflow_run: triageRun,
      },
    ],
  }).rows
  assert.ok(reply?.type === "assistant")
  assert.deepEqual(reply.run, triageRun)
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
  const [reply, ...rest] = failed([workflowResult, workflowReply])
  assert.ok(reply?.type === "assistant")
  assert.equal(reply.run, undefined)
  assert.deepEqual(rest, expected)
  assert.deepEqual(failed([]), expected)
})

const stepResult: SessionMessageSynthetic = {
  ...workflowResult,
  id: "msg_20",
  text: "<step-results>",
  metadata: {
    "agentz.dev/input-id": "1b2c3d4e-5f60-4a7b-8c9d-0e1f2a3b4c5d",
    "agentz.dev/steps": ["extract-a", "extract-b"],
  },
}
const resumed: SessionMessageAssistant = {
  ...assistant,
  id: "msg_21",
  content: [{ type: "text", text: "Both extractions finished" }],
  time: { created: 21 },
}
const resume = (
  background: Partial<ChatBackground>,
  messages: SessionMessageInfo[] = [stepResult, resumed],
  isBusy = true
) =>
  projectTimeline({
    messages,
    isBusy,
    classifyBackground: true,
    background: [
      { message_id: stepResult.id, completed: false, error: "", step_result: true, ...background },
    ],
  }).rows

test("step results resume the conversation live, before and whatever their outcome", () => {
  const live = resume({})
  assert.deepEqual(live[0], {
    type: "step-results",
    key: `step-results:${stepResult.id}`,
    messageID: stepResult.id,
    steps: ["extract-a", "extract-b"],
  })
  const reply = live[1]
  assert.ok(reply?.type === "assistant")
  assert.equal(reply.isStreaming, true)
  assert.deepEqual(
    resume({ completed: true, outcome: "quiet" }, undefined, false).map((row) => row.type),
    ["step-results", "assistant"]
  )
})

test("a step result waits for the server to say it is one", () => {
  const rows = projectTimeline({
    messages: [stepResult, resumed],
    isBusy: true,
    classifyBackground: true,
    background: [],
  }).rows
  assert.deepEqual(rows, [])
})

test("a failed step-result continuation keeps its answer and the attempts it carried", () => {
  const failed: Partial<ChatBackground> = {
    completed: true,
    outcome: "failed",
    error: "turn interrupted",
  }
  assert.deepEqual(resume(failed, undefined, false).slice(1), [
    {
      type: "assistant",
      key: `assistant:${stepResult.id}`,
      createdAt: resumed.time.created,
      entries: [{ type: "text", key: `${resumed.id}:0`, content: "Both extractions finished" }],
      isStreaming: false,
    },
    {
      type: "failed-delivery",
      key: `background-error:${stepResult.id}`,
      error: "turn interrupted",
      steps: ["extract-a", "extract-b"],
    },
  ])
  assert.deepEqual(resume(failed, []), [
    {
      type: "failed-delivery",
      key: `background-error:${stepResult.id}`,
      error: "turn interrupted",
      steps: [],
    },
  ])
})

test("a run_steps call stands alone, naming its steps before the gateway answers", () => {
  const steps = [
    { name: "extract-a", bash: "true" },
    { name: "extract-b", bash: "true" },
  ]
  const submitting = tool("call-steps", "run_steps", {
    status: "running",
    input: { steps },
    metadata: { title: "Run 2 steps", scope: "chat", scopeId: "ses_root" },
  })
  const submitted = [
    { id: "steps-1-extract-a", name: "extract-a", batch_id: "steps-1", reused: false },
    { id: "steps-0-extract-b", name: "extract-b", batch_id: "steps-0", reused: true },
  ]
  const started = tool("call-steps", "run_steps", {
    status: "completed",
    input: { steps },
    content: [{ type: "text", text: "Started 1 step. 1 already existed." }],
    metadata: { scope: "chat", scopeId: "ses_root", steps: submitted },
  })
  const read = tool("call-read", "read", {
    status: "completed",
    input: { path: "a.txt" },
    content: [{ type: "text", text: "a" }],
  })
  const call = (state: SessionMessageAssistantTool) => {
    const reply = project([user, { ...assistant, content: [read, state] }], true).rows[1]
    assert.ok(reply?.type === "assistant")
    assert.equal(reply.entries.length, 2)
    const part = reply.entries[1]?.type === "work" ? reply.entries[1].parts[0] : undefined
    assert.ok(part?.type === "tool")
    return part.steps
  }
  assert.deepEqual(call(submitting), {
    names: ["extract-a", "extract-b"],
    scope: "chat",
    scopeId: "ses_root",
  })
  assert.deepEqual(call(started), {
    names: ["extract-a", "extract-b"],
    scope: "chat",
    scopeId: "ses_root",
    steps: submitted,
  })
  assert.deepEqual(
    call(tool("call-steps", "run_steps", { status: "running", input: {}, metadata: {} })),
    {
      names: [],
    }
  )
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
  const message = "request does not match the API contract. Correct the listed fields and retry"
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

test("a workflow run's start reads as its instructions, not a person's message", () => {
  const start: SessionMessageUser = {
    id: "msg_01",
    type: "user",
    text: "Execute the workflow...\n\nFrozen workflow JSON:\n\n{}",
    metadata: { "agentz.dev/workflow-run": "triage-x7k2p" },
    time: { created: 1 },
  }
  const [row] = project([start, { ...assistant, time: { created: 2, completed: 3 } }]).rows
  assert.deepEqual(row, {
    type: "synthetic",
    key: "synthetic:msg_01",
    messageID: "msg_01",
    label: "Workflow run instructions",
    text: start.text,
  })
})

test("presence follows current work even when tool details are collapsed", () => {
  const reading = tool("call-read", "read", {
    status: "running",
    metadata: {},
    input: { path: "notes.md" },
  })
  const finished = tool("call-2", "shell", {
    status: "completed",
    input: { command: "pwd" },
    content: [],
  })
  const activity = (content: typeof assistant.content) =>
    projectTimeline({ messages: [user, { ...assistant, content }], isBusy: true, showWork: false })
      .activity
  assert.deepEqual(activity([finished, reading]), { phase: "working", eventId: reading.id })
  assert.deepEqual(activity([finished]), { phase: "working", eventId: finished.id })
  assert.equal(activity([reading, { type: "reasoning", text: "Checking" }])?.phase, "thinking")
  assert.deepEqual(activity([finished, { type: "text", text: "Hello" }]), {
    phase: "responding",
    eventId: assistant.id + ":1",
  })
  assert.equal(project([user, assistant], false).activity, undefined)
})

test("the reply replaces the working indicator until the idle event arrives", () => {
  const complete = { ...assistant, time: { created: 2, completed: 3 } }
  for (const step of [assistant, complete]) {
    const { rows, activity } = project([user, step], true)
    assert.equal(rows.at(-1)?.type, "assistant")
    assert.equal(activity?.phase, "responding")
  }
  const next = { ...assistant, id: "msg_03", content: [] }
  assert.equal(project([user, complete, next], true).activity?.phase, "working")
})

const visit = (id: string, url: string, tabId = "tab-1") =>
  tool(id, "preview_open", {
    status: "completed",
    input: { url },
    content: [],
    metadata: { title: "preview_open", tabId },
  })
const act = (id: string) =>
  tool(id, "preview_act", {
    status: "running",
    input: { action: "click" },
    metadata: { title: "Click 8:00 PM" },
  })
const browserEntries = (
  messages: SessionMessageInfo[],
  input: { isBusy: boolean; showWork?: boolean }
) =>
  projectTimeline({ messages, groupBrowser: true, ...input }).rows.flatMap((row) =>
    row.type === "assistant" ? row.entries.filter((entry) => entry.type === "browser") : []
  )

test("one browser card follows the latest browsing step and keeps a stable key", () => {
  const first: SessionMessageAssistant = {
    ...assistant,
    content: [{ type: "text", text: "Opening" }, visit("call-1", "https://www.example.com/a")],
    time: { created: 2, completed: 3 },
  }
  const second: SessionMessageAssistant = {
    ...assistant,
    id: "msg_03",
    content: [{ type: "text", text: "Found it" }, act("call-2")],
    time: { created: 4 },
  }
  const [before] = browserEntries([user, first], { isBusy: true })
  const { rows, activity } = projectTimeline({
    messages: [user, first, second],
    isBusy: true,
    groupBrowser: true,
  })
  const reply = rows.at(-1)
  assert.ok(reply?.type === "assistant")
  assert.deepEqual(
    reply.entries.map((entry) => entry.type),
    ["text", "text", "browser"]
  )
  const card = reply.entries.at(-1)
  assert.ok(card?.type === "browser")
  assert.equal(card.key, before?.key)
  assert.equal(card.live, true)
  assert.equal(card.tabId, "tab-1")
  assert.deepEqual(card.sites, ["example.com"])
  assert.equal(activity?.browser, card)
  assert.equal(activity?.workShown, true)
})

test("a browsing step reads as a short action, apart from the agent's own progress", () => {
  const progress = tool("call-progress", "report_progress", {
    status: "completed",
    input: {},
    content: [],
    metadata: { title: "Checking evening ticket prices" },
  })
  const card = (content: SessionMessageAssistant["content"]) =>
    browserEntries([user, { ...assistant, content }], { isBusy: true })[0]
  assert.equal(card([act("call-1")])?.step, "Clicking")
  assert.equal(card([act("call-1")])?.progress, undefined)
  assert.equal(card([visit("call-1", "https://example.com")])?.step, "Opened page")
  assert.equal(card([progress, act("call-1")])?.progress, "Checking evening ticket prices")
})

test("browser calls fold into the card with their details and leave other work alone", () => {
  const read = tool("call-read", "read", {
    status: "completed",
    input: { path: "notes.md" },
    content: [{ type: "text", text: "notes" }],
  })
  const status = tool("call-status", "preview_status", {
    status: "completed",
    input: {},
    content: [],
  })
  const content: SessionMessageAssistant["content"] = [
    { type: "reasoning", text: "Look it up" },
    visit("call-1", "https://example.com/a"),
    read,
    status,
    act("call-2"),
  ]
  const entries = (showWork: boolean, groupBrowser: boolean) => {
    const messages = [user, { ...assistant, content }]
    const row = projectTimeline({ messages, isBusy: true, showWork, groupBrowser }).rows[1]
    assert.ok(row?.type === "assistant")
    return row.entries
  }
  const names = (parts: WorkPart[]) =>
    parts.map((part) => (part.type === "tool" ? part.name : part.type))

  const [work, card] = entries(true, true)
  assert.ok(work?.type === "work" && card?.type === "browser")
  assert.deepEqual(names(work.parts), ["reasoning", "read"])
  assert.deepEqual(names(card.parts), ["preview_open", "preview_status", "preview_act"])
  const open = card.parts[0]
  assert.ok(open?.type === "tool")
  assert.equal(open.label, "Opened page")
  assert.match(open.input, /https:\/\/example\.com\/a/)

  // Work that is hidden stays hidden, and a transcript without a card keeps every call in place.
  const hidden = entries(false, true)[0]
  assert.ok(hidden?.type === "browser")
  assert.deepEqual(hidden.parts, [])
  const plain = entries(true, false)
  assert.equal(plain.length, 1)
  assert.ok(plain[0]?.type === "work")
  assert.equal(plain[0].parts.length, 5)
})

test("a finished browser card says how the browsing ended", () => {
  const failed = tool("call-2", "preview_act", {
    status: "error",
    input: { action: "click" },
    error: { type: "tool.execution", message: "Element is gone" },
  })
  const done = { created: 2, completed: 3 }
  const open = visit("call-1", "https://example.com")
  const outcome = (content: SessionMessageAssistant["content"], ...rest: SessionMessageInfo[]) => {
    const [entry] = browserEntries([user, { ...assistant, content, time: done }, ...rest], {
      isBusy: false,
    })
    assert.equal(entry?.live, false)
    return entry?.outcome
  }
  assert.equal(outcome([open], idle("msg_04", "succeeded")), "completed")
  assert.equal(outcome([open, failed], idle("msg_04", "succeeded")), "partial")
  const stopped = tool("call-3", "preview_act", {
    status: "completed",
    input: { steps: [] },
    content: [],
    metadata: { title: "Fill the form", tabId: "tab-1", completedSteps: 2, stopped: "changed" },
  })
  assert.equal(outcome([open, stopped], idle("msg_04", "succeeded")), "partial")
  assert.equal(outcome([failed], idle("msg_04", "succeeded")), "failed")
  assert.equal(outcome([open], idle("msg_04", "interrupted")), "stopped")
  assert.equal(
    outcome([open], {
      ...idle("msg_04", "failed"),
      error: { type: "provider.error", message: "down" },
    }),
    "failed"
  )
})

test("only the running turn's browser card is live", () => {
  const messages: SessionMessageInfo[] = [
    user,
    {
      ...assistant,
      content: [visit("call-1", "https://a.example")],
      time: { created: 2, completed: 3 },
    },
    idle("msg_03", "succeeded"),
    { ...user, id: "msg_04", metadata: {} },
    { ...assistant, id: "msg_05", content: [visit("call-2", "https://b.example")] },
  ]
  assert.deepEqual(
    browserEntries(messages, { isBusy: true, showWork: true }).map((entry) => entry.live),
    [false, true]
  )
})

test("checking browser state alone does not show a card", () => {
  const status = tool("call-1", "preview_status", { status: "completed", input: {}, content: [] })
  assert.deepEqual(
    browserEntries([user, { ...assistant, content: [status] }], { isBusy: true }),
    []
  )
})
