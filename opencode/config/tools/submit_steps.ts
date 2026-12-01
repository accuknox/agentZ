import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { gatewayErrorOutput, submitSteps, zError, zSubmitStepsRequest } from "../lib/gateway"
import { workflowAgentName } from "../lib/workflow"

const input = z
  .object({
    workflow_name: z.string().min(1).max(32).describe("Workflow that owns this run."),
    workflowrun_name: z.string().min(1).max(253).describe("WorkflowRun to add steps to."),
  })
  .extend(zSubmitStepsRequest.shape)

export default {
  name: "submit_steps",
  description: [
    "Run a batch of steps in parallel for the current workflow node and get their step ids back immediately; it never waits for them.",
    "A script step runs its script; a subagent step runs a headless sub-agent on its prompt, with one of your sandbox's models (your default model unless model names another), your MCP tools and the sandbox's skills, but no workflow tools or skills you wrote. Its result is its final answer, and it stores its transcript as the output transcript.",
    "Each step runs in its own pod with your image, packages and allowed hosts, but without your files or credentials.",
    "Steps in a batch run in parallel unless depends_on names other steps of the same batch; one failure does not stop independent steps. Steps never retry.",
    "Steps queue while your Organisation's quota is in use. timeout_seconds counts only running time, never time spent queued.",
    "Files: a script finds each input at $AGENTZ_INPUTS/<name> (an upload, or a declared output or log of a Succeeded step from an earlier batch); it writes each declared output to $AGENTZ_OUTPUTS/<name> (a directory output is stored as one archive, at most 5 GiB per file) and may write a small JSON result (at most 64 KiB) to $AGENTZ_RESULT.",
    "batch_key makes the call safe to retry: resubmitting the same batch_key and steps returns the same ids, while different steps under a used batch_key are rejected.",
    "To redo a finished step, submit a step with retry_of set to its id: give no other field to run it unchanged (inputs and outputs included), or only the fields to change (for example a repaired script). The redo is a new step; the original keeps its result and get_steps links the two. A redo has no depends_on unless you give it.",
    "Cancel a batch you no longer need with cancel_steps.",
    "wait_for_steps returns results when steps finish; once your turn ends, finished steps are notified instead.",
  ].join(" "),
  input,
  options: { codemode: false },
  async execute({ workflow_name, workflowrun_name, ...body }, context) {
    const agentName = workflowAgentName()
    if (!agentName) {
      throw new Error(
        "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using submit_steps."
      )
    }
    await context.progress({
      title: `Submit ${body.steps.length} steps`,
      workflowrun_name,
      batch_key: body.batch_key,
    })
    const result = await submitSteps({
      path: { agentName, workflowName: workflow_name, runName: workflowrun_name },
      body,
      throwOnError: false,
    })
    if (result.data) {
      const ids = result.data.steps.map((step) => `- ${step.name}: ${step.id}`)
      return {
        content: [`Submitted batch ${result.data.batch_id}. Step ids:`, ...ids].join("\n"),
        metadata: { batch_id: result.data.batch_id },
      }
    }
    const error = zError.safeParse(result.error)
    if (!error.success) {
      throw new Error(
        "Submitting steps failed because the gateway returned an invalid error response."
      )
    }
    throw new Error(`Submitting steps failed.\n${gatewayErrorOutput(error.data)}`)
  },
} satisfies Info<typeof input>
