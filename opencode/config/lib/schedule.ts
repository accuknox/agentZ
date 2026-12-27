import type { ToolContext } from "@opencode/plugin/promise/tool"

import {
  agentName,
  createWorkflow,
  gatewayError,
  getWorkflow,
  type Workflow,
  type WorkflowSchedule,
} from "./gateway"
import { operationID } from "./operation"
import { listSchedules } from "./workflow"

const promptGoal = "Carry out the instructions and report the result."

const localDateTime = /^(\d{4})-(\d{2})-(\d{2})[T ](\d{2}):(\d{2})(?::(\d{2}))?$/

/**
 * The instant a run_at value names. A value without an offset, such as 2026-12-22T17:00, is a
 * wall-clock time in timeZone.
 */
export function runAtInstant(value: string, timeZone: string): Date {
  const text = value.trim()
  const local = localDateTime.exec(text)
  if (!local) {
    const instant = new Date(text)
    if (Number.isNaN(instant.getTime())) {
      throw new Error(
        `run_at ${JSON.stringify(value)} is not a date and time such as 2026-12-22T17:00.`
      )
    }
    return instant
  }
  const [year, month, day, hour, minute, second] = local.slice(1).map((part) => Number(part ?? 0))
  const wall = Date.UTC(year, month - 1, day, hour, minute, second)
  // The zone's offset can differ on either side of a transition, so correct twice.
  let instant = wall - zoneOffset(wall, timeZone)
  instant = wall - zoneOffset(instant, timeZone)
  return new Date(instant)
}

/** How far timeZone's wall clock is ahead of UTC at instant, in milliseconds. */
function zoneOffset(instant: number, timeZone: string) {
  const parts = new Intl.DateTimeFormat("en-US", {
    timeZone,
    hourCycle: "h23",
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    second: "2-digit",
  }).formatToParts(new Date(instant))
  const field = (type: string) => Number(parts.find((part) => part.type === type)?.value)
  const wall = Date.UTC(
    field("year"),
    field("month") - 1,
    field("day"),
    field("hour"),
    field("minute"),
    field("second")
  )
  return wall - Math.floor(instant / 1000) * 1000
}

/**
 * Whether a saved schedule has the timing a create request asked for, so a retry after a lost
 * response can adopt it. runAt is an ISO instant. A schedule saved without a zone uses UTC.
 */
export function sameTiming(
  saved: WorkflowSchedule,
  workflowName: string,
  schedule: string | undefined,
  runAt: string | undefined,
  timeZone: string | undefined
) {
  const savedRunAt = saved.run_at ? new Date(saved.run_at).toISOString() : undefined
  return (
    saved.workflow_name === workflowName &&
    saved.schedule === schedule &&
    savedRunAt === runAt &&
    (saved.time_zone || "UTC") === (timeZone?.trim() || "UTC")
  )
}

/** A time as people in timeZone read it, such as "Mon, 22 Dec 2026, 17:00 Asia/Kolkata". */
export function localTime(time: string | Date, timeZone = "UTC") {
  const options = {
    weekday: "short",
    day: "numeric",
    month: "short",
    year: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    hourCycle: "h23",
  } as const
  try {
    return `${new Intl.DateTimeFormat("en-GB", { ...options, timeZone }).format(new Date(time))} ${timeZone}`
  } catch {
    // A zone this runtime does not know must not hide every other schedule from a listing.
    return `${new Intl.DateTimeFormat("en-GB", { ...options, timeZone: "UTC" }).format(new Date(time))} UTC (saved zone ${timeZone} is unknown)`
  }
}

