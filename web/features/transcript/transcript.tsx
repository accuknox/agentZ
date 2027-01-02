"use client"

import { useEffect, useMemo, useRef, type ReactNode } from "react"
import Link from "next/link"
import { useParams } from "next/navigation"
import { useInfiniteQuery, useQuery } from "@tanstack/react-query"
import {
  ArrowRightIcon,
  BookmarkIcon,
  BotIcon,
  CheckIcon,
  ChevronRightIcon,
  CircleAlert,
  InboxIcon,
} from "lucide-react"
import {
  Attachment,
  AttachmentPreview,
  Attachments,
  getAttachmentMediaCategory,
} from "@/components/ai-elements/attachments"
import { ChatMessage, MessageResponse } from "@/components/ai-elements/message"
import { CopyButton } from "@/components/interior/copy-button"
import { RelativeDateTime } from "@/components/relative-date-time"
import { runStatus, Status, statuses } from "@/components/status"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { Separator } from "@/components/ui/separator"
import { BrowserCard } from "@/features/chat/browser-card"
import { sessionMessagesQueryOptions } from "@/features/chat/use-opencode-chat"
import { active, projectRun, type RunSelection } from "@/features/workflows/run-view"
import { useLiveRun } from "@/features/workflows/use-live-run"
import type { StepSource } from "@/features/workflows/runs/run-files"
import { useObjectURL } from "@/hooks/use-object-url"
import type {
  ChatAttachment,
  ChatBackgroundWorkflowRun,
  GetStepsResponse,
  SessionMessageInfo,
  Workflow,
  WorkflowRunDetail,
} from "@/lib/gateway/client"
import {
  getStepsOptions,
  getWorkflowRunDefinitionOptions,
  getWorkflowRunOptions,
  readAgentFileRawOptions,
} from "@/lib/gateway/client/@tanstack/react-query.gen"
import { elapsedSeconds, formatDurationSeconds } from "@/lib/format"
import { workflowRunPath } from "@/lib/workflow-routes"
import { cn } from "@/lib/utils"
import { ActivityEntry } from "./activity-entry"
import { StepResults, StepsCall } from "./steps"
import { projectTimeline, subAgentState, type TimelineRow, type ToolCall } from "./timeline"
import { isSelected, selectedClass, WorkGroup } from "./work"

// Files are readable only where the transcript belongs to a reachable agent.
type TranscriptAgent = {
  name: string
  workspaceId: string
  openFile: (path: string, name: string) => void
  // The root chat whose steps report back into this transcript.
  chat?: string
}

type RowProps = {
  // Namespaces remembered expansion state. Each embedded transcript needs its own.
  scope: string
  selected?: string
}

const streamMotion = { duration: 135, stagger: 12, maxBacklogMs: 65 }

export function Transcript({
  rows,
  actions,
  ...props
}: RowProps & { rows: TimelineRow[]; actions?: (row: TimelineRow) => ReactNode }) {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    ref.current?.querySelector("[data-selected]")?.scrollIntoView({ block: "start" })
  }, [props.selected])
  return (
    <div ref={ref} className="flex min-w-0 flex-col">
      {rows.map((row) => (
        <div key={row.key} className={row.type === "checkpoint" ? "pb-1.5" : "pb-4"}>
          <TranscriptRow row={row} actions={actions?.(row)} {...props} />
        </div>
      ))}
    </div>
  )
}

