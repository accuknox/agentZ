"use client"

import { LegendList, type LegendListRef } from "@legendapp/list/react"
import { useQueryClient } from "@tanstack/react-query"
import { useMemo, useLayoutEffect, useRef, useState, type ReactNode } from "react"
import {
  BotIcon,
  BrainIcon,
  ChevronRightIcon,
  FileTextIcon,
  GlobeIcon,
  PencilIcon,
  SearchIcon,
  TerminalIcon,
  WrenchIcon,
  CircleAlertIcon,
  type LucideIcon,
} from "lucide-react"
import { fromMarkdown } from "mdast-util-from-markdown"
import { toString } from "mdast-util-to-string"
import { MessageResponse } from "@/components/ai-elements/message"
import { CodeBlock } from "@/components/ai-elements/code-block"
import { Shimmer } from "@/components/ai-elements/shimmer"
import { Badge } from "@/components/ui/badge"
import { cn } from "@/lib/utils"
import { isBrowserTool, toolKinds, type ToolAction, type ToolCall, type WorkPart } from "./timeline"

const actionIcons: Record<ToolAction, LucideIcon> = {
  command: TerminalIcon,
  read: FileTextIcon,
  edit: PencilIcon,
  search: SearchIcon,
  delegate: BotIcon,
}
function WorkIcon({ part, className }: { part?: WorkPart; className: string }) {
  if (part?.type !== "tool") return <BrainIcon aria-hidden="true" className={className} />
  const action = toolKinds[part.name]?.action
  const fallback = isBrowserTool(part.name) ? GlobeIcon : WrenchIcon
  const Icon = action ? actionIcons[action] : fallback
  return <Icon aria-hidden="true" className={className} />
}

// The latest paragraph of streamed reasoning, as plain text.
const lastParagraph = (text: string) =>
  toString(
    fromMarkdown(
      text
        .trim()
        .split(/\n\s*\n/)
        .at(-1) ?? ""
    ),
    { includeHtml: false }
  )

const atBottom = (node: HTMLElement) => node.scrollHeight - node.clientHeight - node.scrollTop <= 4

export const isSelected = (key: string, selected?: string) =>
  selected !== undefined && (key === selected || key.startsWith(`${selected}:`))
export const selectedClass =
  "scroll-mt-4 rounded-md outline-2 outline-offset-2 outline-primary outline-dashed"

type WorkProps = {
  active: boolean
  scope: string
  selected?: string
  onAgentFileOpen?: (path: string, name: string) => void
}

