import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { agentName, deleteDashboard, gatewayError, zDashboardName } from "../lib/gateway"
import { ask } from "../lib/permission"

const input = z.object({ dashboard_name: zDashboardName })

export default (ctx: Plugin.Context) =>
  ({
    name: "delete_dashboard",
    description:
      "Delete a dashboard definition and all its data. Use it to replace a definition or to clear corrupt stored data.",
    input,
    options: { codemode: false },
    async execute({ dashboard_name }, context) {
      await ask(ctx, context, {
        action: "dashboard.delete",
        resources: [dashboard_name],
        save: [],
        metadata: { dashboard_name },
      })
      const result = await deleteDashboard({
        path: { agentName: agentName(), dashboardName: dashboard_name },
        signal: context.signal,
        throwOnError: false,
      })
      if (result.error) {
        throw gatewayError(`Deleting dashboard ${dashboard_name}`, result.error)
      }
      return { content: `Deleted dashboard ${dashboard_name}.` }
    },
  }) satisfies Info<typeof input>
