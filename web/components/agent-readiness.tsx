"use client"

import { Spinner } from "@/components/ui/spinner"
import { AlarmClock, Bot, CircleAlert, Moon, RefreshCw } from "lucide-react"
import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"
import { AgentAvatar } from "@/components/interior/agent-presence"
import {
  listAgentsOptions,
  wakeAgentMutation,
} from "@/lib/gateway/client/@tanstack/react-query.gen"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import {
  watchAgents,
  type Agent,
  type AgentStatus,
  type AgentWakeStage,
  type WatchAgentsResponse,
} from "@/lib/gateway/client"
import {
  experimental_streamedQuery as streamedQuery,
  queryOptions,
  useIsMutating,
  useMutation,
  useQuery,
} from "@tanstack/react-query"
import { useCallback, useEffect, useRef, useState } from "react"

const noAgents: Agent[] = []

export function watchAgentsQueryOptions(
  workspaceId: string,
  initialAgents: Agent[] = noAgents,
  agentNames?: Agent["name"][]
) {
  return queryOptions({
    placeholderData: initialAgents,
    queryFn: streamedQuery<
      WatchAgentsResponse,
      Agent[],
      readonly ["watchAgents", string, Agent["name"][] | undefined]
    >({
      initialValue: initialAgents,
      refetchMode: "reset",
      reducer: (agents, event) => {
        const byName = new Map(agents.map((agent) => [agent.name, agent]))
        for (const agent of event.agents) {
          if (agent.status === "DELETED") byName.delete(agent.name)
          else byName.set(agent.name, agent)
        }
        return [...byName.values()]
      },
      streamFn: async function* ({ signal }) {
        const result = await watchAgents({
          baseUrl: await getGatewayBaseURL(),
          body: agentNames === undefined ? undefined : { agent_names: agentNames },
          headers: { "X-AgentZ-Workspace-ID": workspaceId },
          signal,
        })
        yield* result.stream
        if (!signal.aborted) throw new Error("Agent watch closed")
      },
    }),
    queryKey: ["watchAgents", workspaceId, agentNames] as const,
    refetchOnMount: "always",
    refetchOnReconnect: "always",
    refetchOnWindowFocus: false,
    retry: true,
    retryDelay: (attempt) => Math.min(1000 * 2 ** attempt, 10_000),
    staleTime: Infinity,
  })
}

export type AgentReadiness =
  | { kind: "idle" }
  | { kind: "unknown" }
  | { kind: "asleep" }
  | { kind: "waking"; stage: AgentWakeStage | undefined; since: number | undefined }
  | { kind: "starting"; since: number | undefined }
  | { kind: "failed" }

export function agentReadiness(
  agent: Pick<Agent, "status" | "wake_stage" | "status_since"> | undefined
): AgentReadiness {
  const since = agent?.status_since ? Date.parse(agent.status_since) : undefined
  switch (agent?.status) {
    case undefined:
    case "DELETED":
      return { kind: "unknown" }
    case "IDLE":
      return { kind: "idle" }
    case "SLEEPING":
      return { kind: "asleep" }
    case "WAKING":
      return { kind: "waking", stage: agent.wake_stage, since }
    case "DEGRADED":
      return { kind: "failed" }
    case "PROGRESSING":
    case "UNSPECIFIED":
      return { kind: "starting", since }
  }
}

function useWatchedAgent(agentName: string, workspaceId: string, enabled: boolean) {
  const { data: agent } = useQuery({
    ...watchAgentsQueryOptions(workspaceId),
    enabled,
    select: (agents) => agents.find((agent) => agent.name === agentName),
  })
  return agent
}

// Lists and pickers reuse their view's watch.
export function useAgentReadinessState(
  agentName: string,
  workspaceId: string,
  { initial, observe = false }: { initial?: AgentStatus; observe?: boolean } = {}
) {
  const agent = useWatchedAgent(agentName, workspaceId, !observe)
  return agentReadiness(agent ?? (initial && { status: initial }))
}

export function useAgentReadiness(agentName: string, workspaceId: string, initial?: AgentStatus) {
  const agent = useWatchedAgent(agentName, workspaceId, true)
  const observed = agentReadiness(agent ?? (initial && { status: initial }))
  // A requested wake reads as waking at once, until the Agent's status moves.
  const [requested, setRequested] = useState<{ from: AgentReadiness["kind"]; at: number }>()
  if (requested && observed.kind !== requested.from) setRequested(undefined)
  useEffect(() => {
    if (!requested) return
    // A wake that never moves the status must not hide Try again for good.
    const timer = setTimeout(() => setRequested(undefined), 20_000)
    return () => clearTimeout(timer)
  }, [requested])
  const mutationKey = ["wakeAgent", workspaceId, agentName]
  const { mutate } = useMutation({
    ...wakeAgentMutation(),
    mutationKey,
    retry: 3,
    onError: () => setRequested(undefined),
  })
  const wake = useCallback(() => {
    setRequested({ from: observed.kind, at: Date.now() })
    mutate({ headers: { "X-AgentZ-Workspace-ID": workspaceId }, path: { agentName } })
  }, [agentName, mutate, observed.kind, workspaceId])
  const readiness: AgentReadiness =
    requested && (observed.kind === "asleep" || observed.kind === "failed")
      ? { kind: "waking", stage: undefined, since: requested.at }
      : observed
  // The cache, not this observer, knows a wake is running: StrictMode's remount
  // detaches an observer from a mutation it started while mounting.
  const wakePending = useIsMutating({ mutationKey }) > 0
  return { readiness, hasLiveStatus: agent !== undefined, wake, wakePending }
}

