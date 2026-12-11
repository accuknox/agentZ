import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  gatewayError,
  updateWorkflowSchedule,
  zUpdateWorkflowScheduleRequest,
  zWorkflowName,
  zWorkflowScheduleName,
} from "../lib/gateway"
import { runInputArgs, runInputs } from "../lib/workflow"

const { shape } = zUpdateWorkflowScheduleRequest
const input = z.object({
  name: zWorkflowScheduleName.describe("Schedule to update."),
  workflow_name: zWorkflowName.describe("Saved workflow the schedule runs."),
  schedule: shape.schedule.describe("New cron expression for when the workflow runs."),
  ...runInputArgs,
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
      body: { schedule: schedule.trim(), inputs: runInputs(args), timeout_seconds },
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
