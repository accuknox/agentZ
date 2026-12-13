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
import { follow } from "@/lib/stream"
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
      streamFn: ({ signal }) =>
        follow(signal, async (connection) => {
          const { stream } = await watchAgents({
            baseUrl: await getGatewayBaseURL(),
            body: agentNames === undefined ? undefined : { agent_names: agentNames },
            headers: { "X-AgentZ-Workspace-ID": workspaceId },
            signal: connection,
            sseMaxRetryAttempts: 1,
          })
          return stream
        }),
    }),
    queryKey: ["watchAgents", workspaceId, agentNames] as const,
    refetchOnMount: "always",
    refetchOnReconnect: "always",
    refetchOnWindowFocus: false,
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

// Lists and pickers reuse their view's watch unless asked to open one.
export function useAgentReadinessState(
  agentName: string,
  workspaceId: string,
  { initial, watch = false }: { initial?: AgentStatus; watch?: boolean } = {}
) {
  const agent = useWatchedAgent(agentName, workspaceId, watch)
  return agentReadiness(agent ?? (initial && { status: initial }))
}

export function useAgentReadiness(
  agentName: string,
  workspaceId: string,
  { initial, wakeOnOpen }: { initial?: AgentStatus; wakeOnOpen: boolean }
) {
  const agent = useWatchedAgent(agentName, workspaceId, true)
  const observed = agentReadiness(agent ?? (initial && { status: initial }))
  // A requested wake reads as waking until the Agent's status moves. One that
  // never moves it must not hide Try again for good.
  const [requested, setRequested] = useState<{ from: AgentReadiness["kind"]; at: number }>()
  if (requested && observed.kind !== requested.from) setRequested(undefined)
  useEffect(() => {
    if (!requested) return
    const timer = setTimeout(() => setRequested(undefined), 20_000)
    return () => clearTimeout(timer)
  }, [requested])
  const { wake: wakeAgent, pending: wakePending } = useWakeAgent(workspaceId, agentName, () =>
    setRequested(undefined)
  )
  const wake = useCallback(() => {
    setRequested({ from: observed.kind, at: Date.now() })
    wakeAgent()
  }, [observed.kind, wakeAgent])
  const readiness: AgentReadiness =
    requested && (observed.kind === "asleep" || observed.kind === "failed")
      ? { kind: "waking", stage: undefined, since: requested.at }
      : observed
  // Whether it opened asleep is read from the live status, never a stale initial one.
  useWakeWhenOpened(readiness, wake, wakeOnOpen && agent !== undefined)
  return { readiness, wake, wakePending }
}

/**
 * useWakeAgent wakes an Agent, or retries its failed wake. Pending reads the
 * cache, not this observer: StrictMode's remount detaches an observer from a
 * mutation it started while mounting.
 */
export function useWakeAgent(workspaceId: string, agentName: string, onError?: () => void) {
  const mutationKey = ["wakeAgent", workspaceId, agentName]
  const { mutate } = useMutation({ ...wakeAgentMutation(), mutationKey, retry: 3, onError })
  const wake = useCallback(
    () => mutate({ headers: { "X-AgentZ-Workspace-ID": workspaceId }, path: { agentName } }),
    [agentName, mutate, workspaceId]
  )
  return { wake, pending: useIsMutating({ mutationKey }) > 0 }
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

// Observe existing watches. Organization views must not open a stream per workspace.
export function useAgentSnapshot(name: string, workspaceId: string) {
  const watch = useQuery({
    ...watchAgentsQueryOptions(workspaceId),
    enabled: false,
    select: (agents) => agents.find((agent) => agent.name === name) ?? null,
  })
  const snapshot = useQuery({
    ...listAgentsOptions({
      headers: { "X-AgentZ-Workspace-ID": workspaceId },
      query: { agent_name: [name], limit: 1 },
    }),
    enabled: !watch.isFetching && !watch.data,
    staleTime: 60_000,
    select: ({ agents }) => agents[0] ?? null,
  })
  return watch.data ?? snapshot.data ?? undefined
}

export function AgentIcon({
  name,
  workspaceId,
  size = 16,
}: {
  name: string
  workspaceId: string
  size?: number
}) {
  const agent = useAgentSnapshot(name, workspaceId)
  if (!agent)
    return <Bot aria-hidden="true" style={{ width: size, height: size }} className="shrink-0" />
  if (agent.status === "SLEEPING")
    return <Moon aria-label="Sleeping" style={{ width: size, height: size }} className="shrink-0" />
  return <AgentAvatar appearance={agent.appearance} size={size} />
}

export const agentStatusLabels: Partial<Record<AgentReadiness["kind"], string>> = {
  idle: "Idle",
  asleep: "Sleeping",
  waking: "Waking up",
  starting: "Getting ready",
  failed: "Couldn't wake",
}

export function AgentStatusGlyph({
  readiness,
  className,
}: {
  readiness: AgentReadiness
  className?: string
}) {
  if (readiness.kind === "idle" || readiness.kind === "unknown") return null
  const label = agentStatusLabels[readiness.kind]
  let glyph = <Spinner aria-hidden="true" role="presentation" className="size-3" />
  if (readiness.kind === "asleep") glyph = <Moon aria-hidden="true" className="size-3" />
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