export function TranscriptRow({
  row,
  scope,
  active = false,
  selected,
  agent,
  avatar,
  actions,
}: RowProps & {
  row: TimelineRow
  active?: boolean
  agent?: TranscriptAgent
  avatar?: ReactNode
  actions?: ReactNode
}) {
  switch (row.type) {
    case "user": {
      const marked = isSelected(row.key, selected) || row.messageID === selected
      return (
        <ChatMessage
          from="user"
          data-selected={marked || undefined}
          className={cn(marked && selectedClass)}
          avatar={avatar}
          footer={
            <div
              className={cn(
                "flex h-6 w-full max-w-[80%] items-center justify-end gap-2 text-xs tabular-nums",
                !row.isWaiting &&
                  "opacity-0 transition-opacity duration-200 group-hover:opacity-100 focus-within:opacity-100 [@media(hover:none)]:opacity-100",
                avatar && "pe-11"
              )}
            >
              {row.isWaiting ? (
                <span role="status" className="truncate text-muted-foreground">
                  Waiting for the current step...
                </span>
              ) : (
                <RelativeDateTime value={row.createdAt} />
              )}
              <div className="flex items-center gap-0.5">
                {row.text ? <CopyButton content={row.text} /> : null}
                {actions}
              </div>
            </div>
          }
        >
          {row.attachments.length > 0 ? (
            <Attachments className="gap-[6px]" variant="composer">
              {row.attachments.map((attachment) => (
                <StoredAttachment key={attachment.id} attachment={attachment} agent={agent} />
              ))}
            </Attachments>
          ) : null}
          {row.text.length > 0 ? (
            <p className="text-base leading-relaxed font-normal wrap-break-word whitespace-pre-wrap text-message-foreground">
              {row.text}
            </p>
          ) : null}
          {row.context?.length ? (
            <Collapsible className="group/context mt-2">
              <CollapsibleTrigger className="inline-flex items-center gap-1.5 text-xs text-muted-foreground hover:text-foreground">
                <ChevronRightIcon className="size-3 group-data-[state=open]/context:rotate-90" />
                Client context
              </CollapsibleTrigger>
              <CollapsibleContent>
                <div className="mt-2 flex flex-col gap-3">
                  {row.context.map((text, index) => (
                    <pre
                      key={index}
                      className="max-h-64 overflow-auto font-mono text-xs leading-5 wrap-break-word whitespace-pre-wrap"
                    >
                      {text}
                    </pre>
                  ))}
                </div>
              </CollapsibleContent>
            </Collapsible>
          ) : null}
        </ChatMessage>
      )
    }

    case "assistant": {
      const copyText = row.entries
        .filter((entry) => entry.type === "text")
        .map((entry) => entry.content)
        .join("\n\n")
      const liveBrowser = row.entries.find((entry) => entry.type === "browser" && entry.live)
      const browsing = liveBrowser?.type === "browser" && liveBrowser.running
      const lastStep = row.entries.findLast((entry) => entry.type !== "browser")
      return (
        <ChatMessage
          from="assistant"
          footer={
            <div className="mt-1.5 flex min-h-6 items-center gap-1 px-1 opacity-0 transition-opacity duration-200 group-hover:opacity-100 focus-within:opacity-100 [@media(hover:none)]:opacity-100">
              {row.isStreaming ? null : (
                <>
                  <RelativeDateTime className="text-xs" value={row.createdAt} />
                  {copyText.length > 0 ? <CopyButton content={copyText} /> : null}
                  {actions}
                </>
              )}
            </div>
          }
        >
          {row.entries.map((entry) => {
            if (entry.type === "browser")
              return (
                <BrowserCard
                  key={entry.key}
                  entry={entry}
                  scope={`${scope}:${row.key}`}
                  onAgentFileOpen={agent?.openFile}
                />
              )
            if (entry.type === "work") {
              const [part] = entry.parts
              if (agent && part?.type === "tool" && part.session)
                return (
                  <SubAgent
                    key={entry.key}
                    call={part}
                    session={part.session}
                    agent={agent}
                    scope={`${scope}:${row.key}`}
                  />
                )
              if (agent && part?.type === "tool" && part.steps)
                return (
                  <StepsCall
                    key={entry.key}
                    call={part}
                    steps={part.steps}
                    agentName={agent.name}
                    workspaceId={agent.workspaceId}
                    active={active && row.isStreaming}
                    scope={`${scope}:${row.key}`}
                  />
                )
              return (
                <WorkGroup
                  key={entry.key}
                  parts={entry.parts}
                  active={active && row.isStreaming && !browsing && lastStep === entry}
                  showThought={!liveBrowser}
                  scope={`${scope}:${row.key}`}
                  selected={selected}
                  onAgentFileOpen={agent?.openFile}
                />
              )
            }
            const marked = isSelected(entry.key, selected)
            const mark = {
              "data-selected": marked || undefined,
              className: cn(marked && selectedClass),
            }
            if (entry.type === "text")
              return (
                <MessageResponse
                  key={entry.key}
                  animated={
                    active && row.isStreaming && row.entries.at(-1) === entry ? streamMotion : false
                  }
                  isAnimating={active && row.isStreaming}
                  agentName={agent?.name}
                  workspaceId={agent?.workspaceId}
                  onAgentFileOpen={agent?.openFile}
                  {...mark}
                  className={cn("text-base font-normal text-foreground", mark.className)}
                >
                  {entry.content}
                </MessageResponse>
              )
            if (entry.type === "question")
              return (
                <div
                  key={entry.key}
                  {...mark}
                  className={cn("my-4 space-y-3 text-sm", mark.className)}
                >
                  {entry.questions.map(({ question }, index) => {
                    const answer = entry.answers[index]
                    let outcome = "Question skipped"
                    if (answer?.length) outcome = `User answered: ${answer.join(", ")}`
                    if (entry.dismissed) outcome = "Question dismissed"
                    return (
                      <div className="space-y-1" key={index}>
                        <p className="text-muted-foreground">{question}</p>
                        <p className="flex items-start gap-2">
                          {!entry.dismissed && answer?.length ? (
                            <CheckIcon
                              aria-hidden="true"
                              className="mt-0.5 size-4 shrink-0 text-muted-foreground"
                            />
                          ) : null}
                          <span>{outcome}</span>
                        </p>
                      </div>
                    )
                  })}
                </div>
              )
            return (
              <Attachments key={entry.key} variant="grid" {...mark}>
                {entry.files.map((file, index) => {
                  const name = typeof file.name === "string" ? file.name : "File"
                  return (
                    <Attachment
                      key={index}
                      data={{
                        id: `${entry.key}:${index}`,
                        type: "file",
                        filename: name,
                        mediaType: file.mime,
                        url: file.uri,
                      }}
                      onOpen={() => {
                        if (file.uri.startsWith("file://"))
                          return agent?.openFile(
                            decodeURIComponent(new URL(file.uri).pathname),
                            name
                          )
                        window.open(file.uri, "_blank", "noopener,noreferrer")
                      }}
                    >
                      <AttachmentPreview />
                    </Attachment>
                  )
                })}
              </Attachments>
            )
          })}
          {row.run && agent ? <RunLine run={row.run} agent={agent} /> : null}
        </ChatMessage>
      )
    }

    case "checkpoint": {
      const marked = isSelected(row.key, selected) || row.messageID === selected
      return (
        <div
          data-selected={marked || undefined}
          className={cn("flex flex-col gap-2 text-muted-foreground", marked && selectedClass)}
        >
          <div className="flex items-center gap-0.5">
            <BookmarkIcon className="size-4 shrink-0" />
            <span className="text-xs">
              {row.variant === "compaction" ? "Context compacted" : "Interrupted"}
            </span>
          </div>
          <Separator />
        </div>
      )
    }

    case "assistant-error": {
      const marked = isSelected(row.key, selected)
      return (
        <Alert
          className={cn("mx-auto w-fit max-w-full", marked && selectedClass)}
          data-selected={marked || undefined}
          variant="destructive"
        >
          <CircleAlert aria-hidden="true" />
          <AlertTitle>{row.label}</AlertTitle>
          {row.body || row.partialOutput ? (
            <AlertDescription>
              <p>
                {row.body}
                {row.partialOutput ? " The response above is incomplete." : null}
              </p>
              {row.detail ? (
                <Collapsible className="group/detail">
                  <CollapsibleTrigger className="flex min-h-6 items-center gap-1 text-xs text-muted-foreground hover:text-foreground">
                    Provider response
                    <ChevronRightIcon
                      aria-hidden="true"
                      className="size-3 group-data-[state=open]/detail:rotate-90"
                    />
                  </CollapsibleTrigger>
                  <CollapsibleContent>
                    <pre className="max-h-48 overflow-auto font-mono text-xs wrap-break-word whitespace-pre-wrap text-muted-foreground">
                      {row.detail}
                    </pre>
                  </CollapsibleContent>
                </Collapsible>
              ) : null}
            </AlertDescription>
          ) : null}
        </Alert>
      )
    }

    case "synthetic": {
      const marked = row.messageID === selected
      return (
        <Collapsible
          className={cn("group/synthetic text-sm", marked && selectedClass)}
          data-selected={marked || undefined}
        >
          <CollapsibleTrigger className="flex min-h-6 items-center gap-1.5 text-muted-foreground hover:text-foreground">
            <InboxIcon aria-hidden="true" className="size-4 shrink-0" />
            {row.label}
            <ChevronRightIcon
              aria-hidden="true"
              className="size-3 group-data-[state=open]/synthetic:rotate-90"
            />
          </CollapsibleTrigger>
          <CollapsibleContent>
            <pre className="ms-6 max-h-96 overflow-auto py-1 font-mono text-xs leading-relaxed wrap-break-word whitespace-pre-wrap text-muted-foreground">
              {row.text}
            </pre>
          </CollapsibleContent>
        </Collapsible>
      )
    }

    case "failed-delivery":
      return (
        <div className="mx-auto flex max-w-full flex-col items-center gap-1">
          <p className="flex max-w-full flex-wrap items-center gap-x-2 gap-y-1 text-sm">
            <Status
              {...(row.steps ? statuses.delivery.steps : statuses.delivery.failed)}
              className="text-sm"
            />
            <span className="text-muted-foreground">{row.error}</span>
          </p>
          {row.steps ? (
            <p className="text-xs text-muted-foreground">
              The finished steps and their files are kept. Send a message to continue with them.
            </p>
          ) : null}
          {row.run && agent ? <RunLine run={row.run} agent={agent} /> : null}
          {row.steps?.length && agent?.chat ? (
            <div className="w-full max-w-xl">
              <StepResults
                source={chatSteps(agent, agent.chat)}
                ids={row.steps}
                scope={`${scope}:${row.key}`}
              />
            </div>
          ) : null}
        </div>
      )

    case "step-results":
      if (!agent?.chat) return null
      return (
        <div
          data-selected={row.messageID === selected || undefined}
          className={cn(row.messageID === selected && selectedClass)}
        >
          <StepResults
            source={chatSteps(agent, agent.chat)}
            ids={row.steps}
            scope={`${scope}:${row.key}`}
          />
        </div>
      )
  }
}

