import type { Route } from "next"
import Link from "next/link"
import dynamic from "next/dynamic"
import { replaceEqualDeep } from "@tanstack/react-query"
import {
  Archive,
  ArchiveRestore,
  Copy,
  AlarmClock,
  AlarmClockOff,
  CalendarClock,
  MoreHorizontal,
  Pencil,
  Trash2,
  Pin,
  PinOff,
  LockKeyhole,
  LockKeyholeOpen,
} from "lucide-react"
import { memo, use, type MouseEvent } from "react"
import { toast } from "sonner"
import { useHasVisibleChat } from "@/features/chat/display"
import { watchAgentsQueryOptions } from "@/components/agent-readiness"
import { Button } from "@/components/ui/button"
import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuGroup,
  ContextMenuItem,
  ContextMenuSub,
  ContextMenuSubContent,
  ContextMenuSubTrigger,
  ContextMenuTrigger,
} from "@/components/ui/context-menu"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { PresenceAvatars } from "@/components/interior/presence-avatars"
import { sessionDeletion } from "@/features/chat/session-deletion"
import {
  sessionInfoQueryOptions,
  sessionMessagesQueryOptions,
} from "@/features/chat/use-opencode-chat"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { Input } from "@/components/ui/input"
import { useSidebar } from "@/components/ui/sidebar"
import { cn } from "@/lib/utils"
import { type Agent, type ChatSession } from "@/lib/gateway/client"
import { SessionContext } from "./session-queries"
import { SessionAgentIcon, SessionCheckout, SessionStatus } from "./session-indicators"
import { useSessionActions } from "./use-session-actions"

