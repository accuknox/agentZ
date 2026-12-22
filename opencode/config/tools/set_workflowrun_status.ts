import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  gatewayError,
  patchWorkflowRunNodeStatus,
  patchWorkflowRunStatus,
  zPatchWorkflowRunStatusRequest,
  zWorkflowNodeName,
  zWorkflowRunNodePatchPhase,
} from "../lib/gateway"
import { runRequest } from "../lib/workflow"

const input = z.object({
  mode: z
    .enum(["run", "node"])
    .describe("node sets one node's phase. run sets the whole run's final phase, once."),
  node_name: zWorkflowNodeName.optional().describe("Node to update. Required when mode is node."),
  phase: zWorkflowRunNodePatchPhase.describe(
    "New phase of the node, or the run's final phase: Succeeded or Failed."
  ),
  message: zPatchWorkflowRunStatusRequest.shape.message.describe(
    "For a node, its outcome or failure in one line. For the run, its result report. Put longer detail in a file and cite its path."
  ),
  observation: zPatchWorkflowRunStatusRequest.shape.observation.describe(
    "Run mode, scheduled runs: a short, stable summary of what this run found, which the next run compares against."
  ),
  quiet: zPatchWorkflowRunStatusRequest.shape.quiet.describe(
    "Run mode, scheduled runs that succeeded: true when nothing meets the workflow's reporting condition, so nobody is notified. Failed runs are always delivered."
  ),
})

const statusQueues = new Map<string, Promise<void>>()

function waitTurn(previous: Promise<void>, signal?: AbortSignal): Promise<void> {
  if (!signal) return previous
  if (signal.aborted) return Promise.reject(signal.reason)
  return new Promise((resolve, reject) => {
    const onAbort = () => reject(signal.reason)
    signal.addEventListener("abort", onAbort, { once: true })
    void previous.then(() => {
      signal.removeEventListener("abort", onAbort)
      resolve()
    })
  })
}

/**
 * Serializes status writes per session so overlapping retries cannot let a
 * terminal run PATCH overtake an earlier node PATCH.
 */
export function enqueueStatusWrite<T>(
  key: string,
  signal: AbortSignal | undefined,
  task: () => Promise<T>
): Promise<T> {
  const previous = statusQueues.get(key) ?? Promise.resolve()
  const run = waitTurn(previous, signal).then(() => {
    signal?.throwIfAborted()
    return task()
  })
  const settled = run.then(
    () => undefined,
    () => undefined
  )
  const tail = previous.then(() => settled)
  statusQueues.set(key, tail)
  void tail.finally(() => {
    if (statusQueues.get(key) === tail) {
      statusQueues.delete(key)
    }
  })
  return run
}

export default (ctx: Plugin.Context) =>
  ({
    name: "set_workflowrun_status",
    description:
      'Report this workflow run\'s progress. With mode "node", set phase "Running" before you start a node, "Succeeded" or "Failed" as soon as it finishes, and "Skipped" for each node the workflow does not take. With mode "run", set phase "Succeeded" or "Failed" exactly once, after the whole workflow finishes. Its message is the result delivered to whoever started or subscribed to the run: the outcome, what it covered out of what, exceptions such as failed, skipped, unreadable or missing items, and the absolute paths of deliverables, or the steps and outputs holding them. Cite only deliverables you checked exist.',
    input,
    options: { codemode: false },
    async execute({ mode, node_name, phase, message, observation, quiet }, context) {
      if (mode === "node") {
        if (!node_name) {
          throw new Error("node_name is required when mode is node.")
        }
        return enqueueStatusWrite(context.sessionID, context.signal, async () => {
          const run = await runRequest(ctx, context)
          await context.progress({ title: `Mark node ${node_name} ${phase.toLowerCase()}` })
          const result = await patchWorkflowRunNodeStatus({
            ...run,
            path: { ...run.path, nodeName: node_name },
            body: { phase, message },
          })
          if (result.error) {
            throw gatewayError(`Marking node ${node_name} ${phase}`, result.error)
          }
          return { content: `Marked node ${node_name} ${phase.toLowerCase()}.` }
        })
      }

      if (phase !== "Succeeded" && phase !== "Failed") {
        throw new Error('mode "run" only accepts phase Succeeded or Failed.')
      }
      return enqueueStatusWrite(context.sessionID, context.signal, async () => {
        const run = await runRequest(ctx, context)
        await context.progress({ title: `Mark run ${phase.toLowerCase()}` })
        const result = await patchWorkflowRunStatus({
          ...run,
          body: { phase, message, observation, quiet },
        })
        if (result.error) {
          throw gatewayError(`Marking the run ${phase}`, result.error)
        }
        return { content: `Marked workflow run ${run.path.runName} ${phase.toLowerCase()}.` }
      })
    },
  }) satisfies Info<typeof input>