const chatSteps = (agent: TranscriptAgent, chat: string): StepSource => ({
  workspaceId: agent.workspaceId,
  path: { agentName: agent.name, scope: "chat", scopeId: chat },
})

// A sub-agent reads as a step that opens one level into its own transcript.
// Its session stays live through the conversation's event stream.
function SubAgent({
  call,
  session,
  agent,
  scope,
}: {
  call: ToolCall
  session: string
  agent: TranscriptAgent
  scope: string
}) {
  const history = useInfiniteQuery(
    sessionMessagesQueryOptions(agent.name, agent.workspaceId, session)
  )
  const messages = useMemo(
    () => history.data?.pages.toReversed().flatMap((page) => page.messages) ?? [],
    [history.data]
  )
  const { status, started, completed } = subAgentState(messages)
  return (
    <ActivityEntry
      label="Sub-agent"
      scope={`${scope}:${call.key}`}
      summary={
        <>
          <BotIcon aria-hidden className="size-4 shrink-0" />
          <span className="min-w-0 flex-1 truncate">{call.label}</span>
          {history.data ? <Status {...statuses.step[status]} /> : null}
          {started !== undefined && completed !== undefined ? (
            <span className="shrink-0 text-xs tabular-nums">
              {formatDurationSeconds(elapsedSeconds(completed - started))}
            </span>
          ) : null}
        </>
      }
    >
      {history.status === "pending" ? (
        <p className="text-xs text-muted-foreground">Loading transcript...</p>
      ) : history.status === "error" ? (
        <p className="text-xs text-destructive">{history.error.message}</p>
      ) : (
        <SubAgentTranscript
          messages={messages}
          isBusy={status === "Running"}
          scope={`${scope}:${session}`}
        />
      )}
    </ActivityEntry>
  )
}

