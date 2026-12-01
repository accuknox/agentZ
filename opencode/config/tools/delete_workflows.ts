import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { deleteWorkflows, type DeleteWorkflowsRequest, zError } from "../lib/gateway"
import { ask } from "../lib/permission"
import { workflowAgentName, workflowErrorOutput } from "../lib/workflow"

const input = z.object({
  workflow_names: z
    .array(
      z
        .string()
        .min(1)
        .max(32)
        .regex(/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/)
    )
    .min(1)
    .describe("Exact saved workflow names to delete. Multiple names are allowed."),
  confirmed: z
    .boolean()
    .default(false)
    .describe(
      "Set to true only when the user explicitly asked to delete these workflows in the current conversation. " +
        "Leave false to surface a confirmation prompt before deletion."
    ),
})

const description = `
Delete one or more workflows.

Guidelines:

- If the user explicitly asked to delete the workflows, set confirmed to true.
- If deletion is only inferred from cleanup, replacement, or reorganization intent, leave confirmed as false so the tool surfaces a confirmation prompt first.
- Deletion is strict. If any named workflow does not exist, the entire call fails and nothing is deleted.

Example:

The user says "delete the repo-triage and incident-intake workflows". Call delete_workflows tool with:

- workflow_names: ["repo-triage", "incident-intake"]
- confirmed: true
`.trim()

export default (ctx: Plugin.Context) =>
  ({
    name: "delete_workflows",
    description,
    input,
    options: { codemode: false },
    async execute(args, context) {
      const agentName = workflowAgentName()
      if (!agentName) {
        await context.progress({
          title: "Workflow deletion unavailable",
          reason: "missing_agent_name",
        })
        return {
          content:
            "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using delete_workflows.",
        }
      }

      const workflowNames = Array.from(new Set(args.workflow_names))

      await context.progress({
        title: `Delete workflows for ${agentName}`,
        agent_name: agentName,
        workflow_names: workflowNames,
      })

      if (!args.confirmed) {
        await ask(ctx, context, {
          action: "delete_workflows",
          resources: workflowNames,
          save: [],
          metadata: {
            agent_name: agentName,
            workflow_names: workflowNames,
          },
        })
      }

      const body = {
        workflow_names: workflowNames,
      } satisfies DeleteWorkflowsRequest

      const result = await deleteWorkflows({
        path: {
          agentName,
        },
        body,
        signal: context.signal,
        throwOnError: false,
      })
      if (!result.error) {
        await context.progress({
          title: "Workflows deleted",
          agent_name: agentName,
          workflow_names: workflowNames,
          deleted_count: workflowNames.length,
        })
        return {
          content: `Deleted workflows ${workflowNames.map((name) => `"${name}"`).join(", ")} for agent ${agentName}.`,
        }
      }

      const error = zError.safeParse(result.error)
      if (!error.success) {
        await context.progress({
          title: "Workflow deletion failed",
          agent_name: agentName,
          reason: "unexpected_error",
        })
        return {
          content: `Workflow deletion failed for agent ${agentName}, and the service returned an unexpected error shape.`,
        }
      }

      await context.progress({
        title: "Workflow deletion failed",
        agent_name: agentName,
        workflow_names: workflowNames,
        code: error.data.code,
        errors: error.data.errors ?? [],
      })
      return { content: workflowErrorOutput(error.data) }
    },
  }) satisfies Info<typeof input>
