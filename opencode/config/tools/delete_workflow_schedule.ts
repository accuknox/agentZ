import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { deleteWorkflowSchedule, zError } from "../lib/gateway"
import { ask } from "../lib/permission"
import { workflowAgentName, workflowErrorOutput } from "../lib/workflow"
import { listWorkflowSchedulesOnce } from "../lib/workflow_schedule"

const input = z.object({
  name: z
    .string()
    .min(1)
    .max(32)
    .regex(/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/)
    .describe("Exact workflow schedule name to delete."),
  confirmed: z
    .boolean()
    .default(false)
    .describe(
      "Set to true only when the user explicitly asked to delete this workflow schedule in the current conversation. " +
        "Leave false to surface a confirmation prompt first."
    ),
})

const description = `
Delete a workflow schedule.

Call the workflow-scheduler skill before deleting a schedule.
Deletion stops future runs and their conversation notifications.
`.trim()

export default (ctx: Plugin.Context) =>
  ({
    name: "delete_workflow_schedule",
    description,
    input,
    options: { codemode: false },
    async execute(args, context) {
      const agentName = workflowAgentName()
      if (!agentName) {
        await context.progress({
          title: "Workflow schedule deletion unavailable",
          reason: "missing_agent_name",
        })
        return {
          content:
            "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using delete_workflow_schedule.",
        }
      }

      await context.progress({
        title: `Delete workflow schedule ${args.name}`,
        agent_name: agentName,
        name: args.name,
      })

      if (!args.confirmed) {
        await ask(ctx, context, {
          action: "delete_workflow_schedule",
          resources: [args.name],
          save: [],
          metadata: {
            agent_name: agentName,
            name: args.name,
          },
        })
      }

      const schedule = await listWorkflowSchedulesOnce(agentName, args.name, context.signal)
      if (!schedule.ok) {
        await context.progress({
          title: "Workflow schedule deletion failed",
          agent_name: agentName,
          name: args.name,
          ...(schedule.metadata ?? {}),
        })
        return { content: schedule.message }
      }

      const result = await deleteWorkflowSchedule({
        path: {
          agentName,
          workflowName: schedule.value.workflow_name,
          scheduleName: args.name,
        },
        signal: context.signal,
        throwOnError: false,
      })
      if (!result.error) {
        await context.progress({
          title: "Workflow schedule deleted",
          agent_name: agentName,
          name: args.name,
        })
        return { content: `Deleted workflow schedule ${args.name} for agent ${agentName}.` }
      }

      const error = zError.safeParse(result.error)
      if (!error.success) {
        await context.progress({
          title: "Workflow schedule deletion failed",
          agent_name: agentName,
          reason: "unexpected_error",
        })
        return {
          content:
            `Workflow schedule deletion failed for agent ${agentName}, and the ` +
            "service returned an unexpected error shape.",
        }
      }

      await context.progress({
        title: "Workflow schedule deletion failed",
        agent_name: agentName,
        name: args.name,
        code: error.data.code,
        errors: error.data.errors ?? [],
      })
      return { content: workflowErrorOutput(error.data) }
    },
  }) satisfies Info<typeof input>
