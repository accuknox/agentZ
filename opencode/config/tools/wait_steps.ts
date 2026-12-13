import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { zGetStepsQuery } from "../lib/gateway"
import type { Inputs } from "../lib/input"
import {
  attempts,
  latest,
  latestOf,
  MAX_WAIT_SECONDS,
  readSteps,
  renderReceived,
  waitFor,
  waitSummary,
  writer,
  zUntil,
} from "../lib/steps"

const input = z.object({
  step_ids: zGetStepsQuery.shape.step_id.describe("Exact attempts to wait for."),
  names: zGetStepsQuery.shape.name.describe("Steps to wait for, by their latest attempt."),
  until: zUntil.describe(
    '"all": return once every listed step has finished. "any": once one has (at once if one already has).'
  ),
  timeout: z
    .number()
    .int()
    .min(0)
    .max(MAX_WAIT_SECONDS)
    .optional()
    .describe(
      `Longest wait in seconds, at most ${MAX_WAIT_SECONDS}. Default ${MAX_WAIT_SECONDS}. 0 checks once.`
    ),
})

export default (ctx: Plugin.Context, inputs: Inputs) =>
  ({
    name: "wait_steps",
    description: [
      `Block until steps finish, then report them. Without step_ids or names, waits for every latest attempt not yet reported to you. Returns after at most ${MAX_WAIT_SECONDS} seconds even if steps are still running; then do not wait again: do other work or end your turn, and a <step-results> message resumes this conversation when they finish.`,
      "A <step-results> message never repeats steps this returned.",
    ].join(" "),
    input,
    options: { codemode: false },
    async execute({ step_ids, names, until, timeout }, context) {
      const scope = await writer(ctx, context, inputs)
      const targets = [
        ...(step_ids ? await attempts(scope, step_ids) : []),
        ...(names ? await latestOf(scope, names) : []),
      ]
      if (step_ids === undefined && names === undefined) {
        const { steps } = await readSteps(scope, {})
        targets.push(...latest(steps).filter((step) => !step.delivered))
      }
      const ids = [...new Set(targets.map((step) => step.id))]
      if (ids.length === 0) {
        return { content: "Every step has already been reported to you." }
      }
      await context.progress({ title: `Wait for ${ids.length} step${ids.length === 1 ? "" : "s"}` })
      const received = await waitFor(scope, ids, until, timeout ?? MAX_WAIT_SECONDS)
      return {
        content: renderReceived(waitSummary(ids, received.steps, until), ids, received),
        metadata: { receivedSteps: received.received },
      }
    },
  }) satisfies Info<typeof input>
