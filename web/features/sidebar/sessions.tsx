"use client"

import { LoadMore } from "@/components/interior/load-more"
import { LoadingButton } from "@/components/interior/loading-button"
import type { Route } from "next"
import Link from "next/link"
import dynamic from "next/dynamic"
import {
  ChevronDown,
  Search,
  Trash2,
  Pin,
  Users,
  X,
  CircleAlert,
  Info,
  TriangleAlert,
} from "lucide-react"
import { useMemo } from "react"
import { toast } from "sonner"
import type { ProjectActions } from "@/features/coding/projects"
import { SessionAgentIcon } from "./session-indicators"
import { Button } from "@/components/ui/button"
import { AlertDescription, Alert } from "@/components/ui/alert"
import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuTrigger,
} from "@/components/ui/context-menu"
import { NavSessionsSkeleton, SessionListSkeleton, SessionCardSkeleton } from "./session-skeleton"
import { Input } from "@/components/ui/input"
import { cn } from "@/lib/utils"
import { SessionToolbar } from "./session-toolbar"
import { type NavSessionsProps, SessionContext } from "./session-queries"
import { useSessionList } from "./use-session-list"
import { SessionShelf, SessionGroup } from "./session-groups"
import { SessionCard } from "./session-card"

const Projects = dynamic(
  () => import("@/features/coding/projects").then((module) => module.Projects),
  { loading: () => <NavSessionsSkeleton groupBy="project" coding /> }
)
const ProjectPicker = dynamic(
  () => import("@/features/coding/projects").then((module) => module.ProjectPicker),
  { loading: () => null }
)

