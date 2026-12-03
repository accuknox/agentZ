"use client"

import { Spinner } from "@/components/ui/spinner"
import { Bot } from "lucide-react"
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
  type WatchAgentsResponse,
} from "@/lib/gateway/client"
import {
  experimental_streamedQuery as streamedQuery,
  queryOptions,
  useMutation,
  useQuery,
} from "@tanstack/react-query"
import { useEffect, useRef, type ReactElement } from "react"

type AgentReadiness = {
  status: AgentStatus | undefined
  /** The Agent is starting or applying changes and takes no input. */
  isGettingReady: boolean
  /** The Agent is asleep or waking up; input waits in its queue. */
  isHibernating: boolean
}

const gettingReadyStatuses = new Set<AgentStatus>(["PROGRESSING", "UNSPECIFIED", "DEGRADED"])

export function agentIsGettingReady(status: AgentStatus): boolean {
  return gettingReadyStatuses.has(status)
}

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

/**
 * useAgentReadiness follows an Agent the view needs, and wakes it if the view
 * opens while it sleeps. Only the status the view opens with wakes it, once:
 * an Agent that falls asleep under an open view is left asleep.
 */
export function useAgentReadiness(
  agentName: string,
  workspaceId: string,
  initialStatus?: AgentStatus
): AgentReadiness {
  const { data } = useQuery({
    ...watchAgentsQueryOptions(workspaceId),
    select: (agents) => agents.find((agent) => agent.name === agentName)?.status,
  })
  const status = data ?? initialStatus
  const isHibernating = status === "SLEEPING" || status === "WAKING"

  const { mutate: wake } = useMutation({ ...wakeAgentMutation(), retry: 3 })
  // The ref keeps Strict Mode's second run, and Activity showing a hidden view
  // again, from waking the Agent twice. A wake that still fails after its
  // retries is tried again on the next status change.
  const opened = useRef<string>(undefined)
  useEffect(() => {
    if (!status || opened.current === agentName) return
    opened.current = agentName
    if (isHibernating)
      wake(
        { headers: { "X-AgentZ-Workspace-ID": workspaceId }, path: { agentName } },
        {
          onError: () => {
            opened.current = undefined
          },
        }
      )
  }, [agentName, isHibernating, status, wake, workspaceId])

  return {
    status,
    isGettingReady: status ? agentIsGettingReady(status) : false,
    isHibernating,
  }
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
      return agent ? (agent.appearance ?? defaultAgentAppearance) : null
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
      return agent ? (agent.appearance ?? defaultAgentAppearance) : null
    },
  })
  const appearance = watch.data ?? snapshot.data
  if (!appearance)
    return <Bot aria-hidden="true" style={{ width: size, height: size }} className="shrink-0" />
  return <AgentAvatar appearance={appearance} size={size} />
}

export function AgentGettingReady({
  status,
  className,
}: {
  status?: AgentStatus
  className?: string
}): ReactElement {
  return (
    <span className={className ?? "flex min-w-0 items-center gap-2 text-sm text-muted-foreground"}>
      <Spinner aria-hidden="true" className="size-3.5" />
      <span className="truncate">
        {status === "SLEEPING"
          ? "Sleeping"
          : status === "WAKING"
            ? "Waking up…"
            : "Your agent is getting ready"}
      </span>
    </span>
  )
}