/**
 * useWakeWhenOpened wakes an Agent that was asleep when the view opened, once
 * the tab is visible. One that falls asleep under an open view stays asleep.
 */
export function useWakeWhenOpened(readiness: AgentReadiness, wake: () => void, enabled: boolean) {
  const [openedAsleep, setOpenedAsleep] = useState<boolean>()
  if (openedAsleep === undefined && enabled && readiness.kind !== "unknown")
    setOpenedAsleep(readiness.kind === "asleep")
  const due = enabled && openedAsleep === true && readiness.kind === "asleep"
  const woken = useRef(false)
  useEffect(() => {
    if (!due || woken.current) return
    function wakeWhenVisible() {
      if (document.visibilityState !== "visible") return
      document.removeEventListener("visibilitychange", wakeWhenVisible)
      woken.current = true
      wake()
    }
    document.addEventListener("visibilitychange", wakeWhenVisible)
    wakeWhenVisible()
    return () => document.removeEventListener("visibilitychange", wakeWhenVisible)
  }, [due, wake])
}

// Observe existing watches; organization views must not open a stream per workspace.
export function AgentIcon({
  name,
  workspaceId,
  size = 16,
}: {
  name: string
  workspaceId: string
  size?: number
}) {
  const watch = useQuery({
    ...watchAgentsQueryOptions(workspaceId),
    enabled: false,
    select: (agents) => agentIconState(agents.find((agent) => agent.name === name)),
  })
  const snapshot = useQuery({
    ...listAgentsOptions({
      headers: { "X-AgentZ-Workspace-ID": workspaceId },
      query: { agent_name: [name], limit: 1 },
    }),
    enabled: !watch.isFetching && !watch.data,
    staleTime: 60_000,
    select: ({ agents }) => agentIconState(agents[0]),
  })
  const icon = watch.data ?? snapshot.data
  if (!icon)
    return <Bot aria-hidden="true" style={{ width: size, height: size }} className="shrink-0" />
  return <AgentAvatar appearance={icon.appearance} asleep={icon.asleep} size={size} />
}

function agentIconState(agent: Agent | undefined) {
  if (!agent) return null
  return { appearance: agent.appearance, asleep: agent.status === "SLEEPING" }
}

export function agentStatusLabel(readiness: AgentReadiness): string | undefined {
  switch (readiness.kind) {
    case "asleep":
      return "Sleeping"
    case "waking":
      return "Waking up"
    case "starting":
      return "Getting ready"
    case "failed":
      return "Couldn't wake"
    default:
      return undefined
  }
}

export function AgentStatusGlyph({
  readiness,
  className,
}: {
  readiness: AgentReadiness
  className?: string
}) {
  const label = agentStatusLabel(readiness)
  if (!label) return null
  let glyph = <Moon aria-hidden="true" className="size-3" />
  if (readiness.kind === "waking" || readiness.kind === "starting")
    glyph = <Spinner aria-hidden="true" role="presentation" className="size-3" />
  if (readiness.kind === "failed") glyph = <CircleAlert aria-hidden="true" className="size-3" />
  return (
    <span
      aria-label={label}
      title={label}
      role="img"
      className={cn(
        "inline-flex shrink-0 items-center text-muted-foreground",
        readiness.kind === "failed" && "text-destructive",
        className
      )}
    >
      {glyph}
    </span>
  )
}

export function WakeButton({
  pending,
  onClick,
  agentName,
}: {
  pending: boolean
  onClick: () => void
  agentName?: string
}) {
  const Icon = agentName ? AlarmClock : RefreshCw
  let label = pending ? "Trying again..." : "Try again"
  if (agentName) label = pending ? "Waking..." : `Wake ${agentName}`
  return (
    <Button disabled={pending} onClick={onClick} size="xs" type="button" variant="outline">
      <Icon
        data-icon="inline-start"
        aria-hidden="true"
        className={pending && !agentName ? "motion-safe:animate-spin" : undefined}
      />
      {label}
    </Button>
  )
}