export function WorkGroup({
  parts,
  active,
  scope,
  selected,
  onAgentFileOpen,
  title,
  openTitle = title,
  showThought = true,
}: WorkProps & {
  parts: WorkPart[]
  // Replaces the count of tools where the group already has a meaning.
  title?: string
  openTitle?: string
  // The thought grows and shrinks as it streams, which would shake a live browser below it.
  showThought?: boolean
}) {
  const queryClient = useQueryClient()
  const listRef = useRef<LegendListRef>(null)
  const [expandedHeight, setExpandedHeight] = useState(0)
  const [followingTools, setFollowingTools] = useState(true)
  const anchor = parts[0]?.key
  const key = useMemo(() => ["chatActivityView", scope, anchor], [scope, anchor])
  const single = parts.length === 1 ? parts[0] : undefined
  // A selected tool opens to its details. A selected model call only marks its work.
  const holdsSelection = parts.some((part) => part.key === selected)
  const marked = single
    ? isSelected(single.key, selected)
    : !holdsSelection && parts.some((part) => isSelected(part.key, selected))
  const [expanded, setExpanded] = useState(
    () => holdsSelection || (queryClient.getQueryData<boolean>(key) ?? false)
  )
  const [revealed, setRevealed] = useState(holdsSelection)
  if (holdsSelection !== revealed) {
    setRevealed(holdsSelection)
    if (holdsSelection) setExpanded(true)
  }
  const tools = parts.filter((part) => part.type === "tool")
  const thought = parts.findLast((part) => part.type === "reasoning" && part.text.trim())
  const running = active
    ? parts.findLast((part) => (part.type === "tool" ? part.status === "running" : !part.done))
    : undefined
  const latest = running ?? parts.at(-1)
  // A titled group already says how it ended. One retried step inside it is not a failure.
  const failed = !title && tools.some((part) => part.status === "error")
  const kinds = tools.map((tool) => toolKinds[tool.name])
  const first = kinds[0]
  const same =
    !!first && kinds.every((kind) => kind?.action === first.action && kind.noun === first.noun)
  let label = "Thought"
  if (tools.length)
    label =
      same && first
        ? `${first.verb.completed} ${tools.length} ${first.noun}${tools.length === 1 ? "" : "s"}`
        : `Used ${tools.length} ${tools.length === 1 ? "tool" : "tools"}`
  if (single?.type === "tool") label = single.label
  if (active && latest) label = latest.type === "reasoning" ? "Thinking" : latest.label
  if (title) label = (expanded && !single && openTitle) || title
  const scrollRef = useRef<HTMLDivElement>(null)
  const follow = useRef(true)
  const scrollKey = useMemo(() => [...key, "scroll"], [key])
  useLayoutEffect(() => {
    const node = scrollRef.current
    if (!node || !expanded) return
    node.scrollTop = queryClient.getQueryData<number>(scrollKey) ?? node.scrollHeight
    follow.current = atBottom(node)
  }, [expanded, queryClient, scrollKey])
  useLayoutEffect(() => {
    const node = scrollRef.current
    if (active && follow.current && node) node.scrollTop = node.scrollHeight
  }, [active, parts])
  const toggle = () => {
    setExpanded(!expanded)
    queryClient.setQueryData(key, !expanded)
    // The same entry can acquire siblings while its details are open.
    if (single?.type === "tool") {
      const entryKey = ["chatActivityEntry", scope, single.key]
      queryClient.setQueryData(entryKey, !expanded)
    }
  }
  const work = { active, scope, onAgentFileOpen }
  let content: ReactNode = null
  if (expanded) {
    if (single?.type === "tool") content = <WorkDetails part={single} {...work} />
    else if (tools.length === 0)
      content = (
        <div
          ref={scrollRef}
          role="region"
          aria-label="Reasoning"
          tabIndex={0}
          onScroll={(e) => {
            const node = e.currentTarget
            follow.current = atBottom(node)
            queryClient.setQueryData(scrollKey, node.scrollTop)
          }}
          className="ms-6 flex max-h-96 flex-col gap-3 overflow-auto py-1"
        >
          {parts.map((part) =>
            part.type === "reasoning" ? (
              <MessageResponse key={part.key} onAgentFileOpen={onAgentFileOpen}>
                {part.text}
              </MessageResponse>
            ) : null
          )}
        </div>
      )
    else if (parts.length > 12)
      content = (
        <LegendList
          ref={listRef}
          aria-label="Tool activity"
          role="region"
          data={parts}
          keyExtractor={(part) => part.key}
          estimatedItemSize={24}
          style={{ height: `calc(min(18rem, 50dvh) + ${expandedHeight}px)` }}
          initialScrollOffset={queryClient.getQueryData<number>(scrollKey)}
          maintainVisibleContentPosition
          maintainScrollAtEnd={
            active && followingTools ? { animated: false, on: { dataChange: true } } : false
          }
          onScroll={(event) => {
            const { contentOffset, contentSize, layoutMeasurement } = event.nativeEvent
            setFollowingTools(contentSize.height - layoutMeasurement.height - contentOffset.y <= 4)
            queryClient.setQueryData(scrollKey, contentOffset.y)
          }}
          onItemSizeChanged={() => {
            const sizes = listRef.current?.getState().sizes
            let extra = 0
            for (const part of parts) extra += Math.max(0, (sizes?.get(part.key) ?? 24) - 24)
            setExpandedHeight(extra)
          }}
          recycleItems={false}
          renderItem={({ item }) => <WorkEntry part={item} selected={selected} {...work} />}
        />
      )
    else
      content = (
        <div>
          {parts.map((part) => (
            <WorkEntry key={part.key} part={part} selected={selected} {...work} />
          ))}
        </div>
      )
  }
  return (
    <section
      aria-label="Work log"
      data-selected={marked || undefined}
      className={cn("py-1 text-sm", marked && selectedClass)}
    >
      {showThought && !expanded && active && thought?.type === "reasoning" ? (
        <div className="mb-0.5 flex gap-1.5 text-muted-foreground">
          <BrainIcon aria-hidden="true" className="mt-1 size-4 shrink-0" />
          <p className="line-clamp-4">{lastParagraph(thought.text)}</p>
        </div>
      ) : null}
      <button
        type="button"
        aria-expanded={expanded}
        onClick={toggle}
        className="flex min-h-6 w-full min-w-0 items-center gap-1.5 rounded-md text-left text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background"
      >
        <WorkIcon part={latest} className="size-4 shrink-0" />
        <span className="min-w-0 flex-1 truncate">
          {active && !failed ? <Shimmer>{label}</Shimmer> : label}
        </span>
        {single?.type === "tool" ? <Verdict tool={single} /> : null}
        {failed ? (
          <CircleAlertIcon aria-label="Tool call failed" className="size-3.5 text-destructive" />
        ) : null}
        <ChevronRightIcon
          aria-hidden="true"
          className={cn(
            "size-3 shrink-0 transition-transform duration-150 motion-reduce:transition-none",
            expanded && "rotate-90"
          )}
        />
      </button>
      {content}
    </section>
  )
}

