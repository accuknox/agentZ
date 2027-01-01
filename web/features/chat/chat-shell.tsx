"use client"

import dynamic from "next/dynamic"
import Link from "next/link"
import type { ChatProps } from "./chat"
import type { ChatAgent } from "./agent-picker"
import type { ChatSessionPreference, CodingThread } from "@/lib/gateway/client"
import type { Route } from "next"
import { useRouter } from "@bprogress/next/app"
import { useEffect, useRef, useState, type ReactNode } from "react"
import { usePathname, useSearchParams } from "next/navigation"
import { useQuery } from "@tanstack/react-query"
import { chatGoneToastId, sessionInfoQueryOptions } from "./use-opencode-chat"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { BrowserProvider, type BrowserActivity } from "./browser-session"
import { ChatHeaderContext } from "./chat-context"
import { HistorySkeleton } from "./history-skeleton"
import styles from "./composer.module.css"
import { Skeleton } from "@/components/ui/skeleton"
import { cn } from "@/lib/utils"
import { ArrowLeftIcon, GitBranchIcon } from "lucide-react"
import { AgentAppearanceContext } from "@/components/interior/agent-presence"
import { defaultAgentAppearance } from "@/features/agents/mascots"
import { watchAgentsQueryOptions } from "@/components/agent-readiness"
import { authClient } from "@/lib/auth-client"
import { codingGitOptions, codingThreadOptions } from "@/lib/coding/review"
import { toast } from "sonner"
import { nanoid } from "nanoid"
import { workflowRunPath } from "@/lib/workflow-routes"
import { agentzMetadata } from "@/lib/opencode/metadata"
import { useSessionDeletion } from "./session-deletion"
import { threadStateOptions } from "./thread"
import { sessionDrafts } from "./drafts"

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
  agentName: string
  initialAgents: ChatAgent[]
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
  () => import("@/features/coding/git-actions").then((module) => module.GitActions),
  { ssr: false }
)

const workspaceRailSkeleton = (
  <div
    aria-hidden
    className="hidden w-12 shrink-0 flex-col items-center gap-1 border-l bg-sidebar py-2 lg:flex"
  >
    <Skeleton className="size-8 rounded-lg bg-sidebar-border" />
  </div>
)

const CodingWorkspace = dynamic(
  () => import("@/features/coding/workspace").then((module) => module.CodingWorkspace),
  { ssr: false, loading: () => workspaceRailSkeleton }
)

const Workspace = dynamic(() => import("./workspace").then((module) => module.Workspace), {
  ssr: false,
  loading: () => workspaceRailSkeleton,
})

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

const chatBodySkeleton = (
  <div
    role="status"
    aria-label="Loading chat"
    className="relative flex h-full min-h-0 flex-1 flex-col overflow-hidden"
  >
    <div className="min-h-0 flex-1 overflow-hidden in-data-draft:hidden">
      <div className="w-[calc(100%-var(--browser-preview-right,0px))]">
        <HistorySkeleton />
      </div>
    </div>
    <div className="@container/chat absolute right-[var(--browser-preview-right,0px)] bottom-0 left-0 flex max-h-full min-h-0 flex-col bg-background pb-4 in-data-draft:top-1/2 in-data-draft:bottom-auto in-data-draft:-translate-y-1/2 in-data-draft:pb-0">
      <div className="mx-auto flex min-h-0 w-[calc(100%-1.5rem)] max-w-3xl flex-col gap-6 in-data-browser-beside:mr-3 sm:w-[calc(100%-2.5rem)] sm:in-data-browser-beside:mr-5 @xl/chat:gap-8">
        <div className="hidden h-16 items-center justify-center px-4 in-data-draft:flex @xl/chat:h-9 [@media(max-height:30rem)]:hidden!">
          <Skeleton className="h-6 w-2/3 @xl/chat:h-8" />
        </div>
        <div className={cn(styles.shell, "relative w-full shrink-0")}>
          <div
            className={cn(
              styles.context,
              "hidden h-11 items-center gap-1.5 px-4 in-data-draft:flex sm:px-5"
            )}
          >
            <Skeleton className="size-5 rounded-full bg-border" />
            <Skeleton className="h-3 w-16 bg-border" />
          </div>
          <div
            className={cn(
              styles.host,
              styles.body,
              "grid grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-x-2 rounded-xl px-4 sm:px-5"
            )}
          >
            <Skeleton className="col-span-full mt-1 h-4 w-1/2 self-start bg-border" />
            <Skeleton className="h-4 w-24 max-w-full bg-border @xl/chat:w-36" />
            <div className="col-start-3 flex items-center gap-2">
              <Skeleton className="size-8 rounded-full bg-border" />
              <Skeleton className="size-9 shrink-0 rounded-full bg-border sm:size-8" />
            </div>
          </div>
        </div>
      </div>
    </div>
  </div>
)

