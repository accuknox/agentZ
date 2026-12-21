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
import { describeSchedule, runAtInstant, savePromptWorkflow } from "../lib/schedule"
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
      "What every run does, as complete instructions for an unattended run that sees nothing of this conversation: what to check or do, what to report, and when to stay quiet, such as only when something changed. Saved as a one-step workflow named after the schedule. Give prompt or workflow_name."
    ),
  workflow_name: zWorkflowName
    .optional()
    .describe("Saved workflow to run instead of a prompt, for work with several stages."),
  schedule: z
    .string()
    .optional()
    .describe(
      "Cron expression for a recurring schedule, read in time_zone, such as 0 9 * * 1 for Mondays at 09:00. Give schedule or run_at."
    ),
  run_at: z
    .string()
    .optional()
    .describe(
      "Local date and time in time_zone to run once, such as 2026-12-22T17:00. The schedule completes after that run. Give schedule or run_at."
    ),
  time_zone: z
    .string()
    .min(1)
    .describe(
      "IANA time zone the timing is in, such as Europe/Berlin. Use the time_zone in the sender attribution unless the person names another. When neither exists, ask, or use UTC and say so."
    ),
  subscribe: z
    .boolean()
    .optional()
    .describe(
      "Post each run's result to this conversation. Defaults to false, for runs whose output goes elsewhere."
    ),
  run_now: z
    .boolean()
    .optional()
    .describe(
      "Also start one run right away, so the person sees real output and later runs have a baseline to compare against. Set it for digests, checks and watches. Leave it off for reminders, and for runs whose side effects the person did not ask for now."
    ),
  ...runInputArgs,
  timeout_seconds: shape.timeout_seconds.describe(
    "Longest a run may take, in seconds. 0 means no timeout. Defaults to 3600."
  ),
})

export default {
  name: "create_workflow_schedule",
  description:
    "Schedule work to run on its own, recurring by cron or once at a time, and report the next run. For a single task give a prompt. For several stages give a saved workflow_name.",
  input,
  options: { codemode: false },
  async execute(
    {
      name,
      prompt,
      workflow_name,
      schedule,
      run_at,
      time_zone,
      subscribe,
      run_now,
      timeout_seconds,
      ...args
    },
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
      await savePromptWorkflow(name, prompt, context.signal)
    }
    const hasInputs = args.inputs !== undefined || args.arbitrary_json !== undefined
    const runAt = run_at ? runAtInstant(run_at, time_zone).toISOString() : undefined
    const result = await createWorkflowSchedule({
      path: { agentName: agentName(), workflowName },
      body: {
        context_session_id: subscribe ? context.sessionID : undefined,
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
      const savedRunAt = existing?.run_at ? new Date(existing.run_at).toISOString() : undefined
      const same =
        existing?.workflow_name === workflowName &&
        existing.schedule === schedule?.trim() &&
        savedRunAt === runAt
      if (!same) {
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
