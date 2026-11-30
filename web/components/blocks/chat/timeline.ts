import type {
  SessionMessageAssistant,
  SessionMessageAssistantReasoning,
  SessionMessageAssistantTool,
  SessionMessageInfo,
  SessionMessageSynthetic,
  SessionMessageUser,
  SessionStructuredError,
  ToolFileContent,
} from "@opencode/client"
import type { ChatBackground } from "@/lib/gateway/client"
import { zChatAttachment } from "@/lib/gateway/client/zod.gen"
import type { ChatAttachment } from "@/components/blocks/chat/attachments"
import { describeMessageError } from "@/components/blocks/chat/errors"
import { z } from "zod"

const inputIDSchema = z.uuid()
const attachmentsSchema = z.array(zChatAttachment)

const messageActorSchema = z
  .object({
    version: z.literal(1),
    type: z.enum(["user", "api_key", "system"]),
    id: z.string().min(1),
    name: z.string().min(1),
  })
  .strict()

// Tool input and metadata are open JSON. Read only the native question and
// todo contracts; never turn raw output into transcript markup.
const questionResultSchema = z.object({
  input: z.object({ questions: z.array(z.object({ question: z.string() })) }),
  metadata: z.object({ answers: z.array(z.array(z.string())) }).optional(),
})
const todoSchema = z.object({
  content: z.string(),
  status: z.enum(["pending", "in_progress", "completed", "cancelled"]),
})
const todosSchema = z.object({ todos: z.array(todoSchema) })

export type Todo = z.infer<typeof todoSchema>
type MessageActor = z.infer<typeof messageActorSchema>
type Turn = {
  root?: SessionMessageUser | SessionMessageSynthetic
  items: SessionMessageInfo[]
}

// Content items carry no ids; a key from the message position stays stable
// while the message streams.
export type WorkPart = (SessionMessageAssistantReasoning | SessionMessageAssistantTool) & {
  key: string
}

type MessageEntry =
  | { content: string; key: string; type: "text" }
  | { parts: WorkPart[]; key: string; type: "work" }
  | { files: ToolFileContent[]; key: string; type: "attachments" }
  | {
      key: string
      type: "question"
      questions: { question: string }[]
      answers: string[][]
      dismissed: boolean
    }

export type TimelineRow =
  | {
      actor?: MessageActor
      attachments: ChatAttachment[]
      createdAt: number
      key: string
      messageID: string
      isWaiting: boolean
      text: string
      type: "user"
    }
  | {
      createdAt: number
      entries: MessageEntry[]
      isStreaming: boolean
      key: string
      type: "assistant"
    }
  | { key: string; type: "checkpoint"; variant: "compaction" | "interrupted" }
  | {
      body: string
      key: string
      label: string
      revertMessageID?: string
      type: "assistant-error"
      partialOutput: boolean
    }
  | { error: string; key: string; type: "failed-delivery" }

const hiddenTools = new Set(["report_progress", "question"])
const failedTool = (part?: WorkPart) => part?.type === "tool" && part.state.status === "error"

// The gateway renders attachments as prompt blocks ahead of the typed text.
// Metadata lists them, so the blocks never reach the transcript.
export function userMessageContent(message: SessionMessageUser) {
  const attachments = attachmentsSchema.safeParse(message.metadata?.["agentz.dev/attachments"])
  if (!attachments.success) return { attachments: [], text: message.text }
  return {
    attachments: attachments.data,
    text: message.text.replace(/^(?:<attached_file>[\s\S]*?<\/attached_file>\s*)+/, ""),
  }
}

function renderContent(
  assistant: SessionMessageAssistant,
  textByPart: Record<string, string>,
  showWork: boolean
): MessageEntry[] {
  const entries: MessageEntry[] = []
  assistant.content.forEach((item, index) => {
    const key = `${assistant.id}:${index}`
    if (item.type === "text") {
      const content = textByPart[key] ?? item.text
      if (!content.trim()) return
      const previous = entries.at(-1)
      if (previous?.type === "text") previous.content += content
      else entries.push({ content, key, type: "text" })
      return
    }
    const part = { ...item, key }
    if (
      showWork &&
      ((part.type === "reasoning" && part.text.trim()) ||
        (part.type === "tool" && !hiddenTools.has(part.name)))
    ) {
      const previous = entries.at(-1)
      if (previous?.type === "work" && !failedTool(part) && !failedTool(previous.parts.at(-1)))
        previous.parts.push(part)
      else entries.push({ type: "work", key, parts: [part] })
    }
    if (part.type !== "tool") return
    if (part.name === "question") {
      const dismissed =
        part.state.status === "error" &&
        part.state.error.message === "The user dismissed this question"
      if (part.state.status !== "completed" && !dismissed) return
      const result = questionResultSchema.safeParse(part.state)
      if (result.success && (dismissed || result.data.metadata))
        entries.push({
          type: "question",
          key,
          questions: result.data.input.questions,
          answers: result.data.metadata?.answers ?? [],
          dismissed,
        })
      return
    }
    if (part.state.status !== "completed") return
    // Keep automatic browser captures in the agent's tool context.
    const files = part.state.content.filter(
      (content): content is ToolFileContent =>
        content.type === "file" &&
        !(part.name.startsWith("preview_") && content.name === "browser.png")
    )
    if (files.length) entries.push({ key: `attachments:${key}`, files, type: "attachments" })
  })
  return entries
}

