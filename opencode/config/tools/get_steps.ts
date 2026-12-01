import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { gatewayErrorOutput, getSteps, zError } from "../lib/gateway"
import { renderSteps } from "../lib/steps"
import { workflowAgentName } from "../lib/workflow"

const input = z.object({
  workflow_name: z.string().min(1).max(32).describe("Workflow that owns this run."),
  workflowrun_name: z.string().min(1).max(253).describe("WorkflowRun whose steps to inspect."),
  step_ids: z
    .array(z.string().min(1).max(128))
    .max(100)
    .optional()
    .describe("Only report these step ids. Omit to report every step of the run."),
})

export default {
  name: "get_steps",
  description: [
    "Report the status of the run's steps: Queued (with the reason, and the queue position while waiting for quota), Running, Succeeded, Failed (with the reason) or Canceled.",
    "Finished scripts include their exit code. Redone steps show what they retry and what retried them.",
  ].join(" "),
  input,
  options: { codemode: false },
  async execute({ workflow_name, workflowrun_name, step_ids }, context) {
    const agentName = workflowAgentName()
    if (!agentName) {
      throw new Error(
        "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using get_steps."
      )
    }
    await context.progress({ title: "Check steps", workflowrun_name })
    const result = await getSteps({
      path: { agentName, workflowName: workflow_name, runName: workflowrun_name },
      query: { step_id: step_ids },
      throwOnError: false,
    })
    if (result.data) {
      return { content: renderSteps(result.data) }
    }
    const error = zError.safeParse(result.error)
    if (!error.success) {
      throw new Error(
        "Reading steps failed because the gateway returned an invalid error response."
      )
    }
    throw new Error(`Reading steps failed.\n${gatewayErrorOutput(error.data)}`)
  },
} satisfies Info<typeof input>
