import { z } from "zod"
import type { AppOperationResponse, AppSpan, Span, SpanRecording } from "@/lib/gateway/client"
import type { TimelineRow, ToolCall } from "@/components/blocks/transcript/timeline"

// Captured provider payloads can be truncated or contain non-JSON errors.
const capturedJSON = z.string().transform((raw, ctx): unknown => {
  try {
    return JSON.parse(raw)
  } catch {
    ctx.addIssue({ code: "custom", message: "Captured payload is not valid JSON" })
    return z.NEVER
  }
})

// These are the text-bearing fields of Messages, Chat Completions, and
// Responses requests. Provider extensions stay in the original span payload.
const textBlock = z.object({ type: z.string(), text: z.string().optional() })
const messageContent = z.union([
  z.string().transform((text) => [text]),
  z
    .array(textBlock)
    .transform((blocks) =>
      blocks.flatMap((block) =>
        ["text", "input_text", "output_text"].includes(block.type) && block.text ? [block.text] : []
      )
    ),
])
const message = z.union([
  z
    .object({
      role: z.string(),
      parts: z.array(z.object({ type: z.string(), content: z.string().optional() })),
    })
    .transform((message) => ({
      role: message.role,
      content: message.parts.flatMap((part) =>
        part.type === "text" && part.content ? [part.content] : []
      ),
    })),
  z.object({ role: z.string().optional(), content: messageContent.nullish() }),
])
const messages = z.array(message)
const request = capturedJSON.pipe(
  z.union([
    messages,
    z.object({ messages }).transform((input) => input.messages),
    z.object({ input: messages }).transform((input) => input.input),
    z
      .object({ input: z.string() })
      .transform((input) => [{ role: "user", content: [input.input] }]),
  ])
)
const response = capturedJSON.pipe(
  z.union([
    z.object({ completion: z.array(z.string()) }).transform((output) => output.completion),
    messages.transform((output) =>
      output.flatMap((message) => (message.role === "assistant" ? (message.content ?? []) : []))
    ),
  ])
)
const toolContent = z.union([
  z.string(),
  z
    .array(
      z.strictObject({ type: z.enum(["text", "input_text", "output_text"]), text: z.string() })
    )
    .min(1)
    .transform((blocks) => blocks.map((block) => block.text).join("\n\n")),
])

type RecordedContent = { format: "json" | "text"; text: string }

export type RecordedStep = {
  key: string
  kind: "prompt" | "response" | "tool"
  span: AppSpan | Span
  rows: TimelineRow[]
}

/**
 * readTraceRecording uses observed responses as new activity. Repeated request
 * history is context, never another execution or another assistant reply.
 */
export function readTraceRecording(
  operations: (AppOperationResponse | SpanRecording)[]
): RecordedStep[] {
  const steps: RecordedStep[] = []

  for (const operation of operations) {
    const { span, payload } = operation
    const createdAt = Date.parse(span.start_time)

    if (span.span_class === "tool") {
      const key = `tool:${span.id}`
      const result = readToolContent(payload.tool_result, "result")?.text
      const error = readToolContent(operation.tool_error, "error")?.text || span.error_message
      const failed = !!error || span.status_code === "ERROR"
      const name = span.tool_name || span.name
      const input = readToolContent(payload.tool_arguments, "arguments")?.text ?? ""
      const tool: ToolCall = {
        type: "tool",
        key,
        name,
        label: input ? `${name} ${input.slice(0, 300)}` : name,
        status: failed ? "error" : "completed",
        input,
      }
      const output = [result, error].filter(Boolean).join("\n\n")
      if (output) tool.output = output
      if (span.operation_name === "allow_tool") tool.verdict = "allowed"
      if (span.operation_name === "block_tool") tool.verdict = "blocked"
      steps.push({
        key,
        kind: "tool",
        span,
        rows: [
          {
            type: "assistant",
            key,
            createdAt,
            isStreaming: false,
            entries: [{ type: "work", key, parts: [tool] }],
          },
        ],
      })
      continue
    }

    if (span.span_class !== "llm" && span.operation_name !== "observe_context") continue
    if (payload.input_messages !== "null") {
      const input = request.safeParse(payload.input_messages)
      if (input.success) {
        const texts = input.data.findLast((message) => message.role === "user")?.content ?? []
        const context: string[] = []
        const visible: string[] = []
        for (const text of texts) {
          const wrapper =
            /^(?:<system-reminder>|<local-command-caveat>|<command-name>|<command-message>|<local-command-stdout>)/u.test(
              text.trimStart()
            )
          if (wrapper) {
            context.push(text)
            continue
          }
          visible.push(text)
        }
        const text = visible.join("\n\n").trim()
        const key = `prompt:${span.id}`
        if (text || context.length)
          steps.push({
            key,
            kind: "prompt",
            span,
            rows: [
              {
                type: "user",
                key,
                messageID: span.span_id,
                createdAt,
                text,
                context,
                attachments: [],
                isWaiting: false,
              },
            ],
          })
      }
    }

    if (span.operation_name === "observe_context") continue
    const output = response.safeParse(payload.output_messages)
    const text = output.success ? output.data.filter(Boolean).join("\n\n") : ""
    const failed = span.status_code === "ERROR"
    if (!text && !failed) continue
    const key = `response:${span.id}`
    const rows: TimelineRow[] = [
      {
        type: "assistant",
        key,
        createdAt,
        isStreaming: false,
        entries: text ? [{ type: "text", key, content: text }] : [],
      },
    ]
    if (failed)
      rows.push({
        type: "assistant-error",
        key: `${key}:error`,
        label: "Model request failed",
        body: span.error_message || span.error_type,
        partialOutput: false,
      })
    steps.push({ key, kind: "response", span, rows })
  }
  return steps
}

/** Read scalar and text-only tool results without dropping structured evidence. */
export function readToolContent(
  raw: string,
  kind: "arguments" | "result" | "error"
): RecordedContent | undefined {
  if (raw === "null") return undefined
  const value = capturedJSON.safeParse(raw)
  if (!value.success) return { format: "text", text: raw }
  const text = (kind === "result" ? toolContent : z.string()).safeParse(value.data)
  if (text.success) return { format: "text", text: text.data }
  // Keep the serialized bytes, including integers beyond JavaScript precision.
  return { format: "json", text: raw }
}