type ProjectInput = {
  showWork?: boolean
  background?: ChatBackground[]
  classifyBackground?: boolean
  isBusy: boolean
  messages: SessionMessageInfo[]
  // Inbox items admitted but not yet delivered into the running turn.
  pending?: string[]
  // Messages at or after this id are rolled back: hidden from the transcript
  // and shown in the revert dock instead.
  revertMessageID?: string
  textByPart?: Record<string, string>
}

type RevertedMessage = { id: string; text: string }

// A turn starts at each prompt, including AgentZ deliveries. An idle marker
// ends it, so work woken by background results renders as its own response.
function groupTurns(messages: SessionMessageInfo[]) {
  const turns: Turn[] = []
  let turn: Turn | undefined
  for (const message of messages) {
    if (
      message.type === "user" ||
      (message.type === "synthetic" && message.metadata?.["agentz.dev/input-id"] !== undefined)
    ) {
      turn = { root: message, items: [] }
      turns.push(turn)
      continue
    }
    if (message.type !== "assistant" && message.type !== "compaction" && message.type !== "idle")
      continue
    if (!turn) {
      if (message.type === "idle") continue
      turn = { items: [] }
      turns.push(turn)
    }
    turn.items.push(message)
    if (message.type === "idle") turn = undefined
  }
  return turns
}

const turnID = (turn: Turn) => turn.root?.id ?? turn.items[0]?.id ?? ""
const running = (message: SessionMessageInfo) =>
  message.type === "assistant" && !message.time.completed && !message.error

type Activity = { text?: string; thinking: boolean; responding: boolean }