const DeleteChatDialog = dynamic(() => import("./delete-chat-dialog"), { loading: () => null })
function SessionCardView({
  active,
  agent,
  compact = false,
  session,
  showAgent = true,
}: {
  active: boolean
  agent?: Agent
  compact?: boolean
  session: ChatSession
  showAgent?: boolean
}) {
  const { userId, workspaceId, workspaceType, workspacePath } = use(SessionContext)!
  const hasVisibleChat = useHasVisibleChat()
  const pinned = session.state.pinned || (session.state.locked && session.state.is_participant)
  const shelvingDisabled = session.state.pinned || session.state.locked
  const shelvingHint = session.state.locked ? "Unlock first" : "Unpin first"
  let pinAction = "Pin for everyone"
  if (session.state.pinned) pinAction = "Unpin for everyone"
  if (session.state.pinned && session.state.locked) pinAction = "Unpin for non-participants"
  const coding = workspaceType === "coding"
  const href =
    `${workspacePath}/agents/${encodeURIComponent(session.agent_name)}/sessions/${encodeURIComponent(session.session_id)}` as Route
  const {
    confirmingDelete,
    setConfirmingDelete,
    queryClient,
    onDeleted,
    renaming,
    setRenaming,
    title,
    setTitle,
    renameCancelledRef,
    renameRequestedRef,
    snoozeTimes,
    setSnoozeTimes,
    edit,
  } = useSessionActions(session, pinned)
  const shownTitle = (edit.isPending && edit.variables.title) || session.title
  const { setOpenMobile } = useSidebar()
  const openSession = (event: MouseEvent<HTMLAnchorElement>) => {
    setOpenMobile(false)
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey)
      return
    if (!hasVisibleChat()) return
    event.preventDefault()
    // The chat shell follows the URL. Session APIs still authorize
    // every read. Switching chats need not round-trip through RSC.
    window.history.pushState(null, "", href)
  }
  const subscription = session.has_workflow_schedule_subscription ? (
    <Tooltip>
      <TooltipTrigger asChild>
        <Link
          href={href}
          prefetch={false}
          onClick={openSession}
          aria-label="Subscribed to a workflow schedule"
          className="pointer-events-auto relative inline-flex shrink-0 rounded-sm text-sidebar-muted-foreground outline-none focus-visible:ring-2 focus-visible:ring-sidebar-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background"
        >
          <CalendarClock className="size-3.5" aria-hidden="true" />
        </Link>
      </TooltipTrigger>
      <TooltipContent side="right">Subscribed to a workflow schedule</TooltipContent>
    </Tooltip>
  ) : null
  const snoozed = session.snoozed_until !== undefined
  const sessionTitle = renaming ? (
    <Input
      autoFocus
      aria-label="Thread title"
      value={title}
      maxLength={200}
      disabled={edit.isPending}
      dir="auto"
      className="pointer-events-auto relative h-5 min-w-0 flex-1 rounded-sm px-1 py-0 text-sm font-medium shadow-none"
      onFocus={(event) => event.currentTarget.select()}
      onChange={(event) => setTitle(event.target.value)}
      onClick={(event) => event.stopPropagation()}
      onKeyDown={(event) => {
        event.stopPropagation()
        if (event.nativeEvent.isComposing) return
        if (event.key === "Escape") {
          event.preventDefault()
          renameCancelledRef.current = true
          setRenaming(false)
        }
        if (event.key === "Enter") {
          event.preventDefault()
          event.currentTarget.blur()
        }
      }}
      onBlur={() => {
        if (renameCancelledRef.current) return
        setRenaming(false)
        const next = title.trim()
        if (next && next !== session.title) edit.mutate({ title: next })
      }}
    />
  ) : (
    <span className="min-w-0 overflow-hidden">
      <span data-session-title className="session-title block truncate" title={shownTitle}>
        {shownTitle}
      </span>
    </span>
  )

  const indicators = (
    <>
      {pinned ? (
        <span
          className="pointer-events-auto relative shrink-0"
          title={
            session.state.pinned
              ? "Pinned for everyone with access"
              : "Automatically pinned for participants"
          }
        >
          <Pin aria-label="Pinned chat" className="size-3 shrink-0 text-primary" />
        </span>
      ) : null}
      {session.state.locked ? (
        <span
          className="pointer-events-auto relative shrink-0"
          title="Locked. Only participants can unlock this chat. Unlock before deleting or adding participants."
        >
          <LockKeyhole
            aria-label="Locked chat"
            className="size-3 shrink-0 text-sidebar-muted-foreground"
          />
        </span>
      ) : null}
    </>
  )
  const status = <SessionStatus session={session} workspaceId={workspaceId} userId={userId} />
  const avatars =
    session.participants.length > 0 ? (
      <PresenceAvatars
        label="Chat participants"
        max={3}
        size={coding ? 20 : 24}
        overlap={7}
        people={session.participants.map((participant) => ({
          id: participant.id,
          name: participant.name || participant.email || participant.id,
          src: participant.image ?? undefined,
        }))}
      />
    ) : null

  function handleMenuOpen(open: boolean) {
    if (!open) return
    const now = new Date()
    const evening = new Date(now)
    evening.setHours(18, 0, 0, 0)
    const tomorrow = new Date(now)
    tomorrow.setDate(tomorrow.getDate() + 1)
    tomorrow.setHours(9, 0, 0, 0)
    setSnoozeTimes(
      [
        { label: "In 1 hour", at: new Date(now.getTime() + 3600000) },
        { label: "In 3 hours", at: new Date(now.getTime() + 10800000) },
        { label: "This evening", at: evening },
        { label: "Tomorrow", at: tomorrow },
      ].filter((choice) => choice.at > now)
    )
  }
  function handleMenuClose(event: Event) {
    if (!renameRequestedRef.current) return
    event.preventDefault()
    renameRequestedRef.current = false
    setRenaming(true)
  }
  function renderItems(dropdown: boolean) {
    const MenuGroup = dropdown ? DropdownMenuGroup : ContextMenuGroup
    const MenuItem = dropdown ? DropdownMenuItem : ContextMenuItem
    const MenuSub = dropdown ? DropdownMenuSub : ContextMenuSub
    const MenuSubTrigger = dropdown ? DropdownMenuSubTrigger : ContextMenuSubTrigger
    const MenuSubContent = dropdown ? DropdownMenuSubContent : ContextMenuSubContent
    return (
      <MenuGroup>
        <MenuItem
          onSelect={() => {
            void navigator.clipboard.writeText(session.session_id).then(
              () => toast.success("Session ID copied"),
              () => toast.error("Could not copy session ID")
            )
          }}
        >
          <Copy />
          Copy session ID
        </MenuItem>
        <MenuItem
          disabled={edit.isPending}
          onSelect={() => edit.mutate({ pinned: !session.state.pinned })}
        >
          {session.state.pinned ? <PinOff /> : <Pin />}
          {pinAction}
        </MenuItem>
        {!coding ? (
          <MenuItem
            disabled={edit.isPending || (session.state.locked && !session.state.is_participant)}
            onSelect={() => edit.mutate({ locked: !session.state.locked })}
          >
            {session.state.locked ? <LockKeyholeOpen /> : <LockKeyhole />}
            {session.state.locked ? "Unlock" : "Lock"}
            {session.state.locked && !session.state.is_participant ? (
              <span className="ml-auto text-xs text-muted-foreground">Participants only</span>
            ) : null}
          </MenuItem>
        ) : null}
        <MenuItem
          disabled={edit.isPending}
          onSelect={() => {
            renameCancelledRef.current = false
            renameRequestedRef.current = true
            setTitle(session.title)
          }}
        >
          <Pencil />
          Rename
        </MenuItem>
        <MenuItem
          disabled={edit.isPending || (!session.archived && shelvingDisabled)}
          onSelect={() => edit.mutate({ shelf: session.archived ? "active" : "archived" })}
        >
          {session.archived ? <ArchiveRestore /> : <Archive />}
          {session.archived ? "Unarchive" : "Archive"}
          {!session.archived && shelvingDisabled ? (
            <span className="ml-auto text-xs text-muted-foreground">{shelvingHint}</span>
          ) : null}
        </MenuItem>
        {snoozed ? (
          <MenuItem disabled={edit.isPending} onSelect={() => edit.mutate({ shelf: "active" })}>
            <AlarmClockOff />
            Wake now
          </MenuItem>
        ) : !session.archived ? (
          <MenuSub>
            <MenuSubTrigger disabled={edit.isPending || shelvingDisabled}>
              <AlarmClock />
              Snooze
              {shelvingDisabled ? (
                <span className="ml-auto text-xs text-muted-foreground">{shelvingHint}</span>
              ) : null}
            </MenuSubTrigger>
            <MenuSubContent>
              <MenuGroup>
                {snoozeTimes.map((choice) => (
                  <MenuItem
                    key={choice.label}
                    onSelect={() =>
                      edit.mutate({ shelf: "snoozed", snoozed_until: choice.at.toISOString() })
                    }
                  >
                    {choice.label} (
                    {choice.at.toLocaleTimeString(undefined, {
                      hour: "numeric",
                      minute: "2-digit",
                    })}
                    )
                  </MenuItem>
                ))}
              </MenuGroup>
            </MenuSubContent>
          </MenuSub>
        ) : null}
        <MenuItem
          variant="destructive"
          disabled={session.state.locked}
          title={session.state.locked ? "Unlock this chat before deleting it" : undefined}
          onSelect={() => setConfirmingDelete(true)}
        >
          <Trash2 />
          Delete chat
        </MenuItem>
      </MenuGroup>
    )
  }

  return (
    <ContextMenu onOpenChange={handleMenuOpen}>
      <ContextMenuTrigger asChild>
        <li
          className={cn(
            "group/session relative list-none rounded-lg text-sidebar-muted-foreground transition-colors focus-within:bg-sidebar-accent focus-within:text-sidebar-accent-foreground hover:bg-sidebar-accent hover:text-sidebar-accent-foreground data-[state=open]:bg-sidebar-accent data-[state=open]:text-sidebar-accent-foreground",
            !compact && "py-0.5",
            compact &&
              session.archived &&
              !active &&
              "[&_[data-mascot]]:opacity-50 [&_[data-mascot]]:grayscale hover:[&_[data-mascot]]:opacity-100 hover:[&_[data-mascot]]:grayscale-0",
            active && "bg-sidebar-accent text-sidebar-accent-foreground"
          )}
        >
          <Link
            prefetch={false}
            onPointerEnter={(event) => {
              const row = event.currentTarget.parentElement
              const title = row?.querySelector<HTMLElement>("[data-session-title]")
              if (title) {
                const overflow = title.scrollWidth - title.clientWidth
                title.style.setProperty("--title-travel", `${Math.max(0, overflow)}px`)
                title.style.setProperty("--title-duration", `${Math.max(0.6, overflow / 50)}s`)
                title.dataset.overflow = String(overflow > 0)
              }

              // Prefetching must not wake a sleeping Agent.
              const agent = queryClient
                .getQueryData(watchAgentsQueryOptions(workspaceId).queryKey)
                ?.find((agent) => agent.name === session.agent_name)
              if (
                agent?.status !== "IDLE" ||
                sessionDeletion(queryClient, workspaceId, session.agent_name, session.session_id)
              )
                return
              void queryClient
                .fetchQuery(
                  sessionInfoQueryOptions(session.agent_name, workspaceId, session.session_id)
                )
                .then((info) => {
                  if (!info) return
                  return queryClient.prefetchInfiniteQuery(
                    sessionMessagesQueryOptions(session.agent_name, workspaceId, session.session_id)
                  )
                })
                .catch(() => {
                  /* Opening the chat owns visible errors. */
                })
            }}
            onClick={openSession}
            title={session.title}
            aria-label={`Open ${session.title}`}
            aria-current={active ? "page" : undefined}
            className="absolute inset-0 rounded-[inherit] outline-none focus-visible:ring-2 focus-visible:ring-sidebar-ring focus-visible:ring-inset"
            href={href}
          />
          {compact ? (
            <div className="pointer-events-none relative flex h-10 min-w-0 items-center gap-2 px-(--sidebar-row-content-inset)">
              <SessionAgentIcon agent={agent} />
              <span
                className={cn(
                  "flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden text-sm font-medium",
                  !active && "text-sidebar-muted-foreground"
                )}
              >
                {sessionTitle}
                {subscription}
                {indicators}
              </span>
              <span className="shrink-0 text-xs text-sidebar-muted-foreground tabular-nums group-focus-within/session:hidden group-hover/session:hidden [@media(hover:none)]:hidden">
                {status}
              </span>
              <Button
                aria-label={session.archived ? "Unarchive" : "Wake now"}
                className="pointer-events-auto relative z-10 hidden group-focus-within/session:inline-flex group-hover/session:inline-flex [@media(hover:none)]:inline-flex"
                disabled={edit.isPending}
                size="icon-sm"
                variant="ghost"
                onClick={() => edit.mutate({ shelf: "active" })}
              >
                {session.archived ? <ArchiveRestore /> : <AlarmClockOff />}
              </Button>
            </div>
          ) : (
            <div
              className={cn(
                "pointer-events-none relative px-(--sidebar-row-content-inset) py-(--sidebar-content-inset)",
                coding ? "h-20" : "h-16"
              )}
            >
              <div className="flex h-5 min-w-0 items-center gap-1.5 text-xs text-sidebar-muted-foreground">
                {showAgent ? <SessionAgentIcon agent={agent} /> : null}
                <span className="min-w-0 flex-1 truncate font-semibold">
                  {showAgent ? session.agent_name : null}
                </span>
                {session.archived && pinned ? (
                  <Archive aria-label="Archived chat" className="size-3 shrink-0" />
                ) : null}
                <span className="flex min-w-18 shrink-0 items-center justify-end tabular-nums">
                  {status}
                </span>
                <DropdownMenu onOpenChange={handleMenuOpen}>
                  <DropdownMenuTrigger asChild>
                    <Button
                      type="button"
                      aria-label={`Actions for ${shownTitle}`}
                      size="icon-sm"
                      variant="ghost"
                      className="pointer-events-auto relative z-10 -mr-1 size-6 text-sidebar-foreground group-focus-within/session:opacity-100 group-hover/session:opacity-100 data-[state=open]:opacity-100 [@media(hover:hover)]:opacity-0"
                    >
                      <MoreHorizontal />
                    </Button>
                  </DropdownMenuTrigger>
                  <DropdownMenuContent align="end" onCloseAutoFocus={handleMenuClose}>
                    {renderItems(true)}
                  </DropdownMenuContent>
                </DropdownMenu>
              </div>
              <div className={cn("mt-1 flex min-w-0 items-center gap-2", coding ? "h-5" : "h-6")}>
                <h3
                  className={cn(
                    "flex min-w-0 flex-1 items-center gap-1.5 overflow-hidden text-sm leading-5 font-semibold text-sidebar-foreground",
                    session.archived && !active && "font-normal text-sidebar-muted-foreground"
                  )}
                >
                  {sessionTitle}
                  {subscription}
                  {indicators}
                </h3>
                {avatars}
              </div>
              {coding ? (
                <SessionCheckout session={session} workspaceId={workspaceId} userId={userId} />
              ) : null}
            </div>
          )}
        </li>
      </ContextMenuTrigger>
      <ContextMenuContent onCloseAutoFocus={handleMenuClose}>
        {renderItems(false)}
      </ContextMenuContent>
      {confirmingDelete && (
        <DeleteChatDialog
          session={session}
          workspaceId={workspaceId}
          onOpenChange={setConfirmingDelete}
          onDeleted={onDeleted}
        />
      )}
    </ContextMenu>
  )
}

// Moving an array entry must not re-render every unchanged keyed card.
export const SessionCard = memo(
  SessionCardView,
  (previous, next) => replaceEqualDeep(previous, next) === previous
)
