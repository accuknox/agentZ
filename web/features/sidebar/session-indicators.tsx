import { useQuery } from "@tanstack/react-query"
import {
  AlarmClock,
  Bot,
  CheckCircle2,
  CircleAlert,
  CircleHelp,
  Clock3,
  LoaderCircle,
  Moon,
  RotateCw,
  ShieldCheck,
  Unplug,
} from "lucide-react"
import { useCallback, useEffect, useState, useSyncExternalStore } from "react"
import { AgentAvatar } from "@/components/interior/agent-presence"
import { codingGitOptions, codingThreadOptions } from "@/lib/coding/review"
import { agentReadiness, AgentStatusGlyph, agentStatusLabels } from "@/components/agent-readiness"
import { sessionActivityOptions, sidebarActivity } from "@/features/chat/session-activity"
import { sessionDiffQueryOptions } from "@/features/chat/use-opencode-chat"
import { Skeleton } from "@/components/ui/skeleton"
import { dayjs, formatShortAge } from "@/lib/format"
import { cn } from "@/lib/utils"
import { type ChatSession, type Agent } from "@/lib/gateway/client"

export function SessionAgentIcon({ agent }: { agent?: Agent }) {
  if (!agent) return <Bot aria-hidden="true" className="size-4 shrink-0" />
  if (agent.status === "SLEEPING") return <Moon aria-label="Sleeping" className="size-4 shrink-0" />
  return <AgentAvatar appearance={agent.appearance} />
}

export function AgentBadge({ agent }: { agent?: Agent }) {
  const readiness = agentReadiness(agent)
  const label = agentStatusLabels[readiness.kind]
  if (readiness.kind !== "idle" && readiness.kind !== "unknown")
    return <AgentStatusGlyph readiness={readiness} />
  return (
    <span
      aria-label={label}
      title={label}
      className={cn("shrink-0", readiness.kind !== "idle" && "opacity-60")}
      role="img"
    >
      <SessionAgentIcon agent={agent} />
    </span>
  )
}

export function SessionCheckout({
  session,
  workspaceId,
  userId,
}: {
  session: ChatSession
  workspaceId: string
  userId: string
}) {
  const { data: thread, isPending: threadPending } = useQuery(
    codingThreadOptions(workspaceId, session.agent_name, session.session_id)
  )
  const gitStatus = useQuery({
    ...codingGitOptions(workspaceId, thread?.worktree.id, userId),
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
          <span className="text-success-foreground">+{diff.additions}</span>{" "}
          <span className="text-destructive">−{diff.deletions}</span>
        </span>
      ) : null}
    </div>
  )
}

const activityIcons = {
  Working: [LoaderCircle, "text-info"],
  Waiting: [Clock3, "text-sidebar-muted-foreground"],
  Approval: [ShieldCheck, "text-warning-foreground"],
  Input: [CircleHelp, "text-primary"],
  Retrying: [RotateCw, "text-warning-foreground"],
  Reconnecting: [Unplug, "text-sidebar-muted-foreground"],
  Failed: [CircleAlert, "text-destructive"],
  Done: [CheckCircle2, "text-success-foreground"],
} as const

export function SessionStatus({
  active,
  session,
  workspaceId,
  userId,
}: {
  session: ChatSession
  workspaceId: string
  userId: string
  active: boolean
}) {
  const { data } = useQuery(
    sessionActivityOptions(workspaceId, session.agent_name, session.session_id)
  )
  const activity = sidebarActivity(session.status, data, active)
  if (session.snoozed_until) {
    const until = dayjs(session.snoozed_until)
    return (
      <span
        className="inline-flex items-center gap-1"
        title={`Wakes ${until.format("MMM D, h:mm A")}`}
      >
        <AlarmClock className="size-3" aria-hidden="true" />
        {until.format("MMM D, HH:mm")}
      </span>
    )
  }
  if (activity) {
    const [Icon, color] = activityIcons[activity]
    return (
      <span className={cn("flex items-center gap-1 font-medium", color)} role="status">
        <Icon
          aria-hidden="true"
          className={cn("size-3", activity === "Working" && "motion-safe:animate-spin")}
        />
        {activity}
      </span>
    )
  }
  if (!session.archived && session.woke_at) {
    return (
      <WakeNotification
        key={session.woke_at}
        wokeAt={session.woke_at}
        storageKey={JSON.stringify([
          "chat-wake",
          userId,
          workspaceId,
          session.agent_name,
          session.session_id,
        ])}
        updatedAt={session.updated_at}
      />
    )
  }
  return <SessionAge updatedAt={session.updated_at} />
}

const subscribeAge = () => () => {}

function SessionAge({ updatedAt }: { updatedAt: string }) {
  return useSyncExternalStore(
    subscribeAge,
    () => formatShortAge(Date.parse(updatedAt)),
    () => null
  )
}

function WakeNotification({
  wokeAt,
  storageKey,
  updatedAt,
}: {
  wokeAt: string
  storageKey: string
  updatedAt: string
}) {
  const [dismissed, setDismissed] = useState(false)
  const savedWake = useSyncExternalStore(
    useCallback(
      (listener) => {
        const onStorage = (event: StorageEvent) => {
          if (event.key === storageKey || event.key === null) listener()
        }
        window.addEventListener("storage", onStorage)
        return () => window.removeEventListener("storage", onStorage)
      },
      [storageKey]
    ),
    () => {
      try {
        return window.localStorage.getItem(storageKey)
      } catch {
        return null
      }
    },
    () => wokeAt
  )
  if (dismissed || savedWake === wokeAt) return <SessionAge updatedAt={updatedAt} />
  return (
    <button
      type="button"
      aria-label="Dismiss Woke notification"
      className="pointer-events-auto relative inline-flex items-center gap-1 rounded-sm font-medium text-warning-foreground outline-none hover:underline focus-visible:ring-2 focus-visible:ring-sidebar-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background"
      title={`Woke from snooze ${dayjs(wokeAt).format("MMM D, h:mm A")}`}
      onClick={(event) => {
        event.stopPropagation()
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
  )
}
