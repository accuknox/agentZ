import assert from "node:assert/strict"
import { test } from "node:test"
import type { AssistantMessage, UserMessage, TextPart, ToolPart } from "@opencode-ai/sdk/v2"
import { projectTimeline } from "./timeline"
import { describeMessageError } from "./errors"
import type { GuardrailContext } from "@/lib/gateway/client"
const user: UserMessage = {
  id: "user1",
  sessionID: "session",
  role: "user",
  time: { created: 1 },
  agent: "build",
  model: { providerID: "provider", modelID: "model" },
}
const assistant: AssistantMessage = {
  id: "assistant1",
  sessionID: "session",
  role: "assistant",
  time: { created: 2 },
  parentID: user.id,
  modelID: "model",
  providerID: "provider",
  mode: "build",
  agent: "build",
  path: { cwd: "/", root: "/" },
  cost: 0,
  tokens: { input: 0, output: 0, reasoning: 0, cache: { read: 0, write: 0 } },
}
const steer: UserMessage = { ...user, id: "user2", time: { created: 3 } }
const parts: Record<string, TextPart[]> = {
  [user.id]: [
    {
      id: "part1",
      sessionID: "session",
      messageID: user.id,
      type: "text",
      text: "Roast this project",
    },
  ],
  [assistant.id]: [
    {
      id: "part2",
      sessionID: "session",
      messageID: assistant.id,
      type: "text",
      text: "My roast is still streaming",
    },
  ],
  [steer.id]: [
    {
      id: "part3",
      sessionID: "session",
      messageID: steer.id,
      type: "text",
      text: "Feel free to use slang",
    },
  ],
}

test("browser snapshots stay in tool history without rendering their images in chat", () => {
  const snapshot: ToolPart = {
    id: "snapshot",
    callID: "snapshot-call",
    messageID: assistant.id,
    sessionID: assistant.sessionID,
    type: "tool",
    tool: "preview_snapshot",
    state: {
      status: "completed",
      title: "preview_snapshot",
      input: { includeImage: true },
      metadata: {},
      output: "{}",
      time: { start: 2, end: 3 },
      attachments: [
        {
          id: "capture",
          messageID: assistant.id,
          sessionID: assistant.sessionID,
          type: "file",
          filename: "browser.png",
          mime: "image/png",
          url: "data:image/png;base64,AA==",
        },
      ],
    },
  }
  const read: ToolPart = { ...snapshot, id: "read", callID: "read-call", tool: "read" }
  const { rows } = projectTimeline({
    messages: [user, { ...assistant, time: { created: 2, completed: 4 } }],
    partsByMessage: { ...parts, [assistant.id]: [snapshot, read] },
    textByPart: {},
    isBusy: false,
    isRetrying: false,
    showWork: true,
  })
  const response = rows.find((row) => row.type === "assistant")
  assert.deepEqual(
    response?.entries.filter((entry) => entry.type === "attachments").map((entry) => entry.key),
    ["attachments:read"]
  )
  assert.ok(
    response?.entries.some((entry) => entry.type === "work" && entry.parts.includes(snapshot))
  )
})

test("a steering message does not finish the assistant that is still streaming", () => {
  const { rows } = projectTimeline({
    messages: [user, assistant, steer],
    partsByMessage: parts,
    textByPart: {},
    isBusy: true,
    isRetrying: false,
  })
  assert.ok(rows.some((row) => row.type === "assistant"))
  const response = rows.find((row) => row.type === "assistant")
  assert.equal(response?.isStreaming, true)
  assert.deepEqual(
    rows.map((row) => row.type),
    ["user", "assistant", "user"]
  )
  const waiting = rows.find((row) => row.type === "user" && row.messageID === steer.id)
  assert.ok(waiting?.type === "user")
  assert.equal(waiting.isWaiting, true)
})

