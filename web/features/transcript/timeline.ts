import type {
  ChatAttachment,
  ChatBackground,
  ChatBackgroundWorkflowRun,
  SessionMessageAssistant,
  SessionMessageAssistantTool,
  SessionMessageIdle,
  MessageActor,
  SessionMessageInfo,
  SessionMessageSynthetic,
  SessionMessageUser,
  SessionStructuredError,
  StepStatus,
  ToolFileContent,
} from "@/lib/gateway/client"
import { zStepScopeKind, zSubmittedStep } from "@/lib/gateway/client/zod.gen"
import { describeMessageError } from "@/lib/opencode/errors"
import { agentzMetadata } from "@/lib/opencode/metadata"
import { z } from "zod"

// Tool input and metadata are open JSON. Read only the native question
// contract. Never turn raw output into transcript markup.
const questionResultSchema = z.object({
  input: z.object({ questions: z.array(z.object({ question: z.string() })) }),
  metadata: z.object({ answers: z.array(z.array(z.string())) }).optional(),
})
// run_steps names its steps in its input and reports where it submitted them,
// and which attempts it started or reused, as soon as the gateway answers.
const stepCallInput = z.object({ steps: z.array(z.object({ name: z.string() })) })
const stepCallMetadata = z.object({
  scope: zStepScopeKind,
  scopeId: z.string().min(1),
  steps: z.array(zSubmittedStep).optional(),
})

type Turn = {
  root?: SessionMessageUser | SessionMessageSynthetic
  items: SessionMessageInfo[]
}

export type ToolAction = "command" | "read" | "edit" | "search" | "delegate"
const changing = { running: "Changing", completed: "Changed", error: "Could not change" }
const searching = { running: "Searching", completed: "Searched", error: "Could not search" }

// Native tools own these input fields: field names a call's target, body its
// main input. A call's label reads its state, and the renderer picks icons by action.
export const toolKinds: Record<
  string,
  {
    action: ToolAction
    verb: Record<ToolCall["status"], string>
    noun: string
    field?: string
    body?: string
  }
> = {
  shell: {
    action: "command",
    verb: { running: "Running", completed: "Ran", error: "Could not run" },
    noun: "command",
    field: "command",
    body: "command",
  },
  read: {
    action: "read",
    verb: { running: "Reading", completed: "Read", error: "Could not read" },
    noun: "file",
    field: "path",
  },
  edit: { action: "edit", verb: changing, noun: "file", field: "path" },
  write: { action: "edit", verb: changing, noun: "file", field: "path" },
  patch: { action: "edit", verb: changing, noun: "patch" },
  grep: { action: "search", verb: searching, noun: "pattern", field: "pattern" },
  glob: { action: "search", verb: searching, noun: "pattern", field: "pattern" },
  websearch: { action: "search", verb: searching, noun: "query", field: "query" },
  webfetch: {
    action: "search",
    verb: { running: "Fetching", completed: "Fetched", error: "Could not fetch" },
    noun: "page",
    field: "url",
  },
  subagent: {
    action: "delegate",
    verb: { running: "Delegating", completed: "Delegated", error: "Could not delegate" },
    noun: "task",
    field: "description",
    body: "prompt",
  },
}

export type ToolCall = {
  type: "tool"
  key: string
  name: string
  label: string
  status: "running" | "completed" | "error"
  input: string
  output?: string
  diff?: string
  verdict?: "allowed" | "blocked"
  // The child session a sub-agent call runs in.
  session?: string
  // The steps a run_steps call submits.
  steps?: StepCall
}

export type StepCall = { names: string[] } & Partial<z.infer<typeof stepCallMetadata>>

// Content items carry no ids. A key from the message position stays stable
// while the message streams.
export type WorkPart = { type: "reasoning"; key: string; text: string; done: boolean } | ToolCall

// One card follows all browsing in a response.
export type BrowserEntry = {
  type: "browser"
  key: string
  // What the latest call does, and what the agent says it is working on.
  step: string
  progress?: string
  running: boolean
  live: boolean
  outcome: "completed" | "partial" | "failed" | "stopped"
  sites: string[]
  tabId?: string
  parts: WorkPart[]
}

