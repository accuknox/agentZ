import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { agentName, type DashboardSummary, gatewayError, listAgentDashboards } from "../lib/gateway"

const input = z.object({})

export default {
  name: "list_dashboards",
  description: "List this agent's dashboards. Check the names before creating a dashboard.",
  input,
  options: { codemode: false },
  async execute(_, context) {
    await context.progress({ title: "List dashboards" })
    const dashboards: DashboardSummary[] = []
    let page_token: string | undefined
    do {
      const result = await listAgentDashboards({
        path: { agentName: agentName() },
        query: { page_token },
        signal: context.signal,
        throwOnError: false,
      })
      if (!result.data) {
        throw gatewayError("Listing dashboards", result.error)
      }
      dashboards.push(...result.data.dashboards)
      page_token = result.data.next_page_token || undefined
    } while (page_token)

    if (dashboards.length === 0) {
      return { content: "No dashboards exist for this agent." }
    }
    return {
      content: dashboards
        .map(({ name, title, widget_count }) => `- ${name}: ${title} (${widget_count} widgets)`)
        .join("\n"),
    }
  },
} satisfies Info<typeof input>
