import { setTimeout } from "node:timers/promises"

import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { gatewayErrorOutput, getSteps, receiveSteps, zError } from "../lib/gateway"
import { isFinished, renderReceived } from "../lib/steps"
import { workflowAgentName } from "../lib/workflow"

const pollMilliseconds = 3000

const input = z.object({
  workflow_name: z.string().min(1).max(32).describe("Workflow that owns this run."),
  workflowrun_name: z.string().min(1).max(253).describe("WorkflowRun the steps belong to."),
  step_ids: z.array(z.string().min(1).max(128)).min(1).max(100).describe("Steps to wait for."),
  timeout_seconds: z
    .number()
    .int()
    .min(0)
    .max(3600)
    .describe("Longest wait. 0 checks once without waiting."),
})

function gatewayFailure(action: string, error: unknown) {
  const parsed = zError.safeParse(error)
  if (!parsed.success) {
    return new Error(`${action} failed because the gateway returned an invalid error response.`)
  }
  return new Error(`${action} failed.\n${gatewayErrorOutput(parsed.data)}`)
}

export default {
  name: "wait_for_steps",
  description: [
    "Block until the listed steps finish or timeout_seconds passes, then return their results; on timeout the result says which steps are still running.",
    "Results returned here are never notified again.",
    "Instead of waiting you can end your turn: steps that finish are then notified with the start of their results, which wakes you, and get_steps reads them in full.",
  ].join(" "),
  input,
  options: { codemode: false },
  async execute({ workflow_name, workflowrun_name, step_ids, timeout_seconds }, context) {
    const agentName = workflowAgentName()
    if (!agentName) {
      throw new Error(
        "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using wait_for_steps."
      )
    }
    const ids = [...new Set(step_ids)]
    await context.progress({ title: `Wait for ${ids.length} steps`, workflowrun_name })
    const path = { agentName, workflowName: workflow_name, runName: workflowrun_name }
    const deadline = Date.now() + timeout_seconds * 1000
    // Polling never claims a result, so an aborted wait loses nothing.
    for (;;) {
      const status = await getSteps({
        path,
        query: { step_id: ids },
        signal: context.signal,
        throwOnError: false,
      })
      if (!status.data) {
        throw gatewayFailure("Reading steps", status.error)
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
    const received = await receiveSteps({
      path,
      body: { step_ids: ids },
      signal: context.signal,
      throwOnError: false,
    })
    if (!received.data) {
      throw gatewayFailure("Receiving steps", received.error)
    }
    return { content: renderReceived(received.data) }
  },
} satisfies Info<typeof input>