type MessageEntry =
  | BrowserEntry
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
      // Text the client sent with the prompt that the person did not write.
      context?: string[]
      type: "user"
    }
  | {
      createdAt: number
      entries: MessageEntry[]
      isStreaming: boolean
      key: string
      // The workflow run this response reports.
      run?: ChatBackgroundWorkflowRun
      type: "assistant"
    }
  | { key: string; messageID: string; type: "checkpoint"; variant: "compaction" | "interrupted" }
  | {
      body: string
      detail?: string
      key: string
      label: string
      revertMessageID?: string
      type: "assistant-error"
      partialOutput: boolean
    }
  | {
      error: string
      key: string
      run?: ChatBackgroundWorkflowRun
      // The attempts a failed step-result continuation carried.
      steps?: string[]
      type: "failed-delivery"
    }
  | { key: string; messageID: string; steps: string[]; type: "step-results" }
  | { key: string; label: string; messageID: string; text: string; type: "synthetic" }

const hiddenTools = new Set(["report_progress", "question"])
// Failures, sub-agents and submitted steps read as rows of their own, never folded into a group.
const standsAlone = (part?: WorkPart) =>
  part?.type === "tool" &&
  (part.status === "error" || part.session !== undefined || part.steps !== undefined)
// The input a person reads instead of the call's JSON.
const toolText = z.string()
const fileDiffs = z.array(z.object({ patch: z.string() }))

// Live updates replace only the parts that changed, so unchanged calls are
// not serialized again on every streamed event.
const toolCalls = new WeakMap<SessionMessageAssistantTool, ToolCall>()

function toolCall(tool: SessionMessageAssistantTool, key: string): ToolCall {
  let call = toolCalls.get(tool)
  if (!call) toolCalls.set(tool, (call = describeTool(tool, key)))
  return call
}

function describeTool({ name, state }: SessionMessageAssistantTool, key: string): ToolCall {
  const humanized = name.replaceAll("_", " ")
  const call: ToolCall = {
    type: "tool",
    key,
    name,
    label: humanized.charAt(0).toUpperCase() + humanized.slice(1),
    status: "running",
    input: "",
  }
  if (state.status === "streaming") return { ...call, input: state.input }
  const kind = toolKinds[name]
  const target = kind?.field ? toolText.safeParse(state.input[kind.field]) : undefined
  const title = toolText.safeParse(state.metadata?.title)
  const body = kind?.body ? toolText.safeParse(state.input[kind.body]) : undefined
  const session = name === "subagent" ? toolText.safeParse(state.metadata?.sessionID) : undefined
  if (target?.success && kind) call.label = `${kind.verb[state.status]} ${target.data}`
  else if (title.success && title.data.trim()) call.label = title.data.trim()
  call.status = state.status
  call.input = body?.success ? body.data : JSON.stringify(state.input, null, 2)
  if (session?.success) call.session = session.data
  if (name === "run_steps") {
    const input = stepCallInput.safeParse(state.input)
    const metadata = stepCallMetadata.safeParse(state.metadata)
    call.steps = {
      names: input.success ? input.data.steps.map((step) => step.name) : [],
      ...(metadata.success && metadata.data),
    }
  }
  if (state.status === "error") call.output = state.error.message
  if (state.status === "completed") {
    const output = state.content.flatMap((item) => (item.type === "text" ? [item.text] : []))
    if (output.length) call.output = output.join("\n")
  }
  const diff =
    name === "edit" || name === "patch" ? fileDiffs.safeParse(state.metadata?.files) : undefined
  if (diff?.success && diff.data.length) call.diff = diff.data.map((file) => file.patch).join("\n")
  return call
}

// The gateway renders attachments as prompt blocks ahead of the typed text.
// Metadata lists them, so the blocks never reach the transcript.
export function userMessageContent(message: SessionMessageUser) {
  const attachments = agentzMetadata.parse(message.metadata)["agentz.dev/attachments"]
  if (!attachments) return { attachments: [], text: message.text }
  return {
    attachments,
    text: message.text.replace(/^(?:<attached_file>[\s\S]*?<\/attached_file>\s*)+/, ""),
  }
}

