"use client"

import { queryOptions, useQuery } from "@tanstack/react-query"
import {
  watchWorkflowRun,
  type GetStepsResponse,
  type WatchWorkflowRunEvent,
  type WorkflowRunDetail,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { follow } from "@/lib/stream"
import { active, applyRunEvents, createRunState, finished, type RunState } from "./run-view"

type LiveRun = {
  state: RunState
  entering: ReadonlySet<string>
  changed: ReadonlySet<string>
  reconnecting: boolean
}

// Bigger arrivals land without entrance motion so fan-outs don't strobe.
const maxAnimatedArrivals = 8

const settled = ({ run, steps }: RunState) => !active(run) && steps.values().every(finished)

function commit(live: LiveRun, events: readonly WatchWorkflowRunEvent[]): LiveRun {
  const state = applyRunEvents(live.state, events)
  const added: string[] = []
  const changed = new Set<string>()
  for (const [id, step] of state.steps) {
    const previous = live.state.steps.get(id)
    if (!previous) added.push(id)
    else if (previous.status !== step.status) changed.add(id)
  }
  for (const id of state.batches.keys()) if (!live.state.batches.has(id)) added.push(id)
  return {
    ...live,
    state,
    entering: new Set(added.length <= maxAnimatedArrivals ? added : []),
    changed,
  }
}

// Every view of a run in a tab shares one stream. A chat shows a run's line
// on each report, and browsers allow few connections per host.
function liveRunOptions(
  initialRun: WorkflowRunDetail,
  initialSteps: GetStepsResponse,
  workspaceId: string
) {
  const { agent_name: agentName, workflow_name: workflowName, name: runName } = initialRun
  return queryOptions({
    queryKey: ["watchWorkflowRun", workspaceId, agentName, workflowName, runName] as const,
    queryFn: async ({ signal, client, queryKey }) => {
      // initialData fills the entry, and gcTime only drops it after this fetch aborts.
      const read = () => client.getQueryData<LiveRun>(queryKey)!
      const following = new AbortController()
      const stop = () => following.abort()
      signal.addEventListener("abort", stop)
      let buffer: WatchWorkflowRunEvent[] = []
      let frame = 0
      const events = follow(
        following.signal,
        async (connection) => {
          const { stream } = await watchWorkflowRun({
            baseUrl: await getGatewayBaseURL(),
            headers: { "X-AgentZ-Workspace-ID": workspaceId },
            path: { agentName, workflowName, runName },
            signal: connection,
            sseMaxRetryAttempts: 1,
          })
          return stream
        },
        (reconnecting) => {
          const live = read()
          if (live.reconnecting !== reconnecting)
            client.setQueryData(queryKey, { ...live, reconnecting })
        }
      )
      try {
        for await (const event of events) {
          buffer.push(event)
          frame ||= window.requestAnimationFrame(() => {
            frame = 0
            const live = commit(read(), buffer)
            buffer = []
            client.setQueryData(queryKey, live)
            // The stream ends once nothing in the run can change.
            if (settled(live.state)) following.abort()
          })
        }
      } finally {
        window.cancelAnimationFrame(frame)
        signal.removeEventListener("abort", stop)
      }
      return { ...read(), reconnecting: false }
    },
    initialData: fresh,
    enabled: (query) => !settled((query.state.data ?? fresh()).state),
    gcTime: 0,
    // Every new view resumes the shared stream. One already open is reused.
    refetchOnMount: "always",
    staleTime: Infinity,
    structuralSharing: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })
  function fresh(): LiveRun {
    return {
      state: createRunState(initialRun, initialSteps),
      entering: new Set(),
      changed: new Set(),
      reconnecting: false,
    }
  }
}

/** useLiveRun follows the run's stream while it or any step can change, committing once per frame. */
export function useLiveRun(
  initialRun: WorkflowRunDetail,
  initialSteps: GetStepsResponse,
  workspaceId: string
): LiveRun {
  return useQuery(liveRunOptions(initialRun, initialSteps, workspaceId)).data
}
