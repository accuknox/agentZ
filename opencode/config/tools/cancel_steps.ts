import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { cancelStepBatch, gatewayError, zStepBatchId } from "../lib/gateway"
import { renderCancel } from "../lib/steps"
import { runRequest } from "../lib/workflow"

const input = z.object({
  batch_id: zStepBatchId.describe("Batch to cancel, as returned by submit_steps."),
})

export default (ctx: Plugin.Context) =>
  ({
    name: "cancel_steps",
    description: [
      "Cancel a whole batch of steps you no longer need. Its queued steps never start and its running steps stop. Steps that already finished keep their result.",
      "It reports which steps it stopped, which then show as Canceled. Calling it again is safe.",
      "To cancel steps on their own later, submit them as their own batch.",
    ].join(" "),
    input,
    options: { codemode: false },
    async execute({ batch_id }, context) {
      const run = await runRequest(ctx, context)
      await context.progress({
        title: `Cancel batch ${batch_id}`,
        workflowrun_name: run.path.runName,
        batch_id,
      })
      const result = await cancelStepBatch({
        ...run,
        path: { ...run.path, batchId: batch_id },
        throwOnError: false,
      })
      if (result.data) {
        return {
          content: renderCancel(result.data, result.response?.status === 200),
          metadata: { batch_id, canceled: result.data.steps },
        }
      }
      throw gatewayError("Cancelling steps", result.error)
    },
  }) satisfies Info<typeof input>
