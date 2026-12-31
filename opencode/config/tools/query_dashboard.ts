import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  gatewayError,
  listDashboardTableRows,
  queryDashboard,
  zDashboardName,
  zDashboardWidgetName,
  zListDashboardTableRowsQuery,
  zQueryDashboardRequest,
  zQueryDashboardQuery,
} from "../lib/gateway"

const input = z.object({
  dashboard_name: zDashboardName,
  charts: zQueryDashboardRequest.extend(zQueryDashboardQuery.shape).optional(),
  table: zListDashboardTableRowsQuery.extend({ widget_name: zDashboardWidgetName }).optional(),
})

export default {
  name: "query_dashboard",
  description:
    "Read a dashboard's charts for a time range or one page of a table. Supply either charts or table. Requires an AgentZ connection.",
  input,
  options: { codemode: false },
  async execute({ dashboard_name, charts, table }, context) {
    const path = { agentName: agentName(), dashboardName: dashboard_name }
    const signal = context.signal
    if (table && !charts) {
      const { widget_name, ...query } = table
      const result = await listDashboardTableRows({
        path: { ...path, widgetName: widget_name },
        query,
        signal,
      })
      if (!result.data) throw gatewayError(`Reading table ${widget_name}`, result.error)
      return { content: JSON.stringify(result.data) }
    }
    if (!charts || table) throw new Error("Supply either charts or table.")
    const { revision, ...body } = charts
    const result = await queryDashboard({ path, body, query: { revision }, signal })
    if (!result.data) throw gatewayError(`Querying dashboard ${dashboard_name}`, result.error)
    return { content: JSON.stringify(result.data) }
  },
} satisfies Info<typeof input>
