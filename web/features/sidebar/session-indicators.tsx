import { useQuery } from "@tanstack/react-query"
import { AlarmClock, LoaderCircle } from "lucide-react"
import { useCallback, useEffect, useState, useSyncExternalStore } from "react"
import { authClient } from "@/lib/auth-client"
import { codingGitOptions, codingThreadOptions } from "@/lib/coding/review"
import {
  AgentIcon,
  AgentStatusGlyph,
  agentStatusLabels,
  useAgentReadinessState,
} from "@/components/agent-readiness"
import { sessionDiffQueryOptions } from "@/features/chat/use-opencode-chat"
import { Skeleton } from "@/components/ui/skeleton"
import { dayjs, formatShortAge } from "@/lib/format"
import { cn } from "@/lib/utils"
import { type ChatSession, type AgentStatus } from "@/lib/gateway/client"

export function AgentBadge({
  status,
  name,
  workspaceId,
}: {
  status: AgentStatus | undefined
  name: string
  workspaceId: string
}) {
  const readiness = useAgentReadinessState(name, workspaceId, { initial: status })
  const label = agentStatusLabels[readiness.kind]
  if (readiness.kind === "waking" || readiness.kind === "starting" || readiness.kind === "failed")
    return <AgentStatusGlyph readiness={readiness} />
  return (
    <span
      aria-label={label}
      title={label}
      className={cn("shrink-0", readiness.kind !== "idle" && "opacity-60")}
      role="img"
    >
      <AgentIcon name={name} workspaceId={workspaceId} />
    </span>
  )
}

export function SessionCheckout({
  session,
  workspaceId,
}: {
  session: ChatSession
  workspaceId: string
}) {
  const { data: actor } = authClient.useSession()
  const { data: thread, isPending: threadPending } = useQuery(
    codingThreadOptions(workspaceId, session.agent_name, session.session_id)
  )
  const gitStatus = useQuery({
    ...codingGitOptions(workspaceId, thread?.worktree.id, actor?.user.id),
    enabled: false,
  })
  const {
    data: diff,
    isPending: diffPending,
    refetch: refetchDiff,
  } = useQuery(sessionDiffQueryOptions(session.agent_name, workspaceId, session.session_id))

  useEffect(() => {
    void refetchDiff()
  }, [refetchDiff, session.status, session.updated_at])

  const worktree = thread?.worktree
  const branch = gitStatus.data?.branch ?? worktree?.branch

  return (
    <div className="flex h-5 min-w-0 items-center gap-2 text-xs">
      <div className="min-w-0 flex-1 truncate text-sidebar-muted-foreground">
        {threadPending ? (
          <Skeleton
            aria-label="Loading branch"
            className="h-3 w-2/3 bg-sidebar-border motion-reduce:animate-none"
            role="status"
          />
        ) : (
          branch || worktree?.directory.split("/").at(-1)
        )}
      </div>
      {diffPending ? (
        <Skeleton
          aria-label="Loading diff stats"
          className="h-3 w-[7ch] shrink-0 bg-sidebar-border motion-reduce:animate-none"
          role="status"
        />
      ) : diff ? (
        <span
          aria-label={`Latest turn: ${diff.additions} lines added, ${diff.deletions} lines removed`}
          className="shrink-0 font-mono"
          role="img"
        >
          <span className="text-emerald-600 dark:text-emerald-400">+{diff.additions}</span>{" "}
          <span className="text-red-600 dark:text-red-400">−{diff.deletions}</span>
        </span>
      ) : null}
    </div>
  )
}

export function SessionStatus({
  session,
  workspaceId,
  userId,
}: {
  session: ChatSession
  workspaceId: string
  userId: string
}) {
  const wokeAt = session.woke_at
  const storageKey = JSON.stringify([
    "chat-wake",
    userId,
    workspaceId,
    session.agent_name,
    session.session_id,
  ])
  const [dismissed, setDismissed] = useState(false)
  const savedWake = useSyncExternalStore(
    useCallback(
      (listener) => {
        if (!wokeAt) return () => {}
        const onStorage = (event: StorageEvent) => {
          if (event.key === storageKey || event.key === null) listener()
        }
        window.addEventListener("storage", onStorage)
        return () => window.removeEventListener("storage", onStorage)
      },
      [storageKey, wokeAt]
    ),
    () => {
      if (!wokeAt) return null
      try {
        return window.localStorage.getItem(storageKey)
      } catch {
        return null
      }
    },
    () => wokeAt ?? null
  )
  const woke = wokeAt && !dismissed && savedWake !== wokeAt

  return session.snoozed_until ? (
    <span
      className="inline-flex items-center gap-1"
      title={`Wakes ${dayjs(session.snoozed_until).format("MMM D, h:mm A")}`}
    >
      <AlarmClock className="size-3" aria-hidden="true" />
      {dayjs(session.snoozed_until).format("MMM D, HH:mm")}
    </span>
  ) : session.status === "idle" && !session.archived && woke ? (
    <button
      type="button"
      aria-label="Dismiss Woke notification"
      className="pointer-events-auto relative inline-flex items-center gap-1 rounded-sm font-medium text-warning-foreground outline-none hover:underline focus-visible:ring-2 focus-visible:ring-sidebar-ring"
      title={`Woke from snooze ${dayjs(wokeAt).format("MMM D, h:mm A")}`}
      onClick={(event) => {
        event.stopPropagation()
        if (!wokeAt) return
        try {
          // A new wake timestamp must remain visible after an earlier dismissal.
          window.localStorage.setItem(storageKey, wokeAt)
          window.dispatchEvent(new StorageEvent("storage", { key: storageKey }))
        } catch {
          setDismissed(true)
        }
      }}
    >
      <AlarmClock aria-hidden="true" className="size-3" />
      <span role="status">Woke</span>
    </button>
  ) : session.status === "idle" ? (
    formatShortAge(new Date(session.updated_at).getTime())
  ) : (
    <span
      className="flex items-center gap-1 font-medium text-info motion-safe:animate-in motion-safe:duration-150 motion-safe:fade-in-0"
      role="status"
    >
      <LoaderCircle aria-hidden="true" className="size-3 motion-safe:animate-spin" />
      Working
    </span>
  )
}
