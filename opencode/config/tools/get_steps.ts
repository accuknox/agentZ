import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import type { Inputs } from "../lib/input"

import { zGetStepsQuery } from "../lib/gateway"
import { budget, reader, readSteps, renderBatches, runName, tally, where } from "../lib/steps"

const defaultLimit = 50
const detailLimit = 10

const input = z.object({
  run_name: runName,
  step_ids: zGetStepsQuery.shape.step_id.describe(
    "Exact attempts to show, including superseded ones."
  ),
  names: zGetStepsQuery.shape.name.describe("Steps to show, with every attempt of each."),
  detail: zGetStepsQuery.shape.detail.describe(
    "Also show each attempt's exact script or prompt, environment, node and timeout, and its whole result preview."
  ),
  offset: zGetStepsQuery.shape.offset.describe("Attempts to skip, for the next page."),
  limit: zGetStepsQuery.shape.limit.describe(
    `Attempts per page. Default ${defaultLimit}, or ${detailLimit} with detail.`
  ),
})

export default (ctx: Plugin.Context, inputs: Inputs) =>
  ({
    name: "get_steps",
    description: [
      "Show step attempts without waiting, grouped by the run_steps call that started them: status, queue position, exit code, times, tokens, retry lineage, inputs, outputs and result.",
      "Reads your own steps, or a workflow run's with run_name. Read logs, outputs and truncated results with artifact_get.",
    ].join(" "),
    input,
    options: { codemode: false },
    async execute({ run_name, step_ids, names, detail, offset = 0, limit }, context) {
      const scope = await reader(ctx, context, inputs, run_name)
      await context.progress({ title: "Check steps" })
      const page = limit ?? (detail ? detailLimit : defaultLimit)
      const {
        batches,
        steps,
        total = steps.length,
      } = await readSteps(scope, {
        step_id: step_ids,
        name: names,
        detail,
        offset,
        limit: page,
      })
      if (steps.length === 0) {
        return {
          content:
            total === 0
              ? `No matching steps in ${where(scope)}.`
              : `No attempts after offset ${offset}. There are ${total}.`,
        }
      }
      const shown = `Attempts ${offset + 1}-${offset + steps.length} of ${total} in ${where(scope)}: ${tally(steps)}.`
      const more =
        offset + steps.length < total
          ? `\n\nMore: call again with offset ${offset + steps.length}.`
          : ""
      return {
        content: `${shown}\n\n${renderBatches(batches, steps, budget(), detail)}${more}`,
      }
    },
  }) satisfies Info<typeof input>
