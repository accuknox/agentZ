import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"

import { gatewayError, submitSteps, zSubmitStepsRequest } from "../lib/gateway"
import { runRequest } from "../lib/workflow"

const input = zSubmitStepsRequest

export default (ctx: Plugin.Context) =>
  ({
    name: "submit_steps",
    description: [
      "Run a batch of steps in parallel for the current workflow node and get their step ids back immediately; it never waits for them.",
      "A script step runs its script. A subagent step runs a headless sub-agent on its prompt, with one of your sandbox's models (your default model unless model names another), your MCP tools and the sandbox's skills.",
      "A sub-agent gets no workflow tools and no skills you wrote. Its result is its final answer, and its transcript is stored as the output named transcript.",
      "Each step runs in its own pod with your image, packages and allowed hosts, but without your files or credentials.",
      "Steps in a batch run in parallel unless depends_on names other steps of the same batch; one failure does not stop independent steps. Steps never retry.",
      "Steps queue while your Organisation's quota is in use. timeout_seconds counts only running time, never time spent queued or starting.",
      "A script finds each input at $AGENTZ_INPUTS/<name>. An input is an upload, or a declared output or log of a Succeeded step from an earlier batch.",
      "A script writes each declared output to $AGENTZ_OUTPUTS/<name>, at most 5 GiB per file; a directory output is stored as one archive. It may also write a JSON result of at most 64 KiB to $AGENTZ_RESULT.",
      "batch_key makes the call safe to retry. Resubmitting the same batch_key and steps returns the same ids; the gateway rejects different steps under a used batch_key.",
      "To redo a finished step, submit a step with retry_of set to its id. Give no other field to run it unchanged, inputs and outputs included, or give only the fields to change, such as a repaired script.",
      "The redo is a new step. The original keeps its result, and get_steps links the two. A redo has no depends_on unless you give it.",
      "Cancel a batch you no longer need with cancel_steps.",
      "wait_for_steps returns results when steps finish. Once your turn ends, a <step-results> message reports finished steps instead.",
    ].join(" "),
    input,
    options: { codemode: false },
    async execute(body, context) {
      const run = await runRequest(ctx, context)
      await context.progress({
        title: `Submit ${body.steps.length} steps`,
        workflowrun_name: run.path.runName,
        batch_key: body.batch_key,
      })
      const result = await submitSteps({ ...run, body, throwOnError: false })
      if (result.data) {
        const ids = result.data.steps.map((step) => `- ${step.name}: ${step.id}`)
        return {
          content: [`Submitted batch ${result.data.batch_id}. Step ids:`, ...ids].join("\n"),
          metadata: { batch_id: result.data.batch_id },
        }
      }
      throw gatewayError("Submitting steps", result.error)
    },
  }) satisfies Info<typeof input>
