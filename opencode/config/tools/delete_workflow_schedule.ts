import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  deleteWorkflowSchedule,
  gatewayError,
  zWorkflowScheduleName,
} from "../lib/gateway"
import { ask } from "../lib/permission"
import { listSchedules } from "../lib/workflow"

const input = z.object({
  name: zWorkflowScheduleName.describe("Exact name of the schedule to delete."),
  confirmed: z
    .boolean()
    .default(false)
    .describe(
      "true only when the person asked in this conversation to delete this schedule. false asks them to confirm first."
    ),
})

export default (ctx: Plugin.Context) =>
  ({
    name: "delete_workflow_schedule",
    description:
      "Delete a schedule, stopping its future runs and their notifications. The workflow it ran stays saved. To stop runs for a while, pause it with update_workflow_schedule instead. Requires an AgentZ connection.",
    input,
    options: { codemode: false },
    async execute({ name, confirmed }, context) {
      await context.progress({ title: `Delete workflow schedule ${name}` })
      if (!confirmed) {
        await ask(ctx, context, {
          action: "delete_workflow_schedule",
          resources: [name],
          save: [],
          metadata: { name },
        })
      }
      const schedule = (await listSchedules(context.signal)).find((item) => item.name === name)
      if (!schedule) {
        throw new Error(`Workflow schedule ${name} does not exist.`)
      }
      const result = await deleteWorkflowSchedule({
        path: { agentName: agentName(), workflowName: schedule.workflow_name, scheduleName: name },
        signal: context.signal,
      })
      if (result.error) {
        throw gatewayError(`Deleting workflow schedule ${name}`, result.error)
      }
      if (result.response?.status === 202) {
        return {
          content: `Saved the deletion of workflow schedule ${name}. The cluster has not applied it yet, so the schedule can still start runs until it does.`,
        }
      }
      return { content: `Deleted workflow schedule ${name}.` }
    },
  }) satisfies Info<typeof input>