function SubAgentTranscript({
  messages,
  isBusy,
  scope,
}: {
  messages: SessionMessageInfo[]
  isBusy: boolean
  scope: string
}) {
  const { rows } = useMemo(
    () => projectTimeline({ messages, isBusy, showWork: true }),
    [messages, isBusy]
  )
  return <Transcript rows={rows} scope={scope} />
}

// A report shows its run only while the run exists. Only an active run, or a
// failed one linking to its first failure, needs its steps and workflow.
function RunLine({ run, agent }: { run: ChatBackgroundWorkflowRun; agent: TranscriptAgent }) {
  const { orgSlug, workspaceSlug } = useParams<{ orgSlug: string; workspaceSlug: string }>()
  const headers = { "X-AgentZ-Workspace-ID": agent.workspaceId }
  const path = { agentName: agent.name, workflowName: run.workflow_name, runName: run.name }
  const detail = useQuery({
    ...getWorkflowRunOptions({ headers, path }),
    retry: false,
  })
  const live = detail.data !== undefined && (active(detail.data) || detail.data.status === "Failed")
  const steps = useQuery({
    ...getStepsOptions({
      headers,
      path: { agentName: agent.name, scope: "workflow", scopeId: run.name },
    }),
    retry: false,
    enabled: live,
  })
  const workflow = useQuery({
    ...getWorkflowRunDefinitionOptions({ headers, path }),
    retry: false,
    enabled: live,
  })
  if (!detail.data) return null
  const href = workflowRunPath(
    `/orgs/${orgSlug}/workspaces/${workspaceSlug}`,
    agent.name,
    run.workflow_name,
    run.name
  )
  if (!live) return <RunSummary run={detail.data} href={href} />
  if (!steps.data || !workflow.data) return null
  return (
    <LiveRunLine
      workflow={workflow.data}
      initialRun={detail.data}
      initialSteps={steps.data}
      workspaceId={agent.workspaceId}
      href={href}
    />
  )
}

