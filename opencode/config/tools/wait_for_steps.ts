import { setTimeout } from "node:timers/promises"

import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { gatewayError, getSteps, receiveSteps, zStepId } from "../lib/gateway"
import { isFinished, renderReceived } from "../lib/steps"
import { runRequest } from "../lib/workflow"

const pollMilliseconds = 3000

const input = z.object({
  step_ids: z.array(zStepId).min(1).max(100).describe("Steps to wait for."),
  timeout_seconds: z
    .number()
    .int()
    .min(0)
    .max(3600)
    .describe("Longest wait. 0 checks once without waiting."),
})

export default (ctx: Plugin.Context) =>
  ({
    name: "wait_for_steps",
    description: [
      "Block until the listed steps finish or timeout_seconds passes, then return their results; on timeout the result says which steps are still running.",
      "Results returned here are never notified again.",
      "Instead of waiting you can end your turn: steps that finish are then notified with the start of their results, which wakes you, and get_steps reads them in full.",
    ].join(" "),
    input,
    options: { codemode: false },
    async execute({ step_ids, timeout_seconds }, context) {
      const run = await runRequest(ctx, context)
      const ids = [...new Set(step_ids)]
      await context.progress({
        title: `Wait for ${ids.length} steps`,
        workflowrun_name: run.path.runName,
      })
      const deadline = Date.now() + timeout_seconds * 1000
      // Polling never claims a result, so an aborted wait loses nothing.
      for (;;) {
        const status = await getSteps({ ...run, query: { step_id: ids }, throwOnError: false })
        if (!status.data) {
          throw gatewayError("Reading steps", status.error)
        }
        const known = new Set(status.data.steps.map((step) => step.id))
        const unknown = ids.filter((id) => !known.has(id))
        if (unknown.length > 0) {
          throw new Error(
            `This run has no steps ${unknown.join(", ")}. Use the ids submit_steps returned.`
          )
        }
        const remaining = deadline - Date.now()
        if (remaining <= 0 || status.data.steps.every(isFinished)) {
          break
        }
        await setTimeout(Math.min(pollMilliseconds, remaining), undefined, {
          signal: context.signal,
        })
      }
      const received = await receiveSteps({ ...run, body: { step_ids: ids }, throwOnError: false })
      if (!received.data) {
        throw gatewayError("Receiving steps", received.error)
      }
      return { content: renderReceived(received.data) }
    },
  }) satisfies Info<typeof input>