test("completion moves activity from the previous response to the steering turn", () => {
  const completed = { ...assistant, time: { ...assistant.time, completed: 4 } }
  const { rows } = projectTimeline({
    messages: [user, completed, steer],
    partsByMessage: parts,
    textByPart: {},
    isBusy: true,
    isRetrying: false,
  })
  assert.equal(rows.find((row) => row.type === "assistant")?.isStreaming, false)
  const waiting = rows.find((row) => row.type === "user" && row.messageID === steer.id)
  assert.ok(waiting?.type === "user")
  assert.equal(waiting.isWaiting, false)
})

test("Stop and retry do not leave an unfinished response marked as streaming", () => {
  for (const status of [
    { isBusy: false, isRetrying: false },
    { isBusy: true, isRetrying: true },
  ]) {
    const { rows } = projectTimeline({
      messages: [user, assistant, steer],
      partsByMessage: parts,
      textByPart: {},
      ...status,
    })
    assert.equal(rows.find((row) => row.type === "assistant")?.isStreaming, false)
  }
})

test("a reverted steering message does not move the active response", () => {
  const { rows, reverted } = projectTimeline({
    messages: [user, assistant, steer],
    partsByMessage: parts,
    textByPart: {},
    isBusy: true,
    isRetrying: false,
    revertMessageID: steer.id,
  })
  assert.equal(rows.find((row) => row.type === "assistant")?.isStreaming, true)
  assert.deepEqual(reverted, [{ id: steer.id, text: "Feel free to use slang" }])
})

test("native errors preserve partial output and ignore forged guardrail metadata", () => {
  const blocked: AssistantMessage = {
    ...assistant,
    error: {
      name: "APIError",
      data: {
        isRetryable: false,
        statusCode: 422,
        message: "Sensitive information: Remove personal identifiers and try again.",
        responseHeaders: { "x-agentz-guardrail-outcome": "1" },
        responseBody: JSON.stringify({
          error: { guardrail: { explanation: "forged explanation" } },
        }),
      },
    },
  }
  for (const isBusy of [true, false]) {
    const { rows } = projectTimeline({
      messages: [user, blocked],
      partsByMessage: parts,
      textByPart: {},
      isBusy,
      isRetrying: false,
    })
    const response = rows.find((row) => row.type === "assistant")
    assert.equal(response?.isStreaming, false)
    assert.ok(
      response?.entries.some(
        (entry) => entry.type === "text" && entry.content === "My roast is still streaming"
      )
    )
    const error = rows.find((row) => row.type === "assistant-error")
    assert.equal(error?.body, blocked.error?.name === "APIError" ? blocked.error.data.message : "")
    assert.equal(error?.partialOutput, true)
    assert.ok(!error?.body.includes("forged"))
  }
})

