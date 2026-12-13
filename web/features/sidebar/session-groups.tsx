import { Collapsible as CollapsiblePrimitive } from "radix-ui"
import { LoadingButton } from "@/components/interior/loading-button"
import type { Route } from "next"
import { useRouter } from "@bprogress/next/app"
import { GitHubIcon } from "@/components/brand-icons"
import { infiniteQueryOptions, useInfiniteQuery } from "@tanstack/react-query"
import {
  CalendarDays,
  ChevronDown,
  ChevronRight,
  CirclePause,
  Pencil,
  LoaderCircle,
  Plus,
  RotateCcw,
  Trash2,
  CircleAlert,
} from "lucide-react"
import { nanoid } from "nanoid"
import { use, useState } from "react"
import type { ProjectActions } from "@/features/coding/projects"
import { useHasVisibleChat } from "@/features/chat/display"
import { Button } from "@/components/ui/button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { AlertDescription, Alert } from "@/components/ui/alert"
import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuGroup,
  ContextMenuItem,
  ContextMenuTrigger,
} from "@/components/ui/context-menu"
import { SessionCardSkeleton } from "./session-skeleton"
import { Skeleton } from "@/components/ui/skeleton"
import { SidebarMenuSub, SidebarMenuSubItem } from "@/components/ui/sidebar"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { cn } from "@/lib/utils"
import {
  listChatSessions,
  type CodingProject,
  type ChatSessionGroup,
  type ChatSessionPreference,
  type Agent,
} from "@/lib/gateway/client"
import { chatSessionKeys, chatSessionsOptions, SessionContext } from "./session-queries"
import { useSessionListMotion } from "./use-session-list-motion"
import { AgentBadge } from "./session-indicators"
import { SessionCard } from "./session-card"

export function SessionShelf({
  agents,
  count,
  shelf,
  preferences,
  search,
  path,
}: {
  agents: ReadonlyMap<string, Agent>
  shelf: "snoozed" | "archived"
  count: number
  preferences: ChatSessionPreference
  search: string
  path: string
}) {
  const { userId, workspaceId, workspacePath } = use(SessionContext)!
  const [open, setOpen] = useState(false)
  const pages = useInfiniteQuery({
    ...chatSessionsOptions(
      workspaceId,
      { ...preferences, group_by: "none" },
      search,
      "",
      undefined,
      undefined,
      userId,
      shelf
    ),
    enabled: open && count > 0,
  })
  const sessions = pages.data?.pages.flatMap((page) => page.sessions) ?? []
  const list = useSessionListMotion(
    sessions.map((session) => `${session.agent_name}:${session.session_id}`).join("\0"),
    open && !pages.isPending,
    "above"
  )
  const label = shelf === "snoozed" ? "Snoozed" : "Archived"
  return count > 0 ? (
    <div key={shelf} className="animate-in duration-150 ease-out fade-in-0">
      <Collapsible open={open} onOpenChange={setOpen}>
        <CollapsibleTrigger className="flex h-9 w-full items-center gap-2 rounded-md px-(--sidebar-row-content-inset) text-left text-sm font-medium text-sidebar-muted-foreground outline-none hover:text-sidebar-foreground focus-visible:ring-2 focus-visible:ring-sidebar-ring focus-visible:ring-inset">
          <span className="flex-1">{label}</span>
          <span className="font-normal tabular-nums">{count}</span>
          <ChevronDown
            aria-hidden
            className={cn("size-3 shrink-0 transition-transform", !open && "-rotate-90")}
          />
        </CollapsibleTrigger>
        <CollapsiblePrimitive.Content
          data-slot="collapsible-content"
          className="overflow-hidden duration-150 motion-safe:data-[state=closed]:animate-collapsible-up motion-safe:data-[state=open]:animate-collapsible-down"
        >
          {pages.isPending ? (
            <ul aria-label="Loading sessions" className="flex min-w-0 flex-col gap-0.5">
              {Array.from({ length: Math.min(count, 10) }, (_, index) => (
                <SessionCardSkeleton key={index} showAgent={false} coding={false} compact />
              ))}
            </ul>
          ) : null}
          {pages.isError ? (
            <Alert className="px-2 py-3" variant="destructive">
              <CircleAlert aria-hidden="true" />
              <AlertDescription>Could not load {label.toLowerCase()}</AlertDescription>
            </Alert>
          ) : null}
          {count > 0 && !pages.isFetching && !pages.isError && sessions.length === 0 ? (
            <p className="px-2 py-3 text-xs text-sidebar-muted-foreground">
              No {label.toLowerCase()} chats
            </p>
          ) : null}
          <ul ref={list} className="relative flex min-w-0 flex-col gap-0.5">
            {sessions.map((session) => (
              <SessionCard
                key={`${session.agent_name}:${session.session_id}`}
                active={
                  path ===
                  `${workspacePath}/agents/${encodeURIComponent(session.agent_name)}/sessions/${encodeURIComponent(session.session_id)}`
                }
                compact
                agent={agents.get(session.agent_name)}
                session={session}
              />
            ))}
          </ul>
          {pages.isPending && count > 10 ? (
            <div aria-hidden className="flex h-7 items-center justify-center">
              <Skeleton className="h-3 w-16 bg-sidebar-border" />
            </div>
          ) : null}
          {pages.hasNextPage ? (
            <LoadingButton
              pending={pages.isFetchingNextPage}
              size="sm"
              variant="ghost"
              className="w-full"
              onClick={() => void pages.fetchNextPage()}
            >
              Load more
            </LoadingButton>
          ) : null}
        </CollapsiblePrimitive.Content>
      </Collapsible>
    </div>
  ) : null
}

