"use client"

import * as React from "react"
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

/** useLiveRun follows the run's stream while it or any step can change, committing once per frame. */
export function useLiveRun(
  initialRun: WorkflowRunDetail,
  initialSteps: GetStepsResponse,
  workspaceId: string
): LiveRun {
  const [live, setLive] = React.useState((): LiveRun => ({
    state: createRunState(initialRun, initialSteps),
    entering: new Set(),
    changed: new Set(),
    reconnecting: false,
  }))
  const following = !settled(live.state)

  React.useEffect(() => {
    if (!following) return
    const controller = new AbortController()
    let buffer: WatchWorkflowRunEvent[] = []
    let frame = 0
    const reconnecting = (reconnecting: boolean) =>
      setLive((live) => (live.reconnecting === reconnecting ? live : { ...live, reconnecting }))
    void (async () => {
      const events = follow(
        controller.signal,
        async () => {
          const { stream } = await watchWorkflowRun({
            baseUrl: await getGatewayBaseURL(),
            headers: { "X-AgentZ-Workspace-ID": workspaceId },
            path: {
              agentName: initialRun.agent_name,
              workflowName: initialRun.workflow_name,
              runName: initialRun.name,
            },
            signal: controller.signal,
            sseMaxRetryAttempts: 1,
          })
          return stream
        },
        reconnecting
      )
      for await (const event of events) {
        buffer.push(event)
        frame ||= window.requestAnimationFrame(() => {
          frame = 0
          const events = buffer
          buffer = []
          setLive((live) => commit(live, events))
        })
      }
    })()
    return () => {
      controller.abort()
      window.cancelAnimationFrame(frame)
      reconnecting(false)
    }
  }, [following, initialRun.name, initialRun.agent_name, initialRun.workflow_name, workspaceId])

  return live
}
