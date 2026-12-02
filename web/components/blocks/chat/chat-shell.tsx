"use client"

import dynamic from "next/dynamic"
import Link from "next/link"
import type { ChatProps } from "./chat"
import type { ChatSessionPreference, CodingThread } from "@/lib/gateway/client"
import type { Route } from "next"
import { useRouter } from "@bprogress/next/app"
import { useEffect, useState, type ReactNode } from "react"
import { usePathname, useSearchParams } from "next/navigation"
import { useQuery } from "@tanstack/react-query"
import { sessionInfoQueryOptions } from "./use-opencode-chat"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { Skeleton } from "@/components/ui/skeleton"
import { cn } from "@/lib/utils"
import { ArrowLeftIcon, GitBranchIcon } from "lucide-react"
import { AgentAppearanceContext, AgentPresence } from "@/components/interior/agent-presence"
import { defaultAgentAppearance } from "@/data/mascots"
import { watchAgentsQueryOptions } from "@/components/agent-readiness"
import { authClient } from "@/lib/auth-client"
import { codingGitOptions, codingThreadOptions } from "@/lib/coding/review"
import { toast } from "sonner"
import { nanoid } from "nanoid"
import { AgentUnavailable } from "@/components/request-error"
import { agentzMetadata } from "@/lib/opencode/metadata"
import { workflowRunPath } from "@/lib/workflow-routes"

type ChatShellProps = Pick<
  ChatProps,
  | "createSession"
  | "composerContext"
  | "initialMessage"
  | "draftModel"
  | "onDraftModelChange"
  | "draftMode"
  | "onDraftModeChange"
> & {
  draftId?: string
  onDraftPromoted?: (sessionId: string) => void
  onDraftAgentChange?: (name: string) => void
  draftPath?: string
  headerContext?: ReactNode
  headerActions?: ReactNode
  agentName: string
  agentNames?: string[]
  codingThread?: CodingThread
  chatPreferences?: ChatSessionPreference
  projectName?: string
  firstName?: string
  greetingIndex?: number
  sessionId?: string
  title: string
  workspaceId: string
  workspacePath: string
}

const GitActions = dynamic(
  () => import("@/components/blocks/coding/git-actions").then((module) => module.GitActions),
  { ssr: false }
)

const CodingWorkspace = dynamic(
  () => import("@/components/blocks/coding/workspace").then((module) => module.CodingWorkspace),
  { ssr: false }
)

const Workspace = dynamic(
  () => import("@/components/blocks/chat/workspace").then((module) => module.Workspace),
  { ssr: false }
)

function ChatTopBar({ children }: { children: ReactNode }) {
  return (
    <header className="@container/header-actions flex h-(--workspace-topbar-height) min-w-0 shrink-0 items-center gap-1.5 px-3">
      <SidebarTrigger className="shrink-0" />
      {children}
    </header>
  )
}

/** A chat route's frame, keeping the top bar and its navigation while the body loads or explains a problem. */
export function ChatFrame({ bar, children }: { bar?: ReactNode; children: ReactNode }) {
  return (
    <div className="relative flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden">
      <ChatTopBar>{bar}</ChatTopBar>
      <div className="relative flex min-h-0 min-w-0 flex-1 flex-col overflow-y-auto">
        {children}
      </div>
    </div>
  )
}

const composerColumn = "mx-auto w-[calc(100%-1.5rem)] max-w-3xl sm:w-[calc(100%-2.5rem)]"

/** A draft (`data-draft` above it) centers its greeting over the composer; a session docks the
 * composer under its transcript. */
const chatBodySkeleton = (
  <div role="status" aria-label="Loading chat" className="flex h-full min-h-0 flex-1 flex-col">
    <div className={cn(composerColumn, "my-auto hidden flex-col gap-8 in-data-draft:flex")}>
      <Skeleton className="mx-auto h-10 w-2/3" />
      <Skeleton className="h-28 w-full rounded-2xl" />
    </div>
    <div className="mx-auto flex w-full max-w-3xl flex-1 flex-col gap-3 px-4 pt-4 in-data-draft:hidden">
      <Skeleton className="h-16 w-full rounded-md" />
      <Skeleton className="h-24 w-full rounded-md" />
      <Skeleton className="h-16 w-2/3 rounded-md" />
    </div>
    <Skeleton className={cn(composerColumn, "mb-4 h-28 rounded-2xl in-data-draft:hidden")} />
  </div>
)

