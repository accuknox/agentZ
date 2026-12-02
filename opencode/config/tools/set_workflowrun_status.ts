import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  gatewayError,
  patchWorkflowRunNodeStatus,
  patchWorkflowRunStatus,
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
  message: z.string().max(4096).optional().describe("Short summary of the outcome or the failure."),
})

export default (ctx: Plugin.Context) =>
  ({
    name: "set_workflowrun_status",
    description:
      'Report this workflow run\'s progress. With mode "node", set phase "Running" before you start a node, "Succeeded" or "Failed" as soon as it finishes, and "Skipped" for each node the workflow does not take. With mode "run", set phase "Succeeded" or "Failed" exactly once, after the whole workflow finishes.',
    input,
    options: { codemode: false },
    async execute({ mode, node_name, phase, message }, context) {
      const run = await runRequest(ctx, context)
      if (mode === "node") {
        if (!node_name) {
          throw new Error("node_name is required when mode is node.")
        }
        await context.progress({ title: `Mark node ${node_name} ${phase.toLowerCase()}` })
        const result = await patchWorkflowRunNodeStatus({
          ...run,
          path: { ...run.path, nodeName: node_name },
          body: { phase, message },
          throwOnError: false,
        })
        if (result.error) {
          throw gatewayError(`Marking node ${node_name} ${phase}`, result.error)
        }
        return { content: `Marked node ${node_name} ${phase.toLowerCase()}.` }
      }

      if (phase !== "Succeeded" && phase !== "Failed") {
        throw new Error('mode "run" only accepts phase Succeeded or Failed.')
      }
      await context.progress({ title: `Mark run ${phase.toLowerCase()}` })
      const result = await patchWorkflowRunStatus({
        ...run,
        body: { phase, message },
        throwOnError: false,
      })
      if (result.error) {
        throw gatewayError(`Marking the run ${phase}`, result.error)
      }
      return { content: `Marked workflow run ${run.path.runName} ${phase.toLowerCase()}.` }
    },
  }) satisfies Info<typeof input>
