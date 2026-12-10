import assert from "node:assert/strict"
import { test } from "node:test"
import type { AppOperationResponse, AppSpan } from "@/lib/gateway/client"
import { readTraceRecording } from "./trace-recording"

const span = (id: number, overrides: Partial<AppSpan> = {}): AppSpan => ({
  id,
  session_id: "",
  trace_id: "trace",
  span_id: `span-${id}`,
  parent_span_id: "",
  start_time: "2026-11-30T10:00:00.000Z",
  end_time: "2026-11-30T10:00:01.000Z",
  duration_ns: 1_000_000_000,
  duration_ms: 1000,
  name: "chat",
  span_class: "llm",
  operation_name: "chat",
  kind: "client",
  status_code: "OK",
  error_type: "",
  error_message: "",
  model: "fake",
  tool_name: "",
  input_tokens: 10,
  output_tokens: 5,
  cached_input_tokens: null,
  cached_write_tokens: null,
  cost_usd: null,
  ingested_at: "2026-11-30T10:00:02.000Z",
  grant_id: "",
  api_key_id: "",
  user_id: "",
  resource_namespace: "",
  resource_name: "",
  resource_uid: "",
  resource_kind: "inference",
  target_id: "",
  reasoning_tokens: null,
  ...overrides,
})
const operation = (
  spanOverrides: AppSpan,
  payload: Partial<AppOperationResponse["payload"]>,
  tool_error = "null"
): AppOperationResponse => ({
  span: spanOverrides,
  payload: {
    input_messages: "null",
    output_messages: "null",
    tool_arguments: "null",
    tool_result: "null",
    ...payload,
  },
  tool_error,
})
const created = Date.parse("2026-11-30T10:00:00.000Z")

test("a model request shows the newest prompt, its client context and the reply", () => {
  const steps = readTraceRecording([
    operation(span(1), {
      input_messages: JSON.stringify([
        { role: "user", content: "Earlier question" },
        { role: "assistant", content: "Earlier answer" },
        {
          role: "user",
          content: [
            { type: "text", text: "<system-reminder>Be brief</system-reminder>" },
            { type: "text", text: "What changed?" },
          ],
        },
      ]),
      output_messages: JSON.stringify([{ role: "assistant", content: "Nothing yet." }]),
    }),
  ])
  assert.deepEqual(
    steps.map((step) => [step.kind, step.rows]),
    [
      [
        "prompt",
        [
          {
            type: "user",
            key: "prompt:1",
            messageID: "span-1",
            createdAt: created,
            text: "What changed?",
            context: ["<system-reminder>Be brief</system-reminder>"],
            attachments: [],
            isWaiting: false,
          },
        ],
      ],
      [
        "response",
        [
          {
            type: "assistant",
            key: "response:1",
            createdAt: created,
            isStreaming: false,
            entries: [{ type: "text", key: "response:1", content: "Nothing yet." }],
          },
        ],
      ],
    ]
  )
})

test("a failed model request reports its error after any partial reply", () => {
  const [step] = readTraceRecording([
    operation(
      span(2, { status_code: "ERROR", error_type: "rate_limit", error_message: "Slow down" }),
      { output_messages: "null" }
    ),
  ])
  assert.deepEqual(
    step?.rows.map((row) => (row.type === "assistant-error" ? [row.label, row.body] : row.type)),
    ["assistant", ["Model request failed", "Slow down"]]
  )
})

test("a tool call is one tool row with its input, result and guardrail verdict", () => {
  const steps = readTraceRecording([
    operation(span(3, { span_class: "tool", tool_name: "search", operation_name: "allow_tool" }), {
      tool_arguments: '{"query":"agents","limit":12345678901234567890}',
      tool_result: JSON.stringify([{ type: "text", text: "3 results" }]),
    }),
    operation(
      span(4, { span_class: "tool", tool_name: "delete", status_code: "ERROR" }),
      { tool_arguments: JSON.stringify("everything") },
      JSON.stringify("Refused")
    ),
  ])
  assert.deepEqual(
    steps.flatMap((step) =>
      step.rows.flatMap((row) =>
        row.type === "assistant"
          ? row.entries.flatMap((entry) => (entry.type === "work" ? entry.parts : []))
          : []
      )
    ),
    [
      {
        type: "tool",
        key: "tool:3",
        name: "search",
        label: 'search {"query":"agents","limit":12345678901234567890}',
        status: "completed",
        input: '{"query":"agents","limit":12345678901234567890}',
        output: "3 results",
        verdict: "allowed",
      },
      {
        type: "tool",
        key: "tool:4",
        name: "delete",
        label: "delete everything",
        status: "error",
        input: "everything",
        output: "Refused",
      },
    ]
  )
})