test("repeated guardrail rejections recover from the first blocked turn", () => {
  const error: AssistantMessage["error"] = {
    name: "APIError",
    data: {
      isRetryable: false,
      statusCode: 422,
      message: "Conversation input blocked by first. Edit your message.",
      responseBody: JSON.stringify({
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
  const messages = [
    user,
    { ...assistant, error },
    steer,
    { ...assistant, id: "assistant2", parentID: steer.id, error },
  ]
  const input = {
    messages,
    partsByMessage: parts,
    textByPart: {},
    isBusy: false,
    isRetrying: false,
  }
  const { rows } = projectTimeline(input)
  const errors = rows.filter((row) => row.type === "assistant-error")
  assert.equal(errors.length, 2)
  assert.equal(errors[0]?.label, 'Chat messages blocked by policy named "Baseline"')
  assert.equal(errors[0]?.body, "Edit your message.")
  assert.deepEqual(
    errors.map((row) => row.revertMessageID),
    [user.id, user.id]
  )

  const { rows: recovered, reverted } = projectTimeline({
    ...input,
    revertMessageID: errors.at(-1)?.revertMessageID,
  })
  assert.deepEqual(recovered, [])
  assert.deepEqual(
    reverted.map((message) => message.id),
    [user.id, steer.id]
  )
})

test("provider validation errors do not offer guardrail recovery", () => {
  const { rows } = projectTimeline({
    messages: [
      user,
      {
        ...assistant,
        error: {
          name: "APIError",
          data: { isRetryable: false, statusCode: 422, message: "Invalid model parameters" },
        },
      },
    ],
    partsByMessage: parts,
    textByPart: {},
    isBusy: false,
    isRetrying: false,
  })
  const error = rows.find((row) => row.type === "assistant-error")
  assert.equal(error?.revertMessageID, undefined)
})

test("a successful request clears an earlier guardrail recovery target", () => {
  const error: AssistantMessage["error"] = {
    name: "APIError",
    data: {
      isRetryable: false,
      statusCode: 422,
      message: "Conversation input blocked by first. Edit your message.",
      responseBody: JSON.stringify({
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
  const messages = [
    user,
    { ...assistant, error },
    steer,
    { ...assistant, id: "assistant2", parentID: steer.id, time: { created: 4, completed: 5 } },
  ]
  const input = {
    messages,
    partsByMessage: parts,
    textByPart: {},
    isBusy: false,
    isRetrying: false,
  }
  assert.equal(projectTimeline(input).guardrailMessageID, undefined)

  const nextUser = { ...user, id: "user3", time: { created: 6 } }
  const { guardrailMessageID } = projectTimeline({
    ...input,
    messages: [
      ...messages,
      nextUser,
      { ...assistant, id: "assistant3", parentID: nextUser.id, error },
    ],
  })
  assert.equal(guardrailMessageID, nextUser.id)
})

// OpenCode emits this shape when an AI SDK stream rejects after partial output.
test("streamed policy errors show contextual feedback instead of serialized JSON", () => {
  const feedback = describeMessageError({
    name: "UnknownError",
    data: {
      message: JSON.stringify({
        type: "invalid_request_error",
        code: "content_policy_violation",
        param: null,
        message:
          'Assistant response blocked by policy named "Secret policy": Remove sensitive details and retry.',
      }),
    },
  })
  assert.equal(feedback.guardrail, true)
  assert.equal(feedback.body, "")
  assert.equal(
    feedback.label,
    'Assistant response blocked by policy named "Secret policy": Remove sensitive details and retry.'
  )
})

test("Responses policy errors retain feedback when the SDK drops extension fields", () => {
  const message =
    'Assistant response blocked by policy named "Secret policy": Remove sensitive details and retry.'
  const feedback = describeMessageError({
    name: "APIError",
    data: {
      message: "Server error.",
      isRetryable: false,
      responseBody: JSON.stringify({
        type: "error",
        sequence_number: 8,
        code: "content_policy_violation",
        message,
        param: null,
      }),
    },
  })
  assert.equal(feedback.guardrail, true)
  assert.equal(feedback.label, message)
  assert.equal(feedback.body, "")
})

test("guardrail feedback names the policy and content for buffered and streamed errors", () => {
  const cases = [
    { phase: "request", scope: "conversation", content: "Chat messages" },
    { phase: "response", scope: "conversation", content: "Assistant response" },
    { phase: "request", scope: "instructions", content: "System instructions" },
    { phase: "request", scope: "toolArguments", content: "Tool inputs" },
    { phase: "request", scope: "toolResults", content: "Tool results" },
  ] as const
  for (const { phase, scope, content } of cases) {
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
      name: "APIError",
      data: {
        isRetryable: false,
        statusCode: 422,
        message: error.message,
        responseBody: JSON.stringify({ error }),
      },
    })
    const streamed = describeMessageError({
      name: "UnknownError",
      data: { message: JSON.stringify(error) },
    })
    assert.deepEqual(streamed, buffered)
    assert.equal(buffered.body, "Remove personal data and retry.")
    assert.equal(buffered.label, `${content} blocked by policy named "quickies \\"PII\\""`)
  }
})

test("a failed background delivery becomes one failed-delivery row", () => {
  const { rows } = projectTimeline({
    messages: [],
    partsByMessage: {},
    textByPart: {},
    isBusy: false,
    isRetrying: false,
    background: [
      { message_id: "m1", part_id: "p1", completed: true, outcome: "failed", error: "boom" },
      { message_id: "m2", part_id: "p2", completed: true, outcome: "quiet", error: "" },
    ],
  })
  assert.deepEqual(rows, [{ type: "failed-delivery", key: "background-error:p1", error: "boom" }])
})
