import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { cancelStepBatch, gatewayErrorOutput, zError } from "../lib/gateway"
import { renderCancel } from "../lib/steps"
import { workflowAgentName } from "../lib/workflow"

const input = z.object({
  workflow_name: z.string().min(1).max(32).describe("Workflow that owns this run."),
  workflowrun_name: z.string().min(1).max(253).describe("WorkflowRun the batch belongs to."),
  batch_id: z.string().min(1).max(63).describe("Batch to cancel, as returned by submit_steps."),
})

export default {
  name: "cancel_steps",
  description: [
    "Cancel a whole batch of steps you no longer need: its queued steps never start and its running steps stop. Steps that already finished keep their result.",
    "It reports which steps it stopped, which then show as Canceled. Calling it again is safe.",
    "To cancel steps on their own later, submit them as their own batch.",
  ].join(" "),
  input,
  options: { codemode: false },
  async execute({ workflow_name, workflowrun_name, batch_id }, context) {
    const agentName = workflowAgentName()
    if (!agentName) {
      throw new Error(
        "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using cancel_steps."
      )
    }
    await context.progress({ title: `Cancel batch ${batch_id}`, workflowrun_name, batch_id })
    const result = await cancelStepBatch({
      path: {
        agentName,
        workflowName: workflow_name,
        runName: workflowrun_name,
        batchId: batch_id,
      },
      signal: context.signal,
      throwOnError: false,
    })
    if (result.data) {
      return {
        content: renderCancel(result.data, result.response?.status === 200),
        metadata: { batch_id, canceled: result.data.steps },
      }
    }
    const error = zError.safeParse(result.error)
    if (!error.success) {
      throw new Error(
        "Cancelling steps failed because the gateway returned an invalid error response."
      )
    }
    throw new Error(`Cancelling steps failed.\n${gatewayErrorOutput(error.data)}`)
  },
} satisfies Info<typeof input>
