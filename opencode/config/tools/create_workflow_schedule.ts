import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  createWorkflowRun,
  createWorkflowSchedule,
  gatewayError,
  listWorkflowRuns,
  zCreateWorkflowScheduleRequest,
  zWorkflowName,
} from "../lib/gateway"
import { operationID } from "../lib/operation"
import { describeSchedule, runAtInstant, sameTiming, savePromptWorkflow } from "../lib/schedule"
import { listSchedules, runInputArgs, runInputs } from "../lib/workflow"

const { shape } = zCreateWorkflowScheduleRequest
const input = z.object({
  name: shape.name.describe("Schedule name, a DNS label such as golang-issues-digest."),
  prompt: z
    .string()
    .min(1)
    .max(16384)
    .optional()
    .describe(
      "Complete instructions for every run, which sees nothing of this conversation, including any condition for staying quiet, such as only when something changed or only on problems. Saved as a one-step workflow named after the schedule."
    ),
  workflow_name: zWorkflowName.optional().describe("Saved workflow to run instead of a prompt."),
  schedule: z
    .string()
    .optional()
    .describe(
      "Cron expression for a recurring schedule, read in time_zone, such as 0 9 * * 1 for Mondays at 09:00."
    ),
  run_at: z
    .string()
    .optional()
    .describe(
      "Local date and time in time_zone to run once, such as 2026-12-22T17:00. The schedule completes after that run."
    ),
  time_zone: z
    .string()
    .min(1)
    .describe(
      "IANA time zone the timing is in, such as Europe/Berlin. Use the time_zone in the sender marker unless the person names another. Without either, use UTC and say so."
    ),
  run_now: z
    .boolean()
    .optional()
    .describe(
      "Also start one run now, with the same side effects as any run, so leave it off for reminders and for actions the person wants only later. It records the baseline later runs compare against, so it reports what it finds even when the prompt asks only for changes."
    ),
  ...runInputArgs,
  timeout_seconds: shape.timeout_seconds.describe(
    "Longest a run may take, in seconds. 0 means no timeout. Defaults to 3600."
  ),
})

export default {
  name: "create_workflow_schedule",
  description:
    "Schedule work to run unattended, by cron or once at a set time. Results, failures and skipped runs are posted to this conversation, except runs that stay quiet. Give one of prompt or workflow_name, and one of schedule or run_at. Returns the saved schedule with its next run. Requires an AgentZ connection.",
  input,
  options: { codemode: false },
  async execute(
    { name, prompt, workflow_name, schedule, run_at, time_zone, run_now, timeout_seconds, ...args },
    context
  ) {
    if (!prompt === !workflow_name) {
      throw new Error("Give prompt or workflow_name, not both.")
    }
    if (!schedule === !run_at) {
      throw new Error("Give schedule or run_at, not both.")
    }
    await context.progress({ title: `Create schedule ${name}` })
    const workflowName = workflow_name ?? name
    if (prompt) {
      await savePromptWorkflow(name, prompt, context)
    }
    const hasInputs = args.inputs !== undefined || args.arbitrary_json !== undefined
    const runAt = run_at ? runAtInstant(run_at, time_zone).toISOString() : undefined
    const result = await createWorkflowSchedule({
      headers: { "Idempotency-Key": operationID(context, "create_workflow_schedule") },
      path: { agentName: agentName(), workflowName },
      body: {
        context_session_id: context.sessionID,
        name,
        schedule: schedule?.trim(),
        run_at: runAt,
        time_zone,
        inputs: hasInputs ? runInputs(args) : undefined,
        timeout_seconds,
      },
      signal: context.signal,
    })
    let saved = result.data
    let startedBefore = false
    if (!saved && result.response?.status === 409) {
      // A retry after a lost response finds the schedule it created.
      const existing = (await listSchedules(context.signal)).find((item) => item.name === name)
      if (!existing || !sameTiming(existing, workflowName, schedule?.trim(), runAt, time_zone)) {
        throw new Error(
          `A schedule named ${name} already exists with other settings. Choose another name, or change it with update_workflow_schedule.`
        )
      }
      saved = existing
      // The lost response may have followed its first run too.
      const runs = await listWorkflowRuns({
        path: { agentName: agentName(), workflowName },
        query: { trigger_type: "Schedule", schedule_name: name, limit: 1 },
        signal: context.signal,
      })
      if (!runs.data) {
        throw gatewayError(`Listing runs of schedule ${name}`, runs.error)
      }
      startedBefore = runs.data.workflow_runs.length > 0
    }
    if (!saved) {
      throw gatewayError(`Creating schedule ${name}`, result.error)
    }
    const lines = ["Saved schedule:", describeSchedule(saved, context.sessionID)]
    if (run_now && !startedBefore) {
      const run = await createWorkflowRun({
        headers: { "Idempotency-Key": operationID(context, "run_workflow_schedule") },
        path: { agentName: agentName(), workflowName, scheduleName: name },
        signal: context.signal,
      })
      if (!run.data) {
        throw gatewayError(`Starting the first run of schedule ${name}`, run.error)
      }
      lines.push(
        saved.delivery
          ? `Started its first run, ${run.data.name}. Its result arrives in this conversation when it ends, so end your turn instead of waiting for it.`
          : `Started its first run, ${run.data.name}. Follow it with get_workflow_run, giving workflow_name "${workflowName}" and run_name "${run.data.name}".`
      )
    }
    return { content: lines.join("\n") }
  },
} satisfies Info<typeof input>
