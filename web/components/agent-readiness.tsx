"use client"

import { Spinner } from "@/components/ui/spinner"
import { Bot, CircleAlert, Moon } from "lucide-react"
import { cn } from "@/lib/utils"
import { toast } from "sonner"
import { AgentAvatar } from "@/components/interior/agent-presence"
import { defaultAgentAppearance } from "@/data/mascots"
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
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query"
import { useCallback, useEffect, useRef, useState, type ReactElement } from "react"

export function watchAgentsQueryOptions(
  workspaceId: string,
  initialAgents: Agent[] = [],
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
        const updates = new Map(event.agents.map((agent) => [agent.name, agent]))
        const names = new Set(agents.map((agent) => agent.name))
        const next = agents.flatMap((agent) => {
          const update = updates.get(agent.name)
          return update?.status === "DELETED" ? [] : [update ?? agent]
        })
        for (const agent of event.agents) {
          if (!names.has(agent.name) && agent.status !== "DELETED") next.push(agent)
        }
        return next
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
  | { kind: "ready" }
  | { kind: "unknown" }
  | { kind: "asleep" }
  | { kind: "waking"; stage: AgentWakeStage | undefined; since: number | undefined }
  | { kind: "starting"; since: number | undefined }
  | { kind: "failed" }

function readinessOf(
  agent: Pick<Agent, "status" | "wake_stage" | "status_since"> | undefined
): AgentReadiness {
  const since = agent?.status_since ? Date.parse(agent.status_since) : undefined
  switch (agent?.status) {
    case undefined:
    case "DELETED":
      return { kind: "unknown" }
    case "READY":
      return { kind: "ready" }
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

/**
 * useAgentReadinessState reads an Agent's readiness. Observers never open a
 * watch of their own; lists and pickers reuse the one their view keeps.
 */
export function useAgentReadinessState(
  agentName: string,
  workspaceId: string,
  { initial, observe = false }: { initial?: AgentStatus; observe?: boolean } = {}
) {
  const { data: agent } = useQuery({
    ...watchAgentsQueryOptions(workspaceId),
    enabled: !observe,
    select: (agents) => agents.find((agent) => agent.name === agentName),
  })
  return readinessOf(agent ?? (initial && { status: initial }))
}

/**
 * useAgentReadiness follows an Agent a view needs. Waking is explicit: call
 * wake() for an intent such as opening a conversation, typing, or Try again.
 */
export function useAgentReadiness(agentName: string, workspaceId: string, initial?: AgentStatus) {
  const { data: agent } = useQuery({
    ...watchAgentsQueryOptions(workspaceId),
    select: (agents) => agents.find((agent) => agent.name === agentName),
  })
  const observed = readinessOf(agent ?? (initial && { status: initial }))
  // The live watch describes the Agent now; a status rendered with the page may be stale.
  const current = agent !== undefined
  // A requested wake reads as waking at once, until the Agent's status moves.
  const [requested, setRequested] = useState<{ from: AgentReadiness["kind"]; at: number }>()
  if (requested && observed.kind !== requested.from) setRequested(undefined)
  useEffect(() => {
    if (!requested) return
    // A wake that never moves the status must not hide Try again for good.
    const timer = setTimeout(() => setRequested(undefined), 20_000)
    return () => clearTimeout(timer)
  }, [requested])
  const { mutate, isPending } = useMutation({
    ...wakeAgentMutation(),
    mutationKey: ["wakeAgent", workspaceId, agentName],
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
  return { readiness, current, wake, waking: isPending }
}

/**
 * useWhenAwake returns a function that resolves once the Agent is ready,
 * waking it first. Actions that need the Agent, like rename, await it.
 */
export function useWhenAwake(agentName: string, workspaceId: string) {
  const queryClient = useQueryClient()
  const { mutateAsync } = useMutation({ ...wakeAgentMutation(), retry: 3 })
  return useCallback(async () => {
    const { queryKey } = watchAgentsQueryOptions(workspaceId)
    const status = () =>
      queryClient.getQueryData<Agent[]>(queryKey)?.find((agent) => agent.name === agentName)?.status
    if (status() === "READY") return
    const toastId = toast(`Waking ${agentName}…`, {
      icon: <Spinner aria-hidden="true" role="presentation" className="size-4" />,
      duration: Infinity,
    })
    const failed = new Error(`${agentName} couldn't wake up. Try again.`)
    // A failure seen before this attempt moves on is the previous one.
    let moved = status() !== "DEGRADED"
    try {
      await mutateAsync({
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { agentName },
      }).catch(() => {
        throw failed
      })
      await new Promise<void>((resolve, reject) => {
        const settle = (error?: Error) => {
          unsubscribe()
          clearTimeout(timer)
          if (error) reject(error)
          else resolve()
        }
        const check = () => {
          const current = status()
          if (current !== "DEGRADED") moved = true
          if (current === "READY") settle()
          else if (current === "DEGRADED" && moved) settle(failed)
        }
        const unsubscribe = queryClient.getQueryCache().subscribe(check)
        // Longer than the wait a wake allows for room on the cluster.
        const timer = setTimeout(() => settle(failed), 360_000)
        check()
      })
    } finally {
      toast.dismiss(toastId)
    }
  }, [agentName, mutateAsync, queryClient, workspaceId])
}

/**
 * useWakeWhenOpened wakes an Agent that was asleep when the view opened, once
 * the tab is visible. One that falls asleep under an open view stays asleep.
 */
export function useWakeWhenOpened(readiness: AgentReadiness, wake: () => void, enabled = true) {
  const [openedAsleep, setOpenedAsleep] = useState<boolean>()
  if (openedAsleep === undefined && enabled && readiness.kind !== "unknown")
    setOpenedAsleep(readiness.kind === "asleep")
  const due = enabled && openedAsleep === true && readiness.kind === "asleep"
  const woken = useRef(false)
  useEffect(() => {
    if (!due || woken.current) return
    const wakeWhenVisible = () => {
      if (document.visibilityState !== "visible") return
      document.removeEventListener("visibilitychange", wakeWhenVisible)
      woken.current = true
      wake()
    }
    wakeWhenVisible()
    document.addEventListener("visibilitychange", wakeWhenVisible)
    return () => document.removeEventListener("visibilitychange", wakeWhenVisible)
  }, [due, wake])
}

/** wakePhase is the public line for a wake; it never names infrastructure. */
export function wakePhase(readiness: AgentReadiness): string | undefined {
  if (readiness.kind === "waking")
    return readiness.stage === "STARTING" ? "Starting up…" : "Getting ready…"
  if (readiness.kind === "starting") return "Getting ready…"
  return undefined
}

/**
 * useElapsed counts seconds since a wake began. It ticks only while the page
 * is visible, every second at first and every five seconds after 90.
 */
export function useElapsed(since: number | undefined, active = true) {
  const [now, setNow] = useState(() => Date.now())
  const [start] = useState(() => Date.now())
  const origin = since ?? start
  const seconds = Math.max(0, Math.floor((now - origin) / 1000))
  const slow = seconds >= 90
  useEffect(() => {
    let timer: ReturnType<typeof setInterval> | undefined
    const sync = () => {
      clearInterval(timer)
      timer = undefined
      if (!active || document.hidden) return
      setNow(Date.now())
      timer = setInterval(() => setNow(Date.now()), slow ? 5000 : 1000)
    }
    sync()
    document.addEventListener("visibilitychange", sync)
    return () => {
      clearInterval(timer)
      document.removeEventListener("visibilitychange", sync)
    }
  }, [active, slow])
  return seconds
}

export function formatElapsed(seconds: number) {
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`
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
    select: (agents) => {
      const agent = agents.find((agent) => agent.name === name)
      return agent ? agentLook(agent) : null
    },
  })
  const snapshot = useQuery({
    ...listAgentsOptions({
      headers: { "X-AgentZ-Workspace-ID": workspaceId },
      query: { agent_name: [name], limit: 1 },
    }),
    enabled: !watch.isFetching && !watch.data,
    staleTime: 60_000,
    select: ({ agents }) => {
      const [agent] = agents
      return agent ? agentLook(agent) : null
    },
  })
  const look = watch.data ?? snapshot.data
  if (!look)
    return <Bot aria-hidden="true" style={{ width: size, height: size }} className="shrink-0" />
  return <AgentAvatar appearance={look.appearance} asleep={look.asleep} size={size} />
}

function agentLook(agent: Agent) {
  return {
    appearance: agent.appearance ?? defaultAgentAppearance,
    asleep: agent.status === "SLEEPING",
  }
}

/** agentStatusLabel uses the same words for an Agent everywhere it appears. */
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
}): ReactElement | null {
  const label = agentStatusLabel(readiness)
  if (!label) return null
  const tooltip = readiness.kind === "waking" ? wakePhase(readiness) : label
  let glyph = <Moon aria-hidden="true" className="size-3" />
  if (readiness.kind === "waking" || readiness.kind === "starting")
    glyph = <Spinner aria-hidden="true" role="presentation" className="size-3" />
  if (readiness.kind === "failed") glyph = <CircleAlert aria-hidden="true" className="size-3" />
  return (
    <span
      aria-label={label}
      title={tooltip}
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
