import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  gatewayError,
  updateWorkflowSchedule,
  zUpdateWorkflowScheduleRequest,
  zWorkflowScheduleName,
} from "../lib/gateway"
import { operationID } from "../lib/operation"
import { describeSchedule, replacePrompt, runAtInstant } from "../lib/schedule"
import { listSchedules, runInputArgs, runInputs } from "../lib/workflow"

const { shape } = zUpdateWorkflowScheduleRequest
const input = z.object({
  name: zWorkflowScheduleName.describe("Schedule to change."),
  prompt: z
    .string()
    .min(1)
    .max(16384)
    .optional()
    .describe(
      "New instructions for every run, replacing the whole prompt. Only for a schedule created from a prompt."
    ),
  schedule: z
    .string()
    .optional()
    .describe("New cron expression. Makes a one-off schedule recurring."),
  run_at: z
    .string()
    .optional()
    .describe(
      "Local date and time to run once, such as 2026-12-22T17:00, in time_zone or the saved one. Makes a recurring schedule one-off."
    ),
  time_zone: z
    .string()
    .min(1)
    .optional()
    .describe(
      "New IANA time zone. A one-off schedule keeps its instant unless run_at is given too."
    ),
  paused: z
    .boolean()
    .optional()
    .describe("true pauses future runs without deleting anything. false resumes them."),
  ...runInputArgs,
  timeout_seconds: shape.timeout_seconds.describe(
    "Longest a run may take, in seconds. 0 means no timeout."
  ),
})

export default {
  name: "update_workflow_schedule",
  description:
    "Change, pause or resume a schedule. Give only what changes. Everything left out, including where results go, stays as it is. Requires an AgentZ connection.",
  input,
  options: { codemode: false },
  async execute(
    { name, prompt, schedule, run_at, time_zone, paused, timeout_seconds, ...args },
    context
  ) {
    await context.progress({ title: `Update schedule ${name}` })
    const current = (await listSchedules(context.signal)).find((item) => item.name === name)
    if (!current) {
      throw new Error(`Schedule ${name} does not exist.`)
    }
    if (prompt) {
      await replacePrompt(current.workflow_name, prompt, context)
    }
    const hasInputs = args.inputs !== undefined || args.arbitrary_json !== undefined
    const zone = time_zone ?? current.time_zone ?? "UTC"
    const result = await updateWorkflowSchedule({
      headers: {
        "Idempotency-Key": operationID(context, "update_workflow_schedule"),
        "If-Match": current.revision,
      },
      path: { agentName: agentName(), workflowName: current.workflow_name, scheduleName: name },
      body: {
        schedule: schedule?.trim(),
        run_at: run_at ? runAtInstant(run_at, zone).toISOString() : undefined,
        time_zone,
        suspend: paused,
        inputs: hasInputs ? runInputs(args) : undefined,
        timeout_seconds,
      },
      signal: context.signal,
    })
    if (result.response?.status === 409 && current.revision) {
      throw new Error(
        `Schedule ${name} changed or has a pending edit. Keep your input and list the schedules again before retrying.`
      )
    }
    if (!result.data) {
      throw gatewayError(`Updating schedule ${name}`, result.error)
    }
    const lines = ["Saved schedule:", describeSchedule(result.data, context.sessionID)]
    if (prompt || hasInputs) {
      lines.push(
        "Its work changed, so its next run has no earlier result to compare against and reports what it finds."
      )
    }
    return { content: lines.join("\n") }
  },
} satisfies Info<typeof input>
