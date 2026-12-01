import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { gatewayError, getSteps, zStepId } from "../lib/gateway"
import { renderSteps } from "../lib/steps"
import { runRequest } from "../lib/workflow"

const input = z.object({
  step_ids: z
    .array(zStepId)
    .max(100)
    .optional()
    .describe("Only report these step ids. Omit to report every step of the run."),
})

export default (ctx: Plugin.Context) =>
  ({
    name: "get_steps",
    description: [
      "Report the status of the run's steps: Queued (with the reason, and the queue position while waiting for quota), Running, Succeeded, Failed (with the reason) or Canceled.",
      "Finished scripts include their exit code. Redone steps show what they retry and what retried them.",
    ].join(" "),
    input,
    options: { codemode: false },
    async execute({ step_ids }, context) {
      const run = await runRequest(ctx, context)
      await context.progress({ title: "Check steps", workflowrun_name: run.path.runName })
      const result = await getSteps({ ...run, query: { step_id: step_ids }, throwOnError: false })
      if (result.data) {
        return { content: renderSteps(result.data) }
      }
      throw gatewayError("Reading steps", result.error)
    },
  }) satisfies Info<typeof input>
