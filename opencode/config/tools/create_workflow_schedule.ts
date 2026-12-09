import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  createWorkflowSchedule,
  gatewayError,
  zCreateWorkflowScheduleRequest,
  zJsonValue,
  zWorkflowName,
} from "../lib/gateway"
import { scheduleInputs } from "../lib/workflow"

const { shape } = zCreateWorkflowScheduleRequest
const input = z.object({
  subscribe: z
    .boolean()
    .optional()
    .describe("Report each run's result to this conversation for review. Defaults to false."),
  name: shape.name.describe("Schedule name, a DNS label such as nightly-triage."),
  workflow_name: zWorkflowName.describe("Saved workflow the schedule runs."),
  schedule: shape.schedule.describe("Cron expression for when the workflow runs."),
  inputs: z
    .record(z.string(), zJsonValue)
    .optional()
    .describe("Run inputs for a typed-input workflow. Omit for a workflow without inputs."),
  arbitrary_json: z
    .string()
    .optional()
    .describe(
      'JSON-encoded run input for an arbitrary_json workflow, such as {"message":"hello","count":42}. Use instead of inputs.'
    ),
  timeout_seconds: shape.timeout_seconds.describe(
    "Longest a scheduled run may take, in seconds. 0 means no timeout."
  ),
})

export default {
  name: "create_workflow_schedule",
  description:
    "Create a cron schedule that runs a saved workflow. Load the workflow-scheduler skill first, including before choosing whether to subscribe this conversation.",
  input,
  options: { codemode: false },
  async execute({ subscribe, name, workflow_name, schedule, timeout_seconds, ...args }, context) {
    await context.progress({ title: `Create workflow schedule ${name}` })
    const result = await createWorkflowSchedule({
      path: { agentName: agentName(), workflowName: workflow_name },
      body: {
        context_session_id: subscribe ? context.sessionID : undefined,
        name,
        schedule: schedule.trim(),
        inputs: scheduleInputs(args),
        timeout_seconds,
        successful_runs_history_limit: 3,
        failed_runs_history_limit: 3,
      },
      signal: context.signal,
      throwOnError: false,
    })
    if (!result.data) {
      throw gatewayError(`Creating workflow schedule ${name}`, result.error)
    }
    const delivery = result.data.delivery
      ? " This conversation receives each run's result until the schedule is deleted."
      : ""
    return {
      content: `Created workflow schedule ${result.data.name}. It runs workflow ${result.data.workflow_name} on schedule ${result.data.schedule}.${delivery}`,
    }
  },
} satisfies Info<typeof input>
