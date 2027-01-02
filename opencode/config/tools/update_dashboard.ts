import type { Plugin } from "@opencode/plugin"
import type { Info } from "@opencode/plugin/promise/tool"

import {
  agentName,
  gatewayError,
  updateDashboard,
  zCreateDashboardRequest,
  zDashboardRevisionQuery,
} from "../lib/gateway"
import { ask } from "../lib/permission"

const input = zCreateDashboardRequest.extend({
  revision: zDashboardRevisionQuery.describe("Current revision from get_dashboard."),
})

export default (ctx: Plugin.Context) =>
  ({
    name: "update_dashboard",
    description:
      "Replace a dashboard in the supplied widget order. Reordering and title or width edits keep data. Removing or redefining widgets drops their data. Requires an AgentZ connection.",
    input,
    options: { codemode: false },
    async execute({ revision, ...body }, context) {
      await ask(ctx, context, {
        action: "dashboard.update",
        resources: [body.name],
        save: [],
        metadata: { dashboard_name: body.name, revision },
      })
      const result = await updateDashboard({
        path: { agentName: agentName(), dashboardName: body.name },
        headers: { "Idempotency-Key": `${context.messageID}:${context.id}` },
        query: { revision },
        body,
        signal: context.signal,
      })
      if (!result.data) throw gatewayError(`Updating dashboard ${body.name}`, result.error)
      return { content: JSON.stringify(result.data) }
    },
  }) satisfies Info<typeof input>