const Chat = dynamic(() => import("./chat"), {
  ssr: false,
  loading: () => chatBodySkeleton,
})

export function ChatSkeleton({ draft, coding = false }: { draft: boolean; coding?: boolean }) {
  return (
    <div className="relative flex h-full min-h-0 min-w-0 overflow-hidden">
      <ChatFrame
        bar={
          <>
            <Skeleton className="size-8 shrink-0 rounded-full" />
            <Skeleton className="h-4 w-20 max-w-1/3 min-w-0" />
            <span aria-hidden="true" className="text-sm text-muted-foreground">
              /
            </span>
            <Skeleton className={cn("h-4 min-w-0", draft ? "w-16" : "w-32")} />
          </>
        }
      >
        <div data-draft={draft || undefined} className="contents">
          {chatBodySkeleton}
        </div>
      </ChatFrame>
      {!(coding && draft) && workspaceRailSkeleton}
    </div>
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
  agentName: initialAgentName,
  initialAgents,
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
  const [presenceSlot, setPresenceSlot] = useState<HTMLDivElement | null>(null)
  const [headerActions, setHeaderActions] = useState<HTMLDivElement | null>(null)
  const [previewerOpen, setPreviewerOpen] = useState(false)
  const [browserActivity, setBrowserActivity] = useState<BrowserActivity>()
  const sessionStarter = useRef<() => Promise<string>>(null)
  const { data: actor, isPending: actorPending } = authClient.useSession()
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
  const sessionRoute = target[1] === "sessions"
  const agentName =
    sessionRoute && target[0]
      ? decodeURIComponent(target[0])
      : (search.get("agent") ?? initialAgentName)
  const { data: agents = initialAgents } = useQuery({
    ...watchAgentsQueryOptions(workspaceId),
    placeholderData: undefined,
    select: (items) =>
      items.filter((item) => item.capabilities.use || (sessionRoute && item.name === agentName)),
  })
  const agent = agents.find((agent) => agent.name === agentName)
  const appearance = agent ? (agent.appearance ?? defaultAgentAppearance) : null
  const coding = initialThread !== undefined || createSession !== undefined
  const draftKey = search.get("draft")
  const [placeholderId] = useState(nanoid)
  const activeDraftId = draftId ?? draftKey ?? placeholderId
  const draftPath = initialDraftPath ?? `${workspacePath}/sessions/new`
  let routeSessionId: string | undefined
  if (pathname !== draftPath)
    routeSessionId = sessionRoute && target[2] ? decodeURIComponent(target[2]) : sessionId
  // Soft navigations preserve client trees in this app, so the chat subtree
  // must remount when the logical session target changes. Promoting a new chat
  // keeps its key because the live stream belongs to the session just created.
  const routeChatKey = `${agentName}:${routeSessionId ?? `new:${activeDraftId}`}`
  const sessionPath = (id: string) =>
    `${workspacePath}/agents/${encodeURIComponent(agentName)}/sessions/${encodeURIComponent(id)}`
  const activePromotion =
    promotedSession &&
    (pathname === sessionPath(promotedSession.sessionId) ||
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
  const userID = actor?.user.id
  // Only a direct visit to a saved draft can race the initial IndexedDB read.
  const [restoreId, setRestoreId] = useState(!coding && !activeSessionId ? draftKey : null)
  const restoring =
    restoreId === activeDraftId &&
    !activeSessionId &&
    (actorPending || (userID && !sessionDrafts.get(`${userID}:${workspaceId}`, activeDraftId)))
  useEffect(() => {
    if (!userID || coding) return
    const scope = activeSessionId
      ? `${userID}:${workspaceId}:${agentName}:${activeSessionId}`
      : `${userID}:${workspaceId}`
    let current = true
    const ready = () => {
      if (current) setRestoreId(null)
    }
    // The composer handles storage errors and still allows typing.
    void sessionDrafts.load(scope).then(ready, ready)
    return () => {
      current = false
    }
  }, [activeSessionId, agentName, coding, userID, workspaceId])
  const deletion = useSessionDeletion(workspaceId, agentName, activeSessionId)
  // The Agent's own copy is current, but only the gateway answers while it sleeps.
  const sessionInfo = useQuery({
    ...sessionInfoQueryOptions(agentName, workspaceId, activeSessionId ?? ""),
    enabled: Boolean(activeSessionId) && agent?.status === "IDLE" && !deletion,
    select: (session) => {
      if (!session) return null
      const { "agentz.dev/workflow": workflow, "agentz.dev/workflow-run": run } =
        agentzMetadata.parse(session.metadata)
      const workflowRun = workflow && run ? { workflow, run } : undefined
      return { title: session.title, workflowRun }
    },
  })
  const workflowRun = sessionInfo.data?.workflowRun
  const savedTitle = useQuery({
    ...threadStateOptions(workspaceId, agentName, activeSessionId ?? "", actor?.user.id ?? ""),
    enabled: Boolean(activeSessionId && actor) && sessionInfo.data !== null && !deletion,
    select: (state) => state && state.title,
  })

  const gone =
    (sessionInfo.data === null && !sessionInfo.isFetching) ||
    (savedTitle.data === null && !savedTitle.isFetching)
  useEffect(() => {
    if (!activeSessionId || !gone || deletion === "deleting") return
    const id = chatGoneToastId(workspaceId, agentName, activeSessionId)
    if (!deletion) toast("This chat is no longer available", { id })
    router.replace(
      `${workspacePath}/sessions/new?${new URLSearchParams({ agent: agentName, draft: nanoid() })}`,
      { showProgress: false }
    )
  }, [activeSessionId, agentName, deletion, router, gone, workspaceId, workspacePath])

  const chatTitle = activeSessionId
    ? (sessionInfo.data?.title ??
      savedTitle.data ??
      (activeSessionId === sessionId ? title : "Chat"))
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
  // GitActions owns fetching. Both branch labels observe the same status.
  const gitStatus = useQuery({
    ...codingGitOptions(workspaceId, codingThread?.worktree.id, actor?.user.id),
    enabled: false,
  })
  const branch = gitStatus.data?.branch ?? codingThread?.worktree.branch

  return (
    <AgentAppearanceContext value={appearance}>
      <ChatHeaderContext value={headerActions}>
        <BrowserProvider
          key={chatKey}
          agentName={agentName}
          workspaceId={workspaceId}
          sessionId={activeSessionId}
          coding={coding}
          activity={browserActivity}
          startSession={async () => {
            if (!sessionStarter.current) throw new Error("Chat is still loading")
            return sessionStarter.current()
          }}
        >
          <div data-chat-workspace className="relative flex h-full min-h-0 min-w-0 overflow-hidden">
            <div className="flex min-h-0 min-w-0 flex-1 flex-col has-[+aside[data-overlay]]:invisible">
              <ChatTopBar>
                <div
                  ref={setPresenceSlot}
                  className="flex size-8 shrink-0 items-center empty:rounded-full empty:bg-muted"
                />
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
                <span aria-hidden="true" className="text-sm text-muted-foreground">
                  /
                </span>
                <h1 className="min-w-0 truncate text-sm font-semibold">{chatTitle}</h1>
                <div className="ml-auto flex shrink-0 items-center gap-1">
                  <div ref={setHeaderActions} className="flex empty:hidden" />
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
                  {restoring ? (
                    chatBodySkeleton
                  ) : (
                    <Chat
                      key={chatKey}
                      presenceSlot={presenceSlot}
                      sessionStarter={sessionStarter}
                      onBrowserActivity={setBrowserActivity}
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
                      agents={agents}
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

                        window.history.replaceState(null, "", sessionPath(id))
                      }}
                      promptMobile={previewerOpen}
                      navigationPending={
                        activePromotion !== undefined &&
                        routeSessionId !== activePromotion.sessionId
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
                  )}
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
            {!codingThread ? (
              <Workspace
                key={chatKey}
                agentName={agentName}
                files={!coding}
                onPreviewerOpenChange={setPreviewerOpen}
                sessionId={activeSessionId}
                workspaceId={workspaceId}
              />
            ) : null}
          </div>
        </BrowserProvider>
      </ChatHeaderContext>
    </AgentAppearanceContext>
  )
}