export function projectTimeline(input: ProjectInput): {
  activity?: Activity
  guardrailMessageID?: string
  reverted: RevertedMessage[]
  rows: TimelineRow[]
  todos: Todo[]
} {
  const out: TimelineRow[] = []
  const textByPart = input.textByPart ?? {}
  const pending = new Set(input.pending)
  const backgroundByMessage = new Map(input.background?.map((item) => [item.message_id, item]))

  // Revert boundaries split by position: queued prompts keep their admission
  // ids, which can precede responses delivered before them.
  const revertID = input.revertMessageID
  let boundary = revertID ? input.messages.findIndex((message) => message.id === revertID) : -1
  if (revertID && boundary < 0)
    boundary = input.messages.findIndex((message) => message.id >= revertID)
  const visible = groupTurns(boundary < 0 ? input.messages : input.messages.slice(0, boundary))
  const reverted: RevertedMessage[] =
    boundary < 0
      ? []
      : input.messages
          .slice(boundary)
          .flatMap((message) =>
            message.type === "user"
              ? [{ id: message.id, text: userMessageContent(message).text }]
              : []
          )

  // Steering persists a new prompt before the current model step ends. Keep
  // that step active until its own completion arrives.
  const runningIndex = visible.findLastIndex((turn) => turn.items.some(running))
  const activeIndex = input.isBusy ? (runningIndex < 0 ? visible.length - 1 : runningIndex) : -1
  const activeTurn = visible[activeIndex]
  const activity: Activity | undefined = activeTurn && { thinking: false, responding: false }
  let todos: Todo[] = []
  if (activeTurn && activity) {
    for (const message of activeTurn.items) {
      if (message.type !== "assistant") continue
      message.content.forEach((part, index) => {
        if (part.type === "reasoning") {
          activity.thinking = true
          activity.responding = false
          return
        }
        if (part.type === "text") {
          if ((textByPart[`${message.id}:${index}`] ?? part.text).trim()) activity.responding = true
          return
        }
        activity.responding = false
        activity.thinking = false
        if (part.name === "todowrite") {
          const result = todosSchema.safeParse(part.state.input)
          if (result.success) todos = result.data.todos
        }
        if (part.name !== "report_progress" || part.state.status === "streaming") return
        const title = z.string().safeParse(part.state.metadata?.title)
        if (title.success && title.data) activity.text = title.data
      })
    }
  }

  let guardrailMessageID: string | undefined
  visible.forEach((turn, index) => {
    const root = turn.root
    const background = root && backgroundByMessage.get(root.id)
    if (background) {
      if (
        !background.completed ||
        background.outcome === "quiet" ||
        background.outcome === "canceled"
      )
        return
      if (background.outcome === "failed") {
        if (background.error)
          out.push({
            type: "failed-delivery",
            key: `background-error:${root.id}`,
            error: background.error,
          })
        return
      }
    }
    // Wait for the server's classification before showing a delivery.
    // Client metadata never supplies trusted origin or completion status.
    if (root?.type === "synthetic" && !background && input.classifyBackground) return

    if (root?.type === "user") {
      const { attachments, text } = userMessageContent(root)
      const actor = messageActorSchema.safeParse(root.metadata?.["agentz.dev/actor"])
      const inputID = inputIDSchema.safeParse(root.metadata?.["agentz.dev/input-id"])
      if (text || attachments.length)
        out.push({
          actor: actor.success ? actor.data : undefined,
          attachments,
          createdAt: root.time.created,
          // Gateway delivery preserves the submission ID through the event echo.
          key: inputID.success ? `input:${inputID.data}` : `user:${root.id}`,
          messageID: root.id,
          isWaiting: pending.has(root.id),
          text,
          type: "user",
        })
    }

    const isActive = index === activeIndex
    const turnKey = `assistant:${turnID(turn)}`
    let entries: MessageEntry[] = []
    let createdAt = 0
    let segment = 0
    let error: SessionStructuredError | undefined
    let retrying = false
    let completed = false
    const flush = () => {
      if (entries.length === 0) return
      out.push({
        createdAt,
        entries,
        isStreaming: false,
        key: segment === 0 ? turnKey : `${turnKey}:${segment}`,
        type: "assistant",
      })
      entries = []
      segment += 1
    }
    for (const message of turn.items) {
      if (message.type === "compaction") {
        flush()
        if (message.status === "failed") error ??= message.error
        else
          out.push({
            key: `checkpoint:compaction:${message.id}`,
            type: "checkpoint",
            variant: "compaction",
          })
        continue
      }
      if (message.type === "idle") {
        if (message.outcome === "interrupted") {
          flush()
          out.push({
            key: `checkpoint:interrupted:${message.id}`,
            type: "checkpoint",
            variant: "interrupted",
          })
        }
        error ??= message.error
        continue
      }
      if (message.type !== "assistant") continue
      if (entries.length === 0) createdAt = message.time.created
      const next = renderContent(message, textByPart, input.showWork ?? false)
      const previous = entries.at(-1)
      const first = next[0]
      if (
        previous?.type === "work" &&
        first?.type === "work" &&
        !failedTool(previous.parts.at(-1)) &&
        !failedTool(first.parts[0])
      ) {
        previous.parts.push(...first.parts)
        next.shift()
      }
      entries.push(...next)
      if (message.error?.type !== "aborted") error ??= message.error
      retrying = !!message.retry
      completed ||= !!message.time.completed && !message.error
    }
    const lastSegment = entries.length > 0
    flush()
    const response = out.at(-1)
    if (lastSegment && response?.type === "assistant")
      response.isStreaming = isActive && !error && !retrying

    const described = error && describeMessageError(error)
    const revertMessageID = described?.guardrail ? (guardrailMessageID ?? root?.id) : undefined
    if (described) {
      out.push({
        body: described.body,
        key: `assistant-error:${turn.items.at(-1)?.id ?? turnID(turn)}`,
        label: described.label,
        revertMessageID,
        type: "assistant-error",
        partialOutput:
          lastSegment &&
          response?.type === "assistant" &&
          response.entries.some((entry) => entry.type === "text"),
      })
    }
    // Later requests include the rejected prompt. Reverting only the newest
    // failure would leave the original blocked message in the conversation.
    if (revertMessageID) guardrailMessageID = revertMessageID
    // A successful request can follow a policy change. Its old rejection must
    // not become the recovery target for an unrelated future failure.
    else if (completed) guardrailMessageID = undefined
  })

  for (const background of input.background ?? []) {
    if (background.outcome !== "failed" || !background.error) continue
    if (input.messages.some((message) => message.id === background.message_id)) continue
    out.push({
      type: "failed-delivery",
      key: `background-error:${background.message_id}`,
      error: background.error,
    })
  }

  return { activity, guardrailMessageID, reverted, rows: out, todos }
}
