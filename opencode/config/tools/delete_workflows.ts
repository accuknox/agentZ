import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { agentName, deleteWorkflows, gatewayError, zDeleteWorkflowsRequest } from "../lib/gateway"
import { operationID } from "../lib/operation"
import { ask } from "../lib/permission"

const input = z.object({
  workflow_names: zDeleteWorkflowsRequest.shape.workflow_names.describe(
    "Exact names of the saved workflows to delete."
  ),
  confirmed: z
    .boolean()
    .default(false)
    .describe(
      "true only when the person asked in this conversation to delete these workflows, not when you infer it from cleanup or replacement. false asks them to confirm first."
    ),
})

export default (ctx: Plugin.Context) =>
  ({
    name: "delete_workflows",
    description:
      "Delete saved workflows. If any named workflow does not exist, nothing is deleted. Requires an AgentZ connection.",
    input,
    options: { codemode: false },
    async execute({ workflow_names, confirmed }, context) {
      const names = [...new Set(workflow_names)]
      await context.progress({ title: `Delete workflows ${names.join(", ")}` })
      if (!confirmed) {
        await ask(ctx, context, {
          action: "delete_workflows",
          resources: names,
          save: [],
          metadata: { workflow_names: names },
        })
      }
      const result = await deleteWorkflows({
        path: { agentName: agentName() },
        headers: { "Idempotency-Key": operationID(context, "delete_workflows") },
        body: { workflow_names: names },
        signal: context.signal,
      })
      if (result.error) {
        throw gatewayError("Deleting workflows", result.error)
      }
      if (result.response?.status === 202) {
        return {
          content: `Deletion requested for workflows ${names.join(", ")}. The cluster has yet to apply it. Check the workflow list after reconnecting.`,
        }
      }
      return { content: `Deleted workflows ${names.join(", ")}.` }
    },
  }) satisfies Info<typeof input>