function Verdict({ tool }: { tool: ToolCall }) {
  if (tool.verdict === "allowed") return <Badge variant="secondary">Allowed</Badge>
  if (tool.verdict === "blocked") return <Badge variant="destructive">Blocked</Badge>
  return null
}

function WorkEntry({ part, selected, ...work }: WorkProps & { part: WorkPart }) {
  const { active, scope } = work
  const queryClient = useQueryClient()
  const key = ["chatActivityEntry", scope, part.key]
  const marked = part.key === selected
  const [expanded, setExpanded] = useState(
    () => marked || (queryClient.getQueryData<boolean>(key) ?? false)
  )
  const [revealed, setRevealed] = useState(marked)
  if (marked !== revealed) {
    setRevealed(marked)
    if (marked) setExpanded(true)
  }
  const running = active && (part.type === "reasoning" ? !part.done : part.status === "running")
  const failed = part.type === "tool" && part.status === "error"
  let label = running ? "Thinking" : "Thought"
  if (part.type === "tool") label = part.label
  if (!expanded && part.type === "reasoning") label = lastParagraph(part.text) || label
  return (
    <div
      className={cn("text-sm", marked && selectedClass)}
      data-selected={marked || undefined}
      data-tool-status={part.type === "tool" ? part.status : undefined}
    >
      <button
        type="button"
        aria-expanded={expanded}
        onClick={() => {
          setExpanded(!expanded)
          queryClient.setQueryData(key, !expanded)
        }}
        className="flex min-h-6 w-full min-w-0 items-center gap-1.5 rounded-md px-0.5 text-left text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background"
      >
        {failed ? (
          <CircleAlertIcon aria-hidden="true" className="size-4 shrink-0 text-destructive" />
        ) : (
          <WorkIcon part={part} className="size-4 shrink-0" />
        )}
        <span className="min-w-0 flex-1 truncate">
          {running ? <Shimmer>{label}</Shimmer> : label}
        </span>
        {part.type === "tool" ? <Verdict tool={part} /> : null}
        {failed ? <span className="sr-only">Tool call failed</span> : null}
        <ChevronRightIcon
          aria-hidden="true"
          className={cn(
            "size-3 shrink-0 transition-transform duration-150 motion-reduce:transition-none",
            expanded && "rotate-90"
          )}
        />
      </button>
      {expanded ? <WorkDetails part={part} {...work} /> : null}
    </div>
  )
}

function WorkDetails({
  part,
  active,
  scope,
  onAgentFileOpen,
}: Omit<WorkProps, "selected"> & { part: WorkPart }) {
  const queryClient = useQueryClient()
  const scrollKey = useMemo(
    () => ["chatActivityEntry", scope, part.key, "scroll"],
    [scope, part.key]
  )
  const nodeRef = useRef<HTMLDivElement>(null)
  const following = useRef(true)
  const output = part.type === "reasoning" ? part.text : part.output
  useLayoutEffect(() => {
    const node = nodeRef.current
    if (!node) return
    node.scrollTop = queryClient.getQueryData<number>(scrollKey) ?? node.scrollHeight
    following.current = atBottom(node)
  }, [queryClient, scrollKey])
  useLayoutEffect(() => {
    if (active && following.current && nodeRef.current)
      nodeRef.current.scrollTop = nodeRef.current.scrollHeight
  }, [active, output])
  return (
    <div
      ref={nodeRef}
      role="region"
      aria-label={part.type === "reasoning" ? "Reasoning" : "Tool details"}
      tabIndex={0}
      onScroll={(e) => {
        const node = e.currentTarget
        following.current = atBottom(node)
        queryClient.setQueryData(scrollKey, node.scrollTop)
      }}
      className="ms-6 max-h-96 overflow-auto py-1 select-text"
    >
      {part.type === "reasoning" ? (
        <MessageResponse onAgentFileOpen={onAgentFileOpen}>{part.text}</MessageResponse>
      ) : (
        <>
          <pre className="font-mono text-xs leading-relaxed break-words whitespace-pre-wrap text-muted-foreground">
            {part.input}
          </pre>
          {part.diff ? <CodeBlock code={part.diff} language="diff" /> : null}
          {part.output ? (
            <pre
              className={cn(
                "mt-2 font-mono text-xs leading-relaxed break-words whitespace-pre-wrap text-muted-foreground",
                part.status === "error" && "text-destructive"
              )}
            >
              {part.output}
            </pre>
          ) : null}
        </>
      )}
    </div>
  )
}
