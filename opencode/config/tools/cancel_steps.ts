import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { cancelStepBatch, gatewayError } from "../lib/gateway"
import { latestOf, readSteps, receive, renderSteps, zName } from "../lib/steps"
import { runRequest } from "../lib/workflow"

const input = z.object({
  names: z.array(zName).min(1).max(500).describe("Steps you no longer need."),
})

export default (ctx: Plugin.Context) =>
  ({
    name: "cancel_steps",
    description: [
      "Cancel steps you no longer need. Queued steps never start and running steps stop; finished steps keep their results.",
      "Steps started in the same call and connected to a named step through inputs or after are canceled with it. Returns exactly the steps it canceled. Calling it again is safe.",
    ].join(" "),
    input,
    options: { codemode: false },
    async execute({ names }, context) {
      const run = await runRequest(ctx, context)
      const before = await readSteps(run)
      const named = latestOf(before, names)
      await context.progress({ title: `Cancel ${names.join(", ")}` })
      const results = await Promise.all(
        [...new Set(named.map((step) => step.batch_id))].map((batchId) =>
          cancelStepBatch({ ...run, path: { ...run.path, batchId }, throwOnError: false })
        )
      )
      const failed = results.find((result) => !result.data)
      if (failed) {
        throw gatewayError("Cancelling steps", failed.error)
      }
      const stopped = results.flatMap((result) => result.data!.steps)
      const confirmed = results.every((result) => result.response?.status === 200)
      const label = (id: string) => before.byId.get(id)?.name ?? id
      const done = named
        .filter((step) => !stopped.includes(step.id))
        .map((step) => `${step.name} (${step.status})`)
      const finished = done.length > 0 ? ` Already finished: ${done.join(", ")}.` : ""
      if (!confirmed) {
        return {
          content: `Canceling ${stopped.map(label).join(", ")}, but their cleanup is still under way. Call cancel_steps again to confirm.${finished}`,
        }
      }
      // Claiming them keeps a <step-results> message from repeating them.
      const { steps } = await receive(run, stopped)
      const canceled =
        stopped.length === 0
          ? "Canceled nothing."
          : `Canceled ${stopped.length} step${stopped.length === 1 ? "" : "s"}: ${stopped.map(label).join(", ")}.`
      return { content: renderSteps(canceled + finished, before, steps) }
    },
  }) satisfies Info<typeof input>