const Chat = dynamic(() => import("@/components/blocks/chat/chat"), {
  ssr: false,
  loading: () => chatBodySkeleton,
})

export function ChatSkeleton({ draft }: { draft: boolean }) {
  return (
    <ChatFrame
      bar={
        <>
          <Skeleton className="size-8 rounded-full" />
          <Skeleton className="h-4 w-20" />
          <Skeleton className="h-4 w-32" />
        </>
      }
    >
      <div data-draft={draft || undefined} className="contents">
        {chatBodySkeleton}
      </div>
    </ChatFrame>
  )
}

export function ChatShell({
  createSession,
  initialMessage,
  draftModel,
  onDraftModelChange,
  draftMode,
  onDraftModeChange,
  onDraftPromoted,
  onDraftAgentChange,
  composerContext,
  draftPath: initialDraftPath,
  draftId,
  headerContext,
  headerActions,
  agentName: initialAgentName,
  agentNames: initialAgentNames,
  chatPreferences,
  codingThread: initialThread,
  projectName,
  firstName,
  greetingIndex,
  sessionId,
  title,
  workspaceId,
  workspacePath,
}: ChatShellProps): React.JSX.Element {
  const [previewerOpen, setPreviewerOpen] = useState(false)
  const { data: actor } = authClient.useSession()
  const [promotedSession, setPromotedSession] = useState<{
    chatKey: string
    sessionId: string
  }>()
  const router = useRouter()
  const pathname = usePathname()
  const search = useSearchParams()
  const sessionPrefix = `${workspacePath}/agents/`
  const target = pathname.startsWith(sessionPrefix)
    ? pathname.slice(sessionPrefix.length).split("/")
    : []
  const agentName =
    target[1] === "sessions" && target[0]
      ? decodeURIComponent(target[0])
      : (search.get("agent") ?? initialAgentName)
  const { data: agents = [] } = useQuery(watchAgentsQueryOptions(workspaceId))
  const agent = agents.find((agent) => agent.name === agentName)
  const agentNames =
    initialAgentNames ?? agents.filter((agent) => agent.capabilities.use).map((agent) => agent.name)
  const appearance = agent ? (agent.appearance ?? defaultAgentAppearance) : null
  const degraded = agent?.status === "DEGRADED"
  const coding = initialThread !== undefined || createSession !== undefined
  const draftKey = search.get("draft")
  const [placeholderId] = useState(nanoid)
  const activeDraftId = draftId ?? draftKey ?? placeholderId
  const draftPath = initialDraftPath ?? `${workspacePath}/sessions/new`
  const routeSessionId =
    pathname === draftPath
      ? undefined
      : target[1] === "sessions" && target[2]
        ? decodeURIComponent(target[2])
        : sessionId
  // Soft navigations preserve client trees in this app, so the chat subtree
  // must remount when the logical session target changes. Promoting a new chat
  // keeps its key because the live stream belongs to the session just created.
  const routeChatKey = `${agentName}:${routeSessionId ?? `new:${activeDraftId ?? "default"}`}`
  const promotedSessionPath = promotedSession
    ? `${workspacePath}/agents/${encodeURIComponent(agentName)}/sessions/${encodeURIComponent(promotedSession.sessionId)}`
    : undefined
  const activePromotion =
    promotedSession &&
    (pathname === promotedSessionPath ||
      routeSessionId === promotedSession.sessionId ||
      (routeSessionId === undefined && routeChatKey === promotedSession.chatKey))
      ? promotedSession
      : undefined
  const chatKey = activePromotion?.chatKey ?? routeChatKey
  const activeSessionId = routeSessionId ?? activePromotion?.sessionId
  useEffect(() => {
    if (pathname !== draftPath || coding || draftKey) return
    const url = new URL(window.location.href)
    url.searchParams.set("agent", agentName)
    url.searchParams.set("draft", activeDraftId)
    window.history.replaceState(null, "", `${url.pathname}${url.search}`)
  }, [activeDraftId, agentName, coding, draftKey, draftPath, pathname])
  const sessionTitle = useQuery({
    ...sessionInfoQueryOptions(agentName, workspaceId, activeSessionId ?? ""),
    enabled: Boolean(activeSessionId),
    select: (session) => (session === null ? null : session?.title),
  })
  const { data: workflowRun } = useQuery({
    ...sessionInfoQueryOptions(agentName, workspaceId, activeSessionId ?? ""),
    enabled: Boolean(activeSessionId),
    // The controller tags every workflow run session with its workflow and run.
    select: (session) => {
      const metadata = agentzMetadata.parse(session?.metadata)
      const workflow = metadata["agentz.dev/workflow"]
      const run = metadata["agentz.dev/workflow-run"]
      return workflow && run ? { workflow, run } : undefined
    },
  })

  useEffect(() => {
    if (!activeSessionId || sessionTitle.data !== null || sessionTitle.isFetching) return
    toast("This chat is no longer available", {
      id: `chat-unavailable:${workspaceId}:${agentName}:${activeSessionId}`,
    })
    router.replace(
      `${workspacePath}/sessions/new?${new URLSearchParams({ agent: agentName, draft: nanoid() })}`,
      { showProgress: false }
    )
  }, [
    activeSessionId,
    agentName,
    router,
    sessionTitle.data,
    sessionTitle.isFetching,
    workspaceId,
    workspacePath,
  ])

  const chatTitle = activeSessionId
    ? (sessionTitle.data ?? (activeSessionId === sessionId ? title : "Chat"))
    : "New chat"
  useEffect(() => {
    document.title = activeSessionId ? `${agentName} - ${chatTitle} | AgentZ` : "New chat | AgentZ"
  }, [activeSessionId, agentName, chatTitle])

  const { data: codingThread } = useQuery({
    ...codingThreadOptions(workspaceId, agentName, activeSessionId ?? ""),
    enabled: !!activeSessionId && (!!initialThread || !!createSession),
    initialData: initialThread?.session_id === activeSessionId ? initialThread : undefined,
    initialDataUpdatedAt: 0,
  })
  // GitActions owns fetching; both branch labels observe the same status.
  const gitStatus = useQuery({
    ...codingGitOptions(workspaceId, codingThread?.worktree.id, actor?.user.id),
    enabled: false,
  })
  const branch = gitStatus.data?.branch ?? codingThread?.worktree.branch

  return (
    <AgentAppearanceContext value={appearance ?? null}>
      <div data-chat-workspace className="relative flex h-full min-h-0 min-w-0 overflow-hidden">
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
          <ChatTopBar>
            <AgentPresence size={32} />
            <div className="max-w-1/3 min-w-0 truncate text-sm font-medium text-muted-foreground">
              {codingThread ? (
                <Link
                  href={
                    `${workspacePath}/sessions/new?${new URLSearchParams({ project: codingThread.worktree.project_id, agent: agentName })}` as Route
                  }
                  className="transition-colors hover:text-foreground"
                  title={codingThread.repository}
                >
                  {codingThread.repository}
                </Link>
              ) : workflowRun ? (
                <Link
                  href={workflowRunPath(
                    workspacePath,
                    agentName,
                    workflowRun.workflow,
                    workflowRun.run
                  )}
                  className="inline-flex items-center gap-1 transition-colors hover:text-foreground"
                  data-testid="session-run-link"
                >
                  <ArrowLeftIcon className="size-3.5 shrink-0" />
                  <span className="truncate">Run {workflowRun.run}</span>
                </Link>
              ) : (
                (headerContext ?? agentName)
              )}
            </div>
            <span aria-hidden="true" className="text-sm text-muted-foreground/70">
              /
            </span>
            <h1 className="min-w-0 truncate text-sm font-semibold">{chatTitle}</h1>
            <div className="ml-auto flex shrink-0 items-center gap-1">
              {headerActions}
              {codingThread ? (
                <GitActions
                  key={codingThread.worktree.id}
                  thread={codingThread}
                  workspaceId={workspaceId}
                />
              ) : null}
            </div>
          </ChatTopBar>
          <div
            data-chat-canvas
            data-draft={!activeSessionId || undefined}
            className="relative min-h-0 min-w-0 flex-1"
          >
            <div className="absolute inset-x-0 top-0 bottom-[var(--browser-preview-bottom,0px)]">
              {degraded ? (
                <div className="absolute inset-y-0 right-[var(--browser-preview-right,0px)] left-0 z-10 grid place-items-center overflow-y-auto bg-background">
                  <AgentUnavailable agent={agent} workspaceId={workspaceId} />
                </div>
              ) : null}
              <div className="contents" inert={degraded} aria-hidden={degraded || undefined}>
                <Chat
                  key={chatKey}
                  coding={coding}
                  draftId={activeDraftId}
                  draftMode={draftMode}
                  onDraftModeChange={activeSessionId ? undefined : onDraftModeChange}
                  createSession={createSession}
                  initialMessage={activeSessionId ? undefined : initialMessage}
                  draftModel={activeSessionId ? undefined : draftModel}
                  onDraftModelChange={activeSessionId ? undefined : onDraftModelChange}
                  composerContext={
                    codingThread
                      ? () => (
                          <span
                            className="flex h-7 max-w-60 min-w-0 items-center gap-1.5 text-xs text-muted-foreground"
                            title={`${branch || "Detached HEAD"}\n${codingThread.worktree.directory}`}
                          >
                            <GitBranchIcon aria-hidden="true" className="size-3.5 shrink-0" />
                            <span className="truncate">
                              {branch || codingThread.worktree.directory.split("/").at(-1)}
                            </span>
                          </span>
                        )
                      : composerContext
                  }
                  revertDisabled={codingThread?.worktree.shared}
                  agentName={agentName}
                  agentNames={agentNames}
                  chatPreferences={chatPreferences}
                  projectName={projectName}
                  firstName={firstName ?? actor?.user.name.trim().split(/\s+/, 1)[0]}
                  greetingIndex={greetingIndex}
                  onSessionCreated={(id) => {
                    setPromotedSession({ chatKey: routeChatKey, sessionId: id })
                    onDraftPromoted?.(id)

                    const url = new URL(window.location.href)
                    if (
                      url.pathname !== draftPath ||
                      url.searchParams.toString() !== search.toString()
                    ) {
                      return
                    }

                    const sessionPath =
                      `${workspacePath}/agents/${encodeURIComponent(agentName)}/sessions/` +
                      encodeURIComponent(id)
                    window.history.replaceState(null, "", sessionPath)
                  }}
                  promptMobile={previewerOpen}
                  navigationPending={
                    activePromotion !== undefined && routeSessionId !== activePromotion.sessionId
                  }
                  sessionId={activeSessionId}
                  workspaceId={workspaceId}
                  onAgentChange={(name) => {
                    if (onDraftAgentChange) {
                      onDraftAgentChange(name)
                      return
                    }
                    const url = new URL(window.location.href)
                    url.searchParams.set("agent", name)
                    router.replace(`${url.pathname}${url.search}`, { showProgress: false })
                  }}
                />
              </div>
            </div>
          </div>
        </div>
        {codingThread ? (
          <CodingWorkspace
            thread={codingThread}
            workspaceId={workspaceId}
            key={codingThread.id}
            onPreviewerOpenChange={setPreviewerOpen}
          />
        ) : null}
        {!coding ? (
          <Workspace
            key={`${workspaceId}:${agentName}:${activeSessionId ?? "draft"}`}
            agentName={agentName}
            onPreviewerOpenChange={setPreviewerOpen}
            sessionId={activeSessionId}
            workspaceId={workspaceId}
          />
        ) : null}
      </div>
    </AgentAppearanceContext>
  )
}
