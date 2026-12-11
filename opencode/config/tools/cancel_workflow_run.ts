import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  cancelWorkflowRun,
  gatewayError,
  zWorkflowName,
  zWorkflowRunName,
} from "../lib/gateway"

const input = z.object({
  workflow_name: zWorkflowName.describe("Workflow of the run."),
  run_name: zWorkflowRunName.describe("Run to cancel."),
})

export default {
  name: "cancel_workflow_run",
  description:
    "Cancel a workflow run. Its session stops and its unfinished steps are canceled. Finished steps keep their results.",
  input,
  options: { codemode: false },
  async execute({ workflow_name, run_name }, context) {
    await context.progress({ title: `Cancel run ${run_name}` })
    const result = await cancelWorkflowRun({
      path: { agentName: agentName(), workflowName: workflow_name, runName: run_name },
      signal: context.signal,
      throwOnError: false,
    })
    if (result.response?.status === 409) {
      return { content: `Run ${run_name} had already finished.` }
    }
    if (result.error) {
      throw gatewayError(`Canceling run ${run_name}`, result.error)
    }
    return { content: `Canceled run ${run_name}.` }
  },
} satisfies Info<typeof input>
