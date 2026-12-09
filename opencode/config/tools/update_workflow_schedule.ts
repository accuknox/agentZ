import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  gatewayError,
  updateWorkflowSchedule,
  zJsonValue,
  zUpdateWorkflowScheduleRequest,
  zWorkflowName,
  zWorkflowScheduleName,
} from "../lib/gateway"
import { scheduleInputs } from "../lib/workflow"

const { shape } = zUpdateWorkflowScheduleRequest
const input = z.object({
  name: zWorkflowScheduleName.describe("Schedule to update."),
  workflow_name: zWorkflowName.describe("Saved workflow the schedule runs."),
  schedule: shape.schedule.describe("New cron expression for when the workflow runs."),
  inputs: z
    .record(z.string(), zJsonValue)
    .optional()
    .describe("New run inputs for a typed-input workflow. Omit for a workflow without inputs."),
  arbitrary_json: z
    .string()
    .optional()
    .describe(
      'New JSON-encoded run input for an arbitrary_json workflow, such as {"message":"hello","count":42}. Use instead of inputs.'
    ),
  timeout_seconds: shape.timeout_seconds.describe(
    "Longest a scheduled run may take, in seconds. 0 means no timeout."
  ),
})

export default {
  name: "update_workflow_schedule",
  description:
    "Replace a workflow schedule's cron expression, inputs and timeout. Load the workflow-scheduler skill first. Give every setting, since omitted inputs are cleared. Conversation delivery stays as it is.",
  input,
  options: { codemode: false },
  async execute({ name, workflow_name, schedule, timeout_seconds, ...args }, context) {
    await context.progress({ title: `Update workflow schedule ${name}` })
    const result = await updateWorkflowSchedule({
      path: { agentName: agentName(), workflowName: workflow_name, scheduleName: name },
      body: { schedule: schedule.trim(), inputs: scheduleInputs(args), timeout_seconds },
      signal: context.signal,
      throwOnError: false,
    })
    if (!result.data) {
      throw gatewayError(`Updating workflow schedule ${name}`, result.error)
    }
    return {
      content: `Updated workflow schedule ${result.data.name}. It runs workflow ${result.data.workflow_name} on schedule ${result.data.schedule}.`,
    }
  },
} satisfies Info<typeof input>
