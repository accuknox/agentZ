import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  gatewayError,
  startWorkflowRun,
  zJsonValue,
  zStartWorkflowRunRequest,
  zWorkflowName,
} from "../lib/gateway"
import { runInputs } from "../lib/workflow"

const input = z.object({
  workflow_name: zWorkflowName.describe("Saved workflow to run."),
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
  timeout_seconds: zStartWorkflowRunRequest.shape.timeout_seconds.describe(
    "Longest the run may take, in seconds. 0 means no timeout. Default 3600."
  ),
})

export default {
  name: "start_workflow_run",
  description:
    "Start a run of a saved workflow now. It runs in its own session while you keep working.",
  input,
  options: { codemode: false },
  async execute({ workflow_name, timeout_seconds, ...args }, context) {
    await context.progress({ title: `Start ${workflow_name}` })
    const result = await startWorkflowRun({
      path: { agentName: agentName(), workflowName: workflow_name },
      headers: { "Idempotency-Key": context.id },
      body: { inputs: runInputs(args), timeout_seconds },
      signal: context.signal,
      throwOnError: false,
    })
    if (!result.data) {
      throw gatewayError(`Starting ${workflow_name}`, result.error)
    }
    const { name, status } = result.data
    return {
      content: `Started run ${name} of ${workflow_name}. It is ${status}. Follow it with get_workflow_run and get_steps, giving workflow_name "${workflow_name}" and run_name "${name}".`,
    }
  },
} satisfies Info<typeof input>
