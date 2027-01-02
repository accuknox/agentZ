import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  gatewayError,
  startWorkflowRun,
  zStartWorkflowRunRequest,
  zWorkflowName,
} from "../lib/gateway"
import type { Inputs } from "../lib/input"
import { runInputArgs, runInputs } from "../lib/workflow"

const input = z.object({
  workflow_name: zWorkflowName.describe("Saved workflow to run."),
  ...runInputArgs,
  continue_run: zStartWorkflowRunRequest.shape.continue_run.describe(
    "Failed run of this workflow to continue, from the notice this conversation received. The new run keeps its inputs, so omit them, and does only what remains. Use it once whatever blocked the run is resolved."
  ),
  timeout_seconds: zStartWorkflowRunRequest.shape.timeout_seconds.describe(
    "Longest the run may take, in seconds. 0 means no timeout. Default 3600."
  ),
})

export default (ctx: Plugin.Context, inputs: Inputs) =>
  ({
    name: "start_workflow_run",
    description:
      "Start a run of a saved workflow now, in its own session. Started from a conversation, its result arrives there when it ends.",
    input,
    options: { codemode: false },
    async execute({ workflow_name, continue_run, timeout_seconds, ...args }, context) {
      if (continue_run && (args.inputs || args.arbitrary_json !== undefined)) {
        throw new Error("Omit the inputs. A continued run keeps those of continue_run.")
      }
      // Read before any call, so an interrupted one cannot pick up a later turn's input.
      const input = await inputs.input(context.sessionID)
      await context.progress({ title: `Start ${workflow_name}` })
      // Only a conversation, not a sub-agent session, can receive the result.
      const { parentID } = await ctx.session.get({ sessionID: context.sessionID })
      const delivery = parentID ? undefined : { session_id: context.sessionID }
      const result = await startWorkflowRun({
        path: { agentName: agentName(), workflowName: workflow_name },
        headers: { "Idempotency-Key": context.id, "X-AgentZ-Input-ID": input },
        body: {
          delivery,
          continue_run,
          inputs: continue_run ? undefined : runInputs(args),
          timeout_seconds,
        },
        signal: context.signal,
      })
      if (!result.data) {
        throw gatewayError(`Starting ${workflow_name}`, result.error)
      }
      const { name, status } = result.data
      const follow = delivery
        ? "Its result arrives in this conversation when it ends, so keep working or end your turn instead of polling it."
        : `Follow it with get_workflow_run, giving workflow_name "${workflow_name}" and run_name "${name}", and its steps with get_steps, giving run_name "${name}".`
      return { content: `Started run ${name} of ${workflow_name}. It is ${status}. ${follow}` }
    },
  }) satisfies Info<typeof input>