/** One line per fact a person needs about a schedule. */
export function describeSchedule(schedule: WorkflowSchedule, sessionID?: string) {
  const timeZone = schedule.time_zone ?? "UTC"
  const timing = schedule.run_at
    ? `once at ${localTime(schedule.run_at, timeZone)}`
    : `cron ${JSON.stringify(schedule.schedule)} in ${timeZone}`
  let next = "none"
  if (schedule.next_run_at) next = localTime(schedule.next_run_at, timeZone)
  else if (schedule.suspend) next = "none while paused"
  else if (schedule.run_at) next = "none, it already ran"
  let delivery = "not posted to any conversation"
  if (schedule.delivery) {
    delivery =
      schedule.delivery.session_id === sessionID
        ? "posted to this conversation"
        : "posted to another conversation"
  }
  const lines = [
    `- ${schedule.name}: runs workflow ${schedule.workflow_name} ${timing}`,
    `  paused: ${schedule.suspend}, next run: ${next}, results: ${delivery}`,
    `  timeout_seconds: ${schedule.timeout_seconds}, inputs: ${JSON.stringify(schedule.inputs)}`,
  ]
  if (schedule.pending_change) {
    lines.push(
      `  the requested ${schedule.pending_change.action} has not reached the cluster yet, so runs still follow the settings above`
    )
  }
  return lines.join("\n")
}

function promptWorkflow(name: string, prompt: string) {
  const firstLine = prompt.trim().split("\n")[0] ?? prompt
  const title = name.replaceAll("-", " ")
  return {
    workflow_name: name,
    title: title.charAt(0).toUpperCase() + title.slice(1),
    summary: firstLine.length > 200 ? `${firstLine.slice(0, 199)}…` : firstLine,
    nodes: [
      {
        name: "task",
        instructions: prompt.trim(),
        goal: promptGoal,
        done_criteria: "The instructions are carried out and the result is reported.",
      },
    ],
    edges: [],
  }
}

/** Whether a prompt schedule saved workflow, rather than someone building it by hand. */
export function isPromptWorkflow(workflow: Workflow) {
  return (
    workflow.nodes.length === 1 &&
    workflow.edges.length === 0 &&
    workflow.nodes[0]?.goal === promptGoal
  )
}

/**
 * Saves prompt as the one-node workflow named name. A retry after a lost response finds the same
 * workflow and reuses it. Any other workflow of that name is a conflict.
 */
export async function savePromptWorkflow(name: string, prompt: string, context: ToolContext) {
  const { signal } = context
  const body = promptWorkflow(name, prompt)
  const created = await createWorkflow({
    headers: { "Idempotency-Key": operationID(context, "create_prompt") },
    path: { agentName: agentName() },
    body,
    signal,
  })
  if (created.data) return
  if (created.response?.status !== 409) {
    throw gatewayError(`Saving the prompt of schedule ${name}`, created.error)
  }
  const { data: existing } = await getWorkflow({
    path: { agentName: agentName(), workflowName: name },
    signal,
  })
  if (existing && isPromptWorkflow(existing)) {
    if (existing.nodes[0]?.instructions === prompt.trim()) return
    // A deleted prompt schedule leaves its workflow behind. Take it over rather than run its old prompt.
    const schedules = await listSchedules(signal)
    if (!schedules.some((schedule) => schedule.workflow_name === name)) {
      await replacePrompt(name, prompt, context)
      return
    }
  }
  throw new Error(
    `A workflow named ${name} already exists. Choose another schedule name, or give workflow_name ${name} to schedule that workflow.`
  )
}

/** Replaces the prompt of a prompt workflow, keeping the rest of its definition. */
export async function replacePrompt(name: string, prompt: string, context: ToolContext) {
  const { signal } = context
  const path = { agentName: agentName(), workflowName: name }
  const current = await getWorkflow({ path, signal })
  if (!current.data) {
    throw gatewayError(`Reading workflow ${name}`, current.error)
  }
  const [node] = current.data.nodes
  if (!node || !isPromptWorkflow(current.data)) {
    throw new Error(
      `Schedule runs workflow ${name}, which was built as a workflow rather than saved from a prompt, so it has no prompt to replace. Revise it with create_workflow instead.`
    )
  }
  const { workflow_name, title, inputs, arbitrary_json } = current.data
  const result = await createWorkflow({
    headers: { "Idempotency-Key": operationID(context, "replace_prompt") },
    path: { agentName: agentName() },
    body: {
      replace: true,
      workflow_name,
      title,
      summary: promptWorkflow(name, prompt).summary,
      inputs,
      arbitrary_json,
      nodes: [{ ...node, instructions: prompt.trim() }],
      edges: [],
    },
    signal,
  })
  if (!result.data) {
    throw gatewayError(`Saving the prompt of workflow ${name}`, result.error)
  }
}
