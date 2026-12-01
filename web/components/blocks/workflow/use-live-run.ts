"use client"

import * as React from "react"
import {
  watchWorkflowRun,
  type GetStepsResponse,
  type WatchWorkflowRunEvent,
  type WorkflowRunDetail,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { applyRunEvents, createRunState, type RunState } from "./run-view"

type LiveRun = {
  state: RunState
  entering: ReadonlySet<string>
  changed: ReadonlySet<string>
  reconnecting: boolean
}

export const active = (run: WorkflowRunDetail) =>
  run.status === "Pending" || run.status === "Running"

// A dropped stream retries quietly; the indicator changes only when it stays down.
const reconnectingAfterMs = 3000
// Bigger arrivals land without entrance motion so fan-outs don't strobe.
const maxAnimatedArrivals = 8

const settled = ({ run, steps }: RunState) =>
  !active(run) &&
  [...steps.values()].every((step) => step.status !== "Queued" && step.status !== "Running")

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
    let lost: number | undefined
    let failures = 0
    let buffer: WatchWorkflowRunEvent[] = []
    let frame = 0
    const reconnecting = (reconnecting: boolean) =>
      setLive((live) => (live.reconnecting === reconnecting ? live : { ...live, reconnecting }))
    const connected = () => {
      window.clearTimeout(lost)
      lost = undefined
      failures = 0
      reconnecting(false)
    }
    void (async () => {
      const baseUrl = await getGatewayBaseURL()
      while (!controller.signal.aborted) {
        // Every connection starts with the whole run, so a reconnect resyncs.
        const { stream } = await watchWorkflowRun({
          baseUrl,
          headers: { "X-AgentZ-Workspace-ID": workspaceId },
          path: {
            agentName: initialRun.agent_name,
            workflowName: initialRun.workflow_name,
            runName: initialRun.name,
          },
          signal: controller.signal,
          onSseEvent: connected,
          sseMaxRetryAttempts: 1,
        })
        for await (const event of stream) {
          buffer.push(event)
          frame ||= window.requestAnimationFrame(() => {
            frame = 0
            const events = buffer
            buffer = []
            setLive((live) => commit(live, events))
          })
        }
        lost ??= window.setTimeout(() => reconnecting(true), reconnectingAfterMs)
        // The SDK's own backoff never resets, so retries are paced here instead.
        await new Promise((resolve) =>
          window.setTimeout(resolve, Math.min(1000 * 1.5 ** failures++, 10_000))
        )
      }
    })()
    return () => {
      controller.abort()
      window.clearTimeout(lost)
      window.cancelAnimationFrame(frame)
    }
  }, [following, initialRun.name, initialRun.agent_name, initialRun.workflow_name, workspaceId])

  return following ? live : { ...live, reconnecting: false }
}