function renderContent(
  assistant: SessionMessageAssistant,
  showWork: boolean,
  browsing: boolean
): MessageEntry[] {
  const entries: MessageEntry[] = []
  assistant.content.forEach((item, index) => {
    const key = `${assistant.id}:${index}`
    if (item.type === "text") {
      if (!item.text.trim()) return
      const previous = entries.at(-1)
      if (previous?.type === "text") previous.content += item.text
      else entries.push({ content: item.text, key, type: "text" })
      return
    }
    const inCard = browsing && item.type === "tool" && isBrowserTool(item.name)
    const shown = item.type === "tool" ? !hiddenTools.has(item.name) : item.text.trim()
    if (showWork && shown && !inCard) {
      const part: WorkPart =
        item.type === "tool"
          ? toolCall(item, key)
          : { type: "reasoning", key, text: item.text, done: !!item.time?.completed }
      const previous = entries.at(-1)
      if (previous?.type === "work" && !standsAlone(part) && !standsAlone(previous.parts.at(-1)))
        previous.parts.push(part)
      else entries.push({ type: "work", key, parts: [part] })
    }
    if (item.type !== "tool") return
    if (item.name === "question") {
      const dismissed =
        item.state.status === "error" &&
        item.state.error.message === "The user dismissed this question"
      if (item.state.status !== "completed" && !dismissed) return
      const result = questionResultSchema.safeParse(item.state)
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
    if (item.state.status !== "completed") return
    // Keep automatic browser captures in the agent's tool context.
    const files = item.state.content.filter(
      (content): content is ToolFileContent =>
        content.type === "file" &&
        !(item.name.startsWith("preview_") && content.name === "browser.png")
    )
    if (files.length) entries.push({ key: `attachments:${key}`, files, type: "attachments" })
  })
  return entries
}

export const signInStep = "Signing in"

type BrowserLabels = [active: string, done: string]
const browserSteps: Record<string, BrowserLabels | Record<string, BrowserLabels>> = {
  preview_open: ["Opening page", "Opened page"],
  preview_snapshot: ["Reading page", "Read page"],
  preview_screenshot: ["Looking at page", "Looked at page"],
  preview_wait_for: ["Waiting for page", "Waited for page"],
  preview_dialog: ["Answering dialog", "Answered dialog"],
  preview_login: [signInStep, "Signed in"],
  preview_close: ["Closing page", "Closed page"],
  preview_status: ["Checking browser", "Checked browser"],
  preview_recording_start: ["Starting recording", "Started recording"],
  preview_recording_stop: ["Saving recording", "Saved recording"],
  preview_click: ["Clicking", "Clicked"],
  preview_type: ["Typing", "Typed"],
  preview_scroll: ["Scrolling", "Scrolled"],
  preview_steps: ["Running steps", "Ran steps"],
  preview_navigate: {
    back: ["Going back", "Went back"],
    forward: ["Going forward", "Went forward"],
    reload: ["Reloading page", "Reloaded page"],
  },
  preview_act: {
    hover: ["Pointing", "Pointed"],
    select: ["Choosing an option", "Chose an option"],
    check: ["Ticking a box", "Ticked a box"],
    uncheck: ["Clearing a box", "Cleared a box"],
    drag: ["Dragging", "Dragged"],
    upload: ["Uploading files", "Uploaded files"],
    press: ["Pressing a key", "Pressed a key"],
  },
}

export const isBrowserTool = (name: string) => Object.hasOwn(browserSteps, name)

function browserStep({ name, state }: SessionMessageAssistantTool) {
  let labels = browserSteps[name]
  if (labels && !Array.isArray(labels) && state.status !== "streaming") {
    const action = name === "preview_navigate" ? state.input.to : state.input.action
    if (typeof action === "string" && Object.hasOwn(labels, action)) labels = labels[action]
  }
  const [active, done] = Array.isArray(labels) ? labels : ["Working on page", "Worked on page"]
  switch (state.status) {
    case "completed":
      return done
    case "error":
      return `Failed while ${active.charAt(0).toLowerCase()}${active.slice(1)}`
    default:
      return active
  }
}

function trackBrowser(
  { id, content }: SessionMessageAssistant,
  previous: BrowserEntry | undefined,
  showWork: boolean
): BrowserEntry | undefined {
  const calls = content.flatMap((item, index) =>
    item.type === "tool" && isBrowserTool(item.name) ? [{ item, key: `${id}:${index}` }] : []
  )
  if (!calls.length) return previous
  const entry: BrowserEntry = previous ?? {
    type: "browser",
    key: `browser:${id}`,
    step: "Browsing",
    running: false,
    live: true,
    outcome: "completed",
    sites: [],
    parts: [],
  }
  let reached = previous !== undefined && previous.outcome !== "failed"
  for (const { item, key } of calls) {
    const { name, state } = item
    const step = browserStep(item)
    if (showWork) entry.parts.push({ ...toolCall(item, key), label: step })
    entry.running = state.status === "streaming" || state.status === "running"
    if (name === "preview_status") continue
    entry.step = step
    entry.live = name !== "preview_close"
    entry.outcome = "completed"
    if (state.status === "streaming") continue
    const target = toolText.safeParse(state.metadata?.tabId)
    if (target.success) entry.tabId = target.data
    if (state.status === "error") entry.outcome = reached ? "partial" : "failed"
    if (state.status !== "completed") continue
    reached = true
    if (state.metadata?.stopped) entry.outcome = "partial"
    const site = toolText.safeParse(state.metadata?.site).data
    if (site) entry.sites = [...new Set([...entry.sites, site.replace(/^www\./, "")])]
  }
  return entry
}

type ProjectInput = {
  showWork?: boolean
  // The chat shows browsing as one card. Elsewhere its calls stay in the work log.
  groupBrowser?: boolean
  // Inspectors show what the model received outside the conversation, such
  // as sub-agent results.
  showSynthetic?: boolean
  background?: ChatBackground[]
  classifyBackground?: boolean
  isBusy: boolean
  messages: SessionMessageInfo[]
  // Inbox items admitted but not yet delivered into the running turn.
  pending?: string[]
  // Messages at or after this id are rolled back. They are hidden from the
  // transcript and shown in the revert dock instead.
  revertMessageID?: string
}

type RevertedMessage = { id: string; text: string }

// A turn starts at each prompt, including AgentZ deliveries. An idle marker
// ends it, so work woken by background results renders as its own response.
function groupTurns(messages: SessionMessageInfo[], showSynthetic: boolean) {
  const turns: Turn[] = []
  let turn: Turn | undefined
  for (const message of messages) {
    if (
      message.type === "user" ||
      (message.type === "synthetic" &&
        agentzMetadata.parse(message.metadata)["agentz.dev/input-id"] !== undefined)
    ) {
      turn = { root: message, items: [] }
      turns.push(turn)
      continue
    }
    if (
      message.type !== "assistant" &&
      message.type !== "compaction" &&
      message.type !== "idle" &&
      !(showSynthetic && message.type === "synthetic")
    )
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

const failedDelivery = (
  { message_id, error, workflow_run, step_result }: ChatBackground,
  steps: string[] = []
): TimelineRow => ({
  type: "failed-delivery",
  key: `background-error:${message_id}`,
  error,
  ...(workflow_run && { run: workflow_run }),
  ...(step_result && { steps }),
})

const turnID = (turn: Turn) => turn.root?.id ?? turn.items[0]?.id ?? ""
const running = (message: SessionMessageInfo) =>
  message.type === "assistant" && !message.time.completed && !message.error

export type Activity = {
  text?: string
  phase: "thinking" | "responding" | "working"
  eventId?: string
  workShown?: boolean
  browser?: BrowserEntry
  // A sub-agent's calls stay in its own session. Only tabs opened since it
  // started can belong to it.
  delegated?: { task: string; since: number }
}

export function projectTimeline(input: ProjectInput): {
  activity?: Activity
  guardrailMessageID?: string
  reverted: RevertedMessage[]
  rows: TimelineRow[]
} {
  const out: TimelineRow[] = []
  const pending = new Set(input.pending)
  const backgroundByMessage = new Map(input.background?.map((item) => [item.message_id, item]))

  // Revert boundaries split by position: queued prompts keep their admission
  // ids, which can precede responses delivered before them.
  const revertID = input.revertMessageID
  let boundary = revertID ? input.messages.findIndex((message) => message.id === revertID) : -1
  if (revertID && boundary < 0)
    boundary = input.messages.findIndex((message) => message.id >= revertID)
  const visible = groupTurns(
    boundary < 0 ? input.messages : input.messages.slice(0, boundary),
    input.showSynthetic ?? false
  )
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
  let activeIndex = -1
  if (input.isBusy) activeIndex = runningIndex < 0 ? visible.length - 1 : runningIndex
  const activeTurn = visible[activeIndex]
  const activity: Activity | undefined = activeTurn && { phase: "working" }
  for (const message of activeTurn?.items ?? []) {
    if (message.type !== "assistant" || !activity) continue
    const active = running(message)
    for (const [index, part] of message.content.entries()) {
      if (part.type === "reasoning") {
        if (!active) continue
        activity.phase = "thinking"
        activity.eventId = `${message.id}:${index}`
        continue
      }
      if (part.type === "text") {
        // Step completion can arrive before execution goes idle. Never put
        // the working indicator back under an already visible final reply.
        if (!active && (message !== activeTurn?.items.at(-1) || part !== message.content.at(-1)))
          continue
        if (!part.text.trim()) continue
        activity.phase = "responding"
        activity.eventId = `${message.id}:${index}`
        continue
      }
      if (active) {
        activity.phase = "working"
        activity.eventId = part.id
      }
      if (part.state.status === "streaming") continue
      if (part.name === "subagent") {
        const task = toolText.safeParse(part.state.input.description)
        activity.delegated = {
          task: task.success ? task.data : "Browsing",
          since: activity.delegated?.since ?? message.time.created,
        }
      }
      if (part.name !== "report_progress") continue
      const title = toolText.safeParse(part.state.metadata?.title)
      if (title.success && title.data) activity.text = title.data
    }
  }

  let guardrailMessageID: string | undefined
  visible.forEach((turn, index) => {
    const root = turn.root
    const background = root && backgroundByMessage.get(root.id)
    // Step results resume the conversation live, so their turn shows while it
    // streams. Whatever any delivery's turn did stays visible when it fails.
    if (
      background &&
      !background.step_result &&
      (!background.completed || background.outcome === "quiet" || background.outcome === "canceled")
    )
      return
    // Wait for the server's classification before showing a delivery.
    // Client metadata never supplies trusted origin or completion status.
    if (root?.type === "synthetic" && !background && input.classifyBackground) return

    const delivered =
      root && background?.step_result ? agentzMetadata.parse(root.metadata)["agentz.dev/steps"] : []
    if (root && delivered?.length)
      out.push({
        type: "step-results",
        key: `step-results:${root.id}`,
        messageID: root.id,
        steps: delivered,
      })

    if (root?.type === "user") {
      const { attachments, text } = userMessageContent(root)
      const {
        "agentz.dev/actor": actor,
        "agentz.dev/input-id": inputID,
        "agentz.dev/workflow-run": run,
      } = agentzMetadata.parse(root.metadata)
      if (run)
        out.push({
          type: "synthetic",
          key: `synthetic:${root.id}`,
          messageID: root.id,
          label: "Workflow run instructions",
          text,
        })
      else if (text || attachments.length)
        out.push({
          actor,
          attachments,
          createdAt: root.time.created,
          // Gateway delivery preserves the submission ID through the event echo.
          key: inputID ? `input:${inputID}` : `user:${root.id}`,
          messageID: root.id,
          isWaiting: runningIndex >= 0 && index > runningIndex && pending.has(root.id),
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
    let browser: BrowserEntry | undefined
    const flush = () => {
      if (browser) browser.live = false
      if (entries.length === 0) return
      out.push({
        createdAt,
        entries,
        isStreaming: false,
        key: segment === 0 ? turnKey : `${turnKey}:${segment}`,
        type: "assistant",
      })
      entries = []
      browser = undefined
      segment += 1
    }
    for (const message of turn.items) {
      if (message.type === "synthetic") {
        flush()
        out.push({
          type: "synthetic",
          key: `synthetic:${message.id}`,
          messageID: message.id,
          label: message.description ?? "Synthetic input",
          text: message.text,
        })
        continue
      }
      if (message.type === "compaction") {
        flush()
        if (message.status === "failed") error ??= message.error
        else
          out.push({
            key: `checkpoint:compaction:${message.id}`,
            messageID: message.id,
            type: "checkpoint",
            variant: "compaction",
          })
        continue
      }
      if (message.type === "idle") {
        if (message.outcome === "interrupted") {
          if (browser) browser.outcome = "stopped"
          flush()
          out.push({
            key: `checkpoint:interrupted:${message.id}`,
            messageID: message.id,
            type: "checkpoint",
            variant: "interrupted",
          })
        }
        error ??= message.error
        continue
      }
      if (message.type !== "assistant") continue
      if (entries.length === 0) createdAt = message.time.created
      const showWork = input.showWork ?? false
      // Checking the browser's state is not browsing, so it never starts a card.
      const browsing =
        input.groupBrowser === true &&
        (browser !== undefined ||
          message.content.some(
            (item) =>
              item.type === "tool" && isBrowserTool(item.name) && item.name !== "preview_status"
          ))
      const next = renderContent(message, showWork, browsing)
      const previous = entries.findLast((entry) => entry.type !== "browser")
      const first = next[0]
      if (
        previous?.type === "work" &&
        first?.type === "work" &&
        !standsAlone(previous.parts.at(-1)) &&
        !standsAlone(first.parts[0])
      ) {
        previous.parts.push(...first.parts)
        next.shift()
      }
      entries.push(...next)
      const tracked = browsing ? trackBrowser(message, browser, showWork) : undefined
      if (tracked && !browser) {
        entries.push(tracked)
        browser = tracked
      }
      if (message.error?.type !== "aborted") error ??= message.error
      retrying = !!message.retry
      completed ||= !!message.time.completed && !message.error
    }
    const lastSegment = entries.length > 0
    const card = browser
    const cardOpen = card?.live && isActive && !error
    flush()
    if (card && error) card.outcome = "failed"
    if (card && cardOpen && activity) {
      card.live = true
      card.progress = activity.text
      activity.browser = card
    }
    const response = out.at(-1)
    if (lastSegment && response?.type === "assistant") {
      response.isStreaming = isActive && !error && !retrying
      if (response.isStreaming && activity && activity.phase !== "responding") {
        const shown = response.entries.some((entry) => entry.type === "work")
        activity.workShown = shown || !!activity.browser
      }
      if (background?.workflow_run && background.outcome !== "failed")
        response.run = background.workflow_run
    }

    if (background?.outcome === "failed" && background.error)
      out.push(failedDelivery(background, delivered))

    const described = error && describeMessageError(error)
    const revertMessageID = described?.guardrail ? (guardrailMessageID ?? root?.id) : undefined
    if (described) {
      out.push({
        body: described.body,
        detail: described.detail,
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
    // A successful request can follow a policy change. Its old rejection must
    // not become the recovery target for an unrelated future failure.
    if (completed) guardrailMessageID = undefined
    // Later requests include the rejected prompt. Reverting only the newest
    // failure would leave the original blocked message in the conversation.
    if (revertMessageID) guardrailMessageID = revertMessageID
  })

  for (const background of input.background ?? []) {
    if (background.outcome !== "failed" || !background.error) continue
    if (input.messages.some((message) => message.id === background.message_id)) continue
    out.push(failedDelivery(background))
  }

  return { activity, guardrailMessageID, reverted, rows: out }
}

const idleStatuses = {
  succeeded: "Succeeded",
  failed: "Failed",
  interrupted: "Canceled",
} as const satisfies Record<SessionMessageIdle["outcome"], StepStatus>

// A sub-agent reads as a step. Its session's latest run decides the status.
export function subAgentState(messages: SessionMessageInfo[]): {
  status: StepStatus
  started?: number
  completed?: number
} {
  const first = messages[0]
  const last = messages.at(-1)
  if (!first) return { status: "Queued" }
  if (last?.type !== "idle") return { status: "Running", started: first.time.created }
  return {
    status: idleStatuses[last.outcome],
    started: first.time.created,
    completed: last.time.created,
  }
}
