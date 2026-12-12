import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  latestOf,
  MAX_WAIT_SECONDS,
  readSteps,
  renderSteps,
  waitFor,
  zName,
  zUntil,
} from "../lib/steps"
import { runRequest } from "../lib/workflow"

const input = z.object({
  names: z
    .array(zName)
    .max(500)
    .optional()
    .describe(
      "Steps to wait for. Default: every step not yet reported to you by a wait, a cancel or a <step-results> message."
    ),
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

export default (ctx: Plugin.Context) =>
  ({
    name: "wait_steps",
    description: [
      `Block until steps finish, then report them: until "all" returns once every listed step has finished, "any" once one has. Returns after at most ${MAX_WAIT_SECONDS} seconds even if steps are still running. Then do not wait again: end your turn, and a <step-results> message wakes you when they finish.`,
      "A <step-results> message never repeats steps reported here or by cancel.",
    ].join(" "),
    input,
    options: { codemode: false },
    async execute({ names, until, timeout }, context) {
      const run = await runRequest(ctx, context)
      const before = await readSteps(run)
      const steps = names
        ? latestOf(before, names)
        : [...before.latest.values()].filter((step) => !step.delivered)
      if (steps.length === 0) {
        return { content: "Every step has already been reported to you." }
      }
      await context.progress({ title: `Wait for ${steps.length} steps` })
      const waited = await waitFor(run, steps, until, timeout ?? MAX_WAIT_SECONDS)
      return { content: renderSteps(waited.summary, waited.run, waited.steps, waited.notified) }
    },
  }) satisfies Info<typeof input>
