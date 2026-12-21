import type { OpenCodeEvent, SessionInfo } from "@opencode/client"
import { queryOptions, skipToken } from "@tanstack/react-query"
import type { Activity } from "@/features/transcript/timeline"
import type { PresenceState } from "@/components/interior/mascot-motion"
import type { ChatSessionStatus } from "@/lib/gateway/client"

type SessionActivity =
  "Working" | "Waiting" | "Approval" | "Input" | "Retrying" | "Reconnecting" | "Failed" | "Done"

export function turnPresence(
  activity: SessionActivity | null,
  phase?: Activity["phase"]
): PresenceState {
  if (activity === "Approval" || activity === "Input") return "waiting"
  if (activity === "Failed") return "unwell"
  if (activity !== "Working") return "idle"
  return phase === "thinking" ? "thinking" : "working"
}

export function sessionActivityOptions(workspaceId: string, agentName: string, sessionID: string) {
  return queryOptions<SessionActivity | null>({
    queryKey: ["opencode", "activity", workspaceId, agentName, sessionID],
    queryFn: skipToken,
  })
}

export function turnActivity({
  reconnecting,
  approval,
  input,
  retrying,
  subagents,
  steps,
  busy,
  outcome,
}: {
  reconnecting: boolean
  approval: boolean
  input: boolean
  retrying: boolean
  subagents: number
  steps: boolean
  busy: boolean
  outcome: SessionInfo["outcome"]
}): { activity: SessionActivity | null; waitingReason?: string } {
  if (reconnecting) return { activity: "Reconnecting", waitingReason: "Reconnecting" }
  if (approval) return { activity: "Approval", waitingReason: "Waiting for approval" }
  if (input) return { activity: "Input", waitingReason: "Waiting for your answer" }
  if (retrying) return { activity: "Retrying", waitingReason: "Waiting to retry" }
  const waits = []
  if (subagents) waits.push(subagents === 1 ? "a subagent" : `${subagents} subagents`)
  if (steps) waits.push("steps")
  if (waits.length)
    return { activity: "Waiting", waitingReason: `Waiting for ${waits.join(" and ")}` }
  if (busy) return { activity: "Working" }
  return { activity: outcome === "failed" ? "Failed" : null }
}

export function backgroundActivity(event: OpenCodeEvent): SessionActivity | null | undefined {
  switch (event.type) {
    case "session.execution.started":
    case "session.step.started":
    case "permission.replied":
    case "form.replied":
    case "form.cancelled":
      return "Working"
    case "session.retry.scheduled":
      return "Retrying"
    case "session.tool.input.started":
      if (event.data.name === "wait_steps") return "Waiting"
      return undefined
    case "session.execution.succeeded":
      return "Done"
    case "session.execution.failed":
      return "Failed"
    case "session.execution.interrupted":
      return null
    default:
      return undefined
  }
}

export function sidebarActivity(
  status: ChatSessionStatus,
  activity: SessionActivity | null | undefined,
  active: boolean
) {
  if (activity === "Done") return active ? null : activity
  if (active && activity !== undefined) return activity
  if (activity && activity !== "Working" && activity !== "Reconnecting") return activity
  if (status === "idle") return null
  return status === "retry" ? "Retrying" : "Working"
}