function LiveRunLine({
  workflow,
  initialRun,
  initialSteps,
  workspaceId,
  href,
}: {
  workflow: Workflow
  initialRun: WorkflowRunDetail
  initialSteps: GetStepsResponse
  workspaceId: string
  href: string
}) {
  const { state } = useLiveRun(initialRun, initialSteps, workspaceId)
  const { run, firstFailure } = projectRun(workflow, state)
  return <RunSummary run={run} failure={firstFailure} href={href} />
}

function RunSummary({
  run,
  failure,
  href,
}: {
  run: WorkflowRunDetail
  failure?: RunSelection
  href: string
}) {
  const nodes = run.node_statuses
  const stage =
    nodes.find((node) => node.phase === "Failed") ??
    nodes.findLast((node) => node.phase === "Running") ??
    nodes.findLast((node) => node.phase !== "Skipped")
  const { succeeded, skipped, total } = run.stage_counts
  const selection = new URLSearchParams()
  if (failure) selection.set("stage", failure.stage)
  if (failure?.step) selection.set("step", failure.step)
  return (
    <p
      className="mt-2 flex flex-wrap items-center gap-x-1.5 gap-y-1 text-xs text-muted-foreground"
      data-testid="run-line"
      data-status={run.status}
    >
      <Status {...runStatus(run)} className="text-xs text-foreground" />
      <span aria-hidden="true">·</span>
      <span className="font-medium text-foreground">{run.workflow_name}</span>
      {stage ? (
        <>
          <span aria-hidden="true">·</span>
          <span>{stage.name}</span>
          <span className="tabular-nums">
            {succeeded + skipped}/{total} stages
          </span>
        </>
      ) : null}
      <Link
        href={{ pathname: href, search: selection.toString() }}
        className="ms-1 inline-flex items-center gap-1 font-medium text-foreground underline-offset-4 hover:underline"
      >
        Open run <ArrowRightIcon aria-hidden className="size-3" />
      </Link>
    </p>
  )
}

function StoredAttachment({
  attachment,
  agent,
}: {
  attachment: ChatAttachment
  agent?: TranscriptAgent
}) {
  const data = { ...attachment, type: "file" as const }
  const isImage = getAttachmentMediaCategory(data) === "image"
  const previewQuery = useQuery({
    ...readAgentFileRawOptions({
      headers: { "X-AgentZ-Workspace-ID": agent?.workspaceId ?? "" },
      parseAs: "blob",
      path: { agentName: agent?.name ?? "" },
      query: { path: attachment.path },
    }),
    enabled: isImage && agent !== undefined,
    gcTime: 0,
  })
  const previewURL = useObjectURL(isImage ? previewQuery.data : undefined)

  return (
    <Attachment
      data={previewURL ? { ...data, url: previewURL } : data}
      onOpen={() => agent?.openFile(attachment.path, attachment.filename)}
      title={`Preview ${attachment.filename}`}
    >
      <AttachmentPreview />
    </Attachment>
  )
}