export function SessionGroup({
  onNewChat,
  projectActions,
  activeAgentName,
  activeSessionId,
  agents,
  group,
  onOpenChange,
  open,
  path,
  preferences,
  search,
  timeZone,
}: {
  onNewChat: (project: CodingProject) => Promise<void>
  projectActions?: ProjectActions
  activeAgentName: string | undefined
  activeSessionId: string | undefined
  agents: ReadonlyMap<string, Agent>
  group: ChatSessionGroup
  onOpenChange: (open: boolean) => void
  open: boolean
  path: string
  preferences: ChatSessionPreference
  search: string
  timeZone: string
}) {
  const { userId, workspaceId, workspaceType, workspacePath } = use(SessionContext)!
  const router = useRouter()
  const hasVisibleChat = useHasVisibleChat()
  const expanded = open || search !== ""
  const agentName = group.agent_name
  const pages = useInfiniteQuery(
    infiniteQueryOptions({
      queryKey: [
        ...chatSessionKeys.group(
          workspaceId,
          preferences,
          group.key,
          search,
          timeZone,
          activeAgentName,
          activeSessionId
        ),
        userId,
      ],
      initialPageParam: undefined,
      queryFn: async ({
        pageParam,
        signal,
      }: {
        pageParam: string | undefined
        signal: AbortSignal
      }) => {
        const result = await listChatSessions({
          baseUrl: await getGatewayBaseURL(),
          headers: { "X-AgentZ-Workspace-ID": workspaceId },
          query: {
            active_agent_name: activeAgentName,
            active_session_id: activeSessionId,
            agent_name: preferences.agent_name ?? undefined,
            group_by: preferences.group_by,
            group_key: group.key,
            include_filter_options: false,
            include_workflow_runs: preferences.include_workflow_runs,
            limit: pageParam ? 25 : 10,
            page_token: pageParam,
            participant_user_id: preferences.participant_user_ids,
            search: search || undefined,
            time_zone: preferences.group_by === "date" ? timeZone : undefined,
          },
          signal,
        })
        if (result.error) throw result.error
        const [page] = result.data.groups
        if (!page) throw new Error("Gateway omitted the requested chat group")
        return page
      },
      getNextPageParam: (page) => (page.has_next_page ? page.next_page_token : undefined),
      enabled: expanded,
      initialData:
        search !== "" && !group.project ? { pages: [group], pageParams: [undefined] } : undefined,
      staleTime: Infinity,
    })
  )
  const sessions = pages.data?.pages.flatMap((page) => page.sessions) ?? []
  const list = useSessionListMotion(
    sessions.map((session) => `${session.agent_name}:${session.session_id}`).join("\0"),
    expanded && !pages.isPending
  )

  return (
    <Collapsible className="group/chat-group" onOpenChange={onOpenChange} open={expanded}>
      <ContextMenu>
        <ContextMenuTrigger asChild disabled={!group.project}>
          <div className="relative flex h-8 items-center rounded-md transition-colors hover:bg-sidebar-accent">
            <CollapsibleTrigger asChild>
              <button
                aria-label={`${expanded ? "Collapse" : "Expand"} ${group.label}`}
                className="flex h-full min-w-0 flex-1 items-center gap-2 rounded-md px-(--sidebar-row-content-inset) text-sm font-medium text-sidebar-muted-foreground outline-none hover:text-sidebar-accent-foreground focus-visible:ring-2 focus-visible:ring-sidebar-ring focus-visible:ring-inset"
                type="button"
              >
                {group.project ? (
                  <>
                    <GitHubIcon aria-hidden="true" className="size-4 shrink-0" />
                  </>
                ) : null}
                {group.group_by === "agent" && agentName ? (
                  <AgentBadge agent={agents.get(agentName)} />
                ) : null}
                {group.group_by === "date" ? (
                  <CalendarDays aria-hidden="true" className="size-4 shrink-0" />
                ) : null}
                {group.status === "busy" ? (
                  <LoaderCircle
                    aria-hidden="true"
                    className="size-4 shrink-0 text-primary motion-safe:animate-spin"
                  />
                ) : null}
                {group.status === "retry" ? (
                  <RotateCcw aria-hidden="true" className="size-4 shrink-0 text-destructive" />
                ) : null}
                {group.status === "idle" ? (
                  <CirclePause aria-hidden="true" className="size-4 shrink-0 text-primary" />
                ) : null}
                <span className="min-w-0 flex-1 truncate text-left">{group.label}</span>
                <ChevronRight
                  aria-hidden="true"
                  className="size-4 shrink-0 transition-transform duration-200 group-data-[state=open]/chat-group:rotate-90"
                />
              </button>
            </CollapsibleTrigger>
            {group.project ? (
              <>
                <Button
                  aria-label={`New chat in ${group.label}`}
                  title={`New chat in ${group.label}`}
                  variant="ghost"
                  size="icon-sm"
                  className="size-7 shrink-0"
                  onClick={() => {
                    if (group.project) void onNewChat(group.project)
                  }}
                >
                  <Plus className="size-3.5" />
                </Button>
              </>
            ) : null}
            {agentName ? (
              <Button
                aria-label={`New chat with ${agentName}`}
                className="mr-1 size-7 shrink-0 text-sidebar-muted-foreground hover:text-sidebar-accent-foreground"
                onClick={() => {
                  const query = new URLSearchParams({ agent: agentName, draft: nanoid() })
                  const path = `${workspacePath}/sessions/new?${query}` as Route
                  if (hasVisibleChat()) {
                    window.history.pushState(null, "", path)
                    return
                  }
                  router.push(path, { showProgress: false })
                }}
                size="icon-sm"
                variant="ghost"
              >
                <Plus aria-hidden="true" />
              </Button>
            ) : null}
          </div>
        </ContextMenuTrigger>
        {group.project ? (
          <ContextMenuContent>
            <ContextMenuGroup>
              <ContextMenuItem
                onSelect={() => {
                  if (group.project) projectActions?.manage(group.project, "rename")
                }}
              >
                <Pencil />
                Rename project
              </ContextMenuItem>
              <ContextMenuItem
                variant="destructive"
                onSelect={() => {
                  if (group.project) projectActions?.manage(group.project, "delete")
                }}
              >
                <Trash2 />
                Delete project
              </ContextMenuItem>
            </ContextMenuGroup>
          </ContextMenuContent>
        ) : null}
      </ContextMenu>
      <CollapsibleContent aria-busy={pages.isPending || pages.isFetchingNextPage}>
        {pages.isPending ? (
          <span className="sr-only" role="status">
            Loading chats in {group.label}
          </span>
        ) : null}
        <SidebarMenuSub
          ref={list}
          className="relative mx-1.5 translate-x-0 gap-0.5 px-1.5 py-0 [&>li]:relative [&>li]:before:absolute [&>li]:before:top-1/2 [&>li]:before:right-full [&>li]:before:w-1.5 [&>li]:before:border-t [&>li]:before:border-sidebar-border [&>li:last-child]:after:absolute [&>li:last-child]:after:top-1/2 [&>li:last-child]:after:right-[calc(100%+0.375rem)] [&>li:last-child]:after:bottom-0 [&>li:last-child]:after:w-px [&>li:last-child]:after:bg-sidebar"
        >
          {pages.isError ? (
            <SidebarMenuSubItem>
              <Alert variant="destructive" className="px-2 py-3">
                <CircleAlert aria-hidden="true" />
                <AlertDescription>Could not load chats</AlertDescription>
              </Alert>
            </SidebarMenuSubItem>
          ) : null}
          {!pages.isPending && !pages.isError && sessions.length === 0 ? (
            <SidebarMenuSubItem>
              <p className="px-2 py-3 text-sm text-sidebar-muted-foreground">
                {search ? "No matching chats" : "No other chats"}
              </p>
            </SidebarMenuSubItem>
          ) : null}
          {sessions.map((session) => (
            <SessionCard
              key={`${session.agent_name}:${session.session_id}`}
              active={
                path ===
                `${workspacePath}/agents/${encodeURIComponent(session.agent_name)}/sessions/${encodeURIComponent(session.session_id)}`
              }
              agent={group.group_by === "agent" ? undefined : agents.get(session.agent_name)}
              session={session}
              showAgent={group.group_by !== "agent"}
            />
          ))}
          {pages.isPending
            ? Array.from({ length: 2 }, (_, index) => (
                <SessionCardSkeleton
                  key={`group-session-${index}`}
                  showAgent={group.group_by !== "agent"}
                  coding={workspaceType === "coding"}
                />
              ))
            : null}
          {pages.isFetchingNextPage
            ? Array.from({ length: 2 }, (_, index) => (
                <SessionCardSkeleton
                  key={`next-group-session-${index}`}
                  showAgent={group.group_by !== "agent"}
                  coding={workspaceType === "coding"}
                />
              ))
            : null}
          {pages.hasNextPage ? (
            <SidebarMenuSubItem>
              <LoadingButton
                pending={pages.isFetchingNextPage}
                className="w-full text-sidebar-muted-foreground hover:bg-sidebar-accent hover:text-sidebar-accent-foreground focus-visible:bg-sidebar-accent focus-visible:text-sidebar-accent-foreground"
                onClick={() => void pages.fetchNextPage()}
                size="sm"
                variant="ghost"
              >
                <ChevronDown data-icon="inline-start" />
                Load more
              </LoadingButton>
            </SidebarMenuSubItem>
          ) : null}
        </SidebarMenuSub>
        {pages.isFetchingNextPage ? (
          <span className="sr-only" role="status">
            Loading more chats in {group.label}
          </span>
        ) : null}
      </CollapsibleContent>
    </Collapsible>
  )
}

// Measure rows only on order changes and animate native transforms.