export function NavSessions(props: NavSessionsProps) {
  const { userId, workspaceId, workspaceType, workspacePath } = props
  const scope = useMemo(
    () => ({ userId, workspaceId, workspaceType, workspacePath }),
    [userId, workspaceId, workspaceType, workspacePath]
  )
  return (
    <SessionContext value={scope}>
      <SessionList {...props} />
    </SessionContext>
  )
}
function SessionList(props: NavSessionsProps) {
  const { agents, workspaceType, workspacePath, workspaceId } = props
  if (workspaceType !== "coding") return <NavSessionsContent {...props} />
  return (
    <Projects
      projects={[]}
      agentNames={(agents.agents ?? [])
        .filter((agent) => agent.capabilities.use)
        .map((agent) => agent.name)}
      workspaceId={workspaceId}
      workspacePath={workspacePath}
    >
      {(actions) => <NavSessionsContent {...props} projectActions={actions} />}
    </Projects>
  )
}
function NavSessionsContent(props: NavSessionsProps & { projectActions?: ProjectActions }) {
  const { toolbar, results } = useSessionList(props)
  const {
    projectActions,
    workspaceType,
    workspacePath,
    hasVisibleChat,
    path,
    query,
    setOpenMobile,
    drafts,
    discardDraft,
    pickingProject,
    setPickingProject,
    searchOpen,
    setSearchOpen,
    searchText,
    setSearchText,
    setSearch,
    timeZone,
    groupExpansion,
    setGroupExpansion,
    expansionKey,
    projectExpansion,
    searchInput,
    searchTrigger,
    searchLength,
    activeAgentName,
    activeSessionId,
    querySearch,
    preferences,
    projects,
    availableAgents,
    sessions,
    pinned,
    pinnedSessions,
    activePinned,
    pinnedList,
    rows,
    groups,
    searchTooShort,
    searchTooLong,
    searchInvalid,
    searchSettling,
    emptyMessage,
    list,
    newProjectChat,
  } = results
  const agents = useMemo(
    () => new Map(availableAgents.map((agent) => [agent.name, agent])),
    [availableAgents]
  )
  if (!drafts)
    return (
      <div className="flex min-h-48 flex-1 flex-col">
        <SessionToolbar {...toolbar} />
        <div className="overflow-hidden px-(--sidebar-content-inset)">
          <SessionListSkeleton groupBy={preferences.group_by} coding={workspaceType === "coding"} />
        </div>
      </div>
    )
  const closeSearch = () => {
    setSearchOpen(false)
    setSearchText("")
    setSearch("")
    searchTrigger.current?.focus({ preventScroll: true })
  }
  return (
    <div className="flex min-h-48 flex-1 flex-col">
      <SessionToolbar {...toolbar} />
      <div className="flex min-h-0 flex-1 flex-col overflow-y-auto overscroll-contain">
        {searchOpen ? (
          <div className="relative animate-in px-(--sidebar-content-inset) pb-1 duration-200 fade-in-0 slide-in-from-top-1">
            <Search
              aria-hidden="true"
              className="absolute top-2 left-[calc(var(--sidebar-content-inset)+0.625rem)] size-4 text-sidebar-muted-foreground"
            />
            <Input
              aria-controls="chat-session-results"
              aria-label="Search chat titles"
              className="h-8 border-sidebar-border bg-sidebar-control-surface pr-8 pl-8"
              onChange={(event) => setSearchText(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === "Escape") closeSearch()
              }}
              placeholder="Search chats"
              ref={searchInput}
              value={searchText}
            />
            <Button
              aria-label="Clear search"
              className="absolute top-0 right-(--sidebar-content-inset) size-8 text-sidebar-muted-foreground hover:text-sidebar-accent-foreground"
              onClick={closeSearch}
              size="icon-sm"
              variant="ghost"
            >
              <X aria-hidden="true" />
            </Button>
          </div>
        ) : null}
        {drafts.length > 0 ? (
          <ul
            aria-label="Unsent drafts"
            className="mx-(--sidebar-content-inset) mb-2 flex shrink-0 flex-col gap-0.5 border-b border-sidebar-border pb-2"
          >
            {drafts.map((draft) => {
              const label =
                draft.message.text.trim().split("\n", 1)[0] ||
                `${draft.message.files.length} attachment${draft.message.files.length === 1 ? "" : "s"}`
              return (
                <ContextMenu key={draft.id}>
                  <ContextMenuTrigger asChild>
                    <li
                      className={cn(
                        "group/draft relative list-none rounded-lg py-0.5 transition-colors",
                        query.get("draft") === draft.id
                          ? "bg-sidebar-accent"
                          : "focus-within:bg-sidebar-accent hover:bg-sidebar-accent data-[state=open]:bg-sidebar-accent"
                      )}
                    >
                      <Link
                        prefetch={false}
                        aria-label={`Open unsent draft: ${label}`}
                        aria-current={query.get("draft") === draft.id ? "page" : undefined}
                        className="flex min-h-16 min-w-0 flex-col justify-center rounded-[inherit] px-(--sidebar-row-content-inset) py-(--sidebar-content-inset) pr-8 outline-none focus-visible:ring-2 focus-visible:ring-sidebar-ring focus-visible:ring-inset"
                        onClick={(event) => {
                          if (
                            event.button ||
                            event.metaKey ||
                            event.ctrlKey ||
                            event.shiftKey ||
                            event.altKey
                          )
                            return
                          if (!hasVisibleChat()) return
                          event.preventDefault()
                          setOpenMobile(false)
                          window.history.pushState(null, "", event.currentTarget.href)
                        }}
                        href={
                          `${workspacePath}/sessions/new?${new URLSearchParams({ agent: draft.agentName, draft: draft.id, ...(draft.projectId ? { project: draft.projectId } : {}) })}` as Route
                        }
                      >
                        <span className="flex h-5 items-center gap-1.5 text-xs text-sidebar-muted-foreground">
                          <span className="font-medium text-primary">
                            {draft.submission ? "Sending" : "Draft"}
                          </span>
                          {draft.agentName ? (
                            <SessionAgentIcon agent={agents.get(draft.agentName)} />
                          ) : null}
                          <span className="truncate font-medium">
                            {projects.data?.find((project) => project.id === draft.projectId)
                              ?.name ?? draft.agentName}
                          </span>
                        </span>
                        <span className="mt-0.5 block truncate text-sm leading-6 font-medium text-sidebar-foreground">
                          {label}
                        </span>
                      </Link>
                      <Button
                        size="icon-sm"
                        variant="ghost"
                        className="absolute top-1 right-1 opacity-0 group-focus-within/draft:opacity-100 group-hover/draft:opacity-100 [@media(hover:none)]:opacity-100"
                        aria-label="Discard draft"
                        disabled={Boolean(draft.submission)}
                        onClick={() => discardDraft(draft)}
                      >
                        <X className="size-3.5" />
                      </Button>
                    </li>
                  </ContextMenuTrigger>
                  <ContextMenuContent>
                    <ContextMenuItem
                      variant="destructive"
                      disabled={Boolean(draft.submission)}
                      onSelect={() => discardDraft(draft)}
                    >
                      <Trash2 /> Discard draft
                    </ContextMenuItem>
                  </ContextMenuContent>
                </ContextMenu>
              )
            })}
          </ul>
        ) : null}
        {pinnedSessions.length > 0 || pinned.isError ? (
          <section
            aria-label="Pinned chats"
            className="mx-(--sidebar-content-inset) mb-2 shrink-0 border-b border-sidebar-border pb-2"
          >
            <div className="flex h-8 items-center gap-2 px-(--sidebar-row-content-inset) text-xs font-medium text-sidebar-muted-foreground">
              <Pin aria-hidden className="size-3.5" />
              Pinned
            </div>
            {pinned.isError ? (
              <Alert className="px-2 py-3" variant="destructive">
                <CircleAlert aria-hidden="true" />
                <AlertDescription>
                  Could not load pinned chats.{" "}
                  <Button variant="link" size="sm" onClick={() => void pinned.refetch()}>
                    Retry
                  </Button>
                </AlertDescription>
              </Alert>
            ) : null}
            <ul ref={pinnedList} className="relative flex min-w-0 flex-col gap-0.5">
              {pinnedSessions.map((session) => (
                <SessionCard
                  key={`${session.agent_name}:${session.session_id}`}
                  agent={agents.get(session.agent_name)}
                  session={session}
                  active={
                    activeAgentName === session.agent_name && activeSessionId === session.session_id
                  }
                />
              ))}
            </ul>
            {pinned.hasNextPage ? (
              <LoadingButton
                variant="ghost"
                size="sm"
                className="w-full"
                pending={pinned.isFetchingNextPage}
                onClick={() => void pinned.fetchNextPage()}
              >
                Load more pinned chats
              </LoadingButton>
            ) : null}
          </section>
        ) : null}

        <div
          aria-busy={
            !searchInvalid &&
            (sessions.isPending ||
              searchSettling ||
              sessions.isPlaceholderData ||
              sessions.isFetchingNextPage)
          }
          inert={searchSettling || sessions.isPlaceholderData}
          className="shrink-0 px-(--sidebar-content-inset) pb-2"
          id="chat-session-results"
        >
          {searchTooShort ? (
            <Alert variant="info" className="px-2 py-3">
              <Info aria-hidden="true" />
              <AlertDescription>Type at least 3 characters</AlertDescription>
            </Alert>
          ) : null}
          {searchTooLong ? (
            <Alert variant="warning" className="px-2 py-3">
              <TriangleAlert aria-hidden="true" />
              <AlertDescription>Search cannot exceed 200 characters</AlertDescription>
            </Alert>
          ) : null}
          {!searchInvalid && sessions.isPending ? (
            <SessionListSkeleton
              groupBy={preferences.group_by}
              searching={searchLength >= 3}
              coding={workspaceType === "coding"}
            />
          ) : null}
          {!searchInvalid && !sessions.isPending && !searchSettling && sessions.isError ? (
            <Alert variant="destructive" className="px-1 py-3">
              <CircleAlert aria-hidden="true" />
              <AlertDescription>Could not load chats</AlertDescription>
            </Alert>
          ) : null}
          <ul ref={list} className="relative flex min-w-0 flex-col gap-0.5">
            {preferences.group_by === "none" && !searchInvalid
              ? rows.map((session) => (
                  <SessionCard
                    key={`${session.agent_name}:${session.session_id}`}
                    active={
                      path ===
                      `${workspacePath}/agents/${encodeURIComponent(session.agent_name)}/sessions/${encodeURIComponent(session.session_id)}`
                    }
                    agent={agents.get(session.agent_name)}
                    session={session}
                  />
                ))
              : null}
            {preferences.group_by === "none" && !searchInvalid && sessions.isFetchingNextPage
              ? Array.from({ length: 2 }, (_, index) => (
                  <SessionCardSkeleton
                    key={`next-session-${index}`}
                    showAgent
                    coding={workspaceType === "coding"}
                  />
                ))
              : null}
          </ul>
          {preferences.group_by === "none" && !searchInvalid && sessions.isFetchingNextPage ? (
            <span className="sr-only" role="status">
              Loading more chats
            </span>
          ) : null}
          {preferences.group_by !== "none" && !searchInvalid
            ? groups.map((group) => (
                <SessionGroup
                  onNewChat={newProjectChat}
                  projectActions={projectActions}
                  activeAgentName={activeAgentName}
                  activeSessionId={activeSessionId}
                  agents={agents}
                  group={group}
                  key={group.key}
                  onOpenChange={(open) => {
                    if (querySearch !== "") return
                    if (group.project) {
                      try {
                        window.localStorage.setItem(
                          expansionKey,
                          JSON.stringify({ ...projectExpansion, [group.project.id]: open })
                        )
                        window.dispatchEvent(new StorageEvent("storage", { key: expansionKey }))
                      } catch {
                        toast.error("Could not remember expanded projects")
                      }
                      return
                    }
                    setGroupExpansion((current) => {
                      const next = new Map(current)
                      next.set(`${group.group_by}:${group.key}`, open)
                      return next
                    })
                  }}
                  open={
                    group.project
                      ? (projectExpansion[group.project.id] ??
                        ((group.contains_active && !activePinned) ||
                          query.get("project") === group.project.id))
                      : (groupExpansion.get(`${group.group_by}:${group.key}`) ??
                        (group.contains_active && !activePinned))
                  }
                  path={path}
                  preferences={preferences}
                  search={sessions.data?.pages[0]?.search ?? ""}
                  timeZone={timeZone}
                />
              ))
            : null}
          {!searchInvalid &&
          !sessions.isPending &&
          !sessions.isError &&
          !pinned.isPending &&
          !pinned.isError &&
          pinnedSessions.length === 0 &&
          drafts.length === 0 &&
          (preferences.group_by === "none" ? rows.length === 0 : groups.length === 0) ? (
            <div className="px-2 py-8 text-center text-sm text-sidebar-muted-foreground">
              <Users className="mx-auto mb-2 size-5 opacity-60" aria-hidden="true" />
              {emptyMessage}
            </div>
          ) : null}
          {preferences.group_by === "none" &&
          !searchInvalid &&
          (sessions.hasNextPage ||
            (sessions.isPlaceholderData && sessions.data?.pages.at(-1)?.has_next_page)) ? (
            <LoadMore
              disabled={searchSettling || sessions.isPlaceholderData}
              pending={sessions.isFetchingNextPage}
              className="mt-2 w-full text-sidebar-muted-foreground hover:bg-sidebar-accent hover:text-sidebar-accent-foreground focus-visible:bg-sidebar-accent focus-visible:text-sidebar-accent-foreground"
              onClick={() => void sessions.fetchNextPage()}
              size="sm"
              variant="ghost"
            >
              <ChevronDown />
              Load more
            </LoadMore>
          ) : null}
        </div>
        <div data-session-shelves className="mt-auto shrink-0 px-(--sidebar-content-inset) pt-2">
          {(["snoozed", "archived"] as const).map((shelf) => (
            <SessionShelf
              key={shelf}
              count={
                (shelf === "snoozed"
                  ? sessions.data?.pages[0]?.snoozed_count
                  : sessions.data?.pages[0]?.archived_count) ?? 0
              }
              shelf={shelf}
              agents={agents}
              preferences={preferences}
              search={querySearch}
              path={path}
            />
          ))}
        </div>
      </div>
      {workspaceType === "coding" && pickingProject ? (
        <ProjectPicker
          onOpenChange={setPickingProject}
          onSelect={newProjectChat}
          projects={projects.data ?? []}
          workspacePath={workspacePath}
        />
      ) : null}
    </div>
  )
}
