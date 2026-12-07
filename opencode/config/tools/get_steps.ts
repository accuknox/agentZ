import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { latestOf, readSteps, renderSteps, zName } from "../lib/steps"
import { runRequest } from "../lib/workflow"

const input = z.object({
  names: z
    .array(zName)
    .max(500)
    .optional()
    .describe("Steps to report. Default: every step of the run."),
})

export default (ctx: Plugin.Context) =>
  ({
    name: "get_steps",
    description:
      "Report the latest attempt of steps without waiting: Queued (with the reason), Running, Succeeded, Failed (with the reason) or Canceled, with exit code, result and output refs.",
    input,
    options: { codemode: false },
    async execute({ names }, context) {
      const run = await runRequest(ctx, context)
      await context.progress({ title: "Check steps" })
      const steps = await readSteps(run)
      if (steps.latest.size === 0) {
        return { content: "This run has no steps yet." }
      }
      return {
        content: renderSteps(
          "",
          steps,
          names ? latestOf(steps, names) : [...steps.latest.values()]
        ),
      }
    },
  }) satisfies Info<typeof input>
