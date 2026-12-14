import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { cancelStepBatch, gatewayError, zGetStepsQuery } from "../lib/gateway"
import type { RunStep } from "../lib/gateway/client/types.gen"
import type { Inputs } from "../lib/input"
import { latest, readSteps, receive, renderReceived, where, writer } from "../lib/steps"

const input = z.object({
  step_ids: zGetStepsQuery.shape.step_id.describe("Exact attempts to cancel."),
  names: zGetStepsQuery.shape.name.describe("Steps to cancel, by their latest attempt."),
  preview: z
    .boolean()
    .optional()
    .describe("List the attempts canceling would stop, without canceling anything."),
})

const unfinished = (step: RunStep) => step.status === "Queued" || step.status === "Running"

export default (ctx: Plugin.Context, inputs: Inputs) =>
  ({
    name: "cancel_steps",
    description: [
      "Cancel steps you no longer need. Queued steps never start and running steps stop; finished steps keep their results and files.",
      "A batch, the steps one run_steps call connected through inputs or depends_on, is canceled as a whole, so canceling one step also stops the unfinished steps of its batch. Use preview to see them first. Steps of other batches keep running. Calling it again is safe.",
    ].join(" "),
    input,
    options: { codemode: false },
    async execute({ step_ids, names, preview }, context) {
      if (step_ids === undefined && names === undefined) {
        throw new Error("Give step_ids or names of the steps to cancel.")
      }
      const scope = await writer(ctx, context, inputs)
      const { steps } = await readSteps(scope, {})
      const unknown = [
        ...(step_ids ?? []).filter((id) => !steps.some((step) => step.id === id)),
        ...(names ?? []).filter((name) => !steps.some((step) => step.name === name)),
      ]
      if (unknown.length > 0) {
        throw new Error(`No step ${unknown.join(", ")} in ${where(scope)}.`)
      }
      const named = [
        ...steps.filter((step) => step_ids?.includes(step.id)),
        ...latest(steps).filter((step) => names?.includes(step.name)),
      ]
      const batches = new Set(named.filter(unfinished).map((step) => step.batch_id))
      const affected = steps.filter((step) => batches.has(step.batch_id) && unfinished(step))
      const done = named
        .filter((step) => !unfinished(step))
        .map((step) => `${step.id} (${step.status})`)
      const already = done.length > 0 ? ` Already finished: ${done.join(", ")}.` : ""
      if (affected.length === 0) {
        return { content: `Nothing to cancel.${already}` }
      }
      if (preview) {
        const list = affected.map((step) => step.id).join(", ")
        return { content: `Canceling would stop ${affected.length}: ${list}.${already}` }
      }
      await context.progress({ title: `Cancel ${affected.length} steps` })
      const stopped: string[] = []
      let pending = false
      for (const batchId of batches) {
        const result = await cancelStepBatch({
          path: { ...scope.path, batchId },
          headers: scope.headers,
          signal: scope.signal,
        })
        if (!result.data) {
          throw gatewayError(
            stopped.length > 0 ? `Canceled ${stopped.join(", ")}. Canceling the rest` : "Canceling",
            result.error
          )
        }
        stopped.push(...result.data.steps)
        pending ||= result.response?.status !== 200
      }
      if (pending) {
        return {
          content: `Cancellation of ${stopped.join(", ")} is under way: their pods and queued workloads are still draining. Call cancel_steps again later to confirm.${already}`,
        }
      }
      const received = await receive(scope, stopped)
      return {
        content: renderReceived(`Canceled ${stopped.length}.${already}`, stopped, received),
        metadata: { receivedSteps: received.received },
      }
    },
  }) satisfies Info<typeof input>
