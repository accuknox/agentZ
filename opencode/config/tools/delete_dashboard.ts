import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { deleteDashboard, gatewayErrorOutput, zDashboardName, zError } from "../lib/gateway"
import { ask } from "../lib/permission"

const input = z.object({ dashboard_name: zDashboardName })

export default (ctx: Plugin.Context) =>
  ({
    name: "delete_dashboard",
    description:
      "Delete a dashboard definition and all of its data. Use this to replace an immutable definition or repair corrupt stored data.",
    input,
    options: { codemode: false },
    async execute(args, context) {
      const agentName = process.env.AGENTZ_AGENT_NAME?.trim() ?? ""
      if (!agentName) {
        throw new Error(
          "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before deleting a dashboard."
        )
      }
      await ask(ctx, context, {
        action: "dashboard.delete",
        resources: [args.dashboard_name],
        save: [],
        metadata: { dashboard_name: args.dashboard_name },
      })
      const result = await deleteDashboard({
        path: { agentName, dashboardName: args.dashboard_name },
        throwOnError: false,
      })
      if (!result.error) return { content: `Deleted dashboard ${args.dashboard_name}.` }
      const error = zError.safeParse(result.error)
      if (!error.success) {
        throw new Error(
          `Deleting dashboard ${args.dashboard_name} for agent ${agentName} failed because the gateway returned an invalid error response.`
        )
      }
      await context.progress({
        title: `Delete dashboard ${args.dashboard_name} failed`,
        agent_name: agentName,
        dashboard_name: args.dashboard_name,
        code: error.data.code,
        errors: error.data.errors ?? [],
      })
      throw new Error(
        `Deleting dashboard ${args.dashboard_name} for agent ${agentName} failed.\n${gatewayErrorOutput(error.data)}`
      )
    },
  }) satisfies Info<typeof input>
