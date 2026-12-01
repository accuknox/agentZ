import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { gatewayError, listAgentDashboards, type DashboardSummary } from "../lib/gateway"

const input = z.object({})

export default {
  name: "list_dashboards",
  description:
    "List dashboards owned by this agent. Use this before creating a dashboard to avoid name conflicts.",
  input,
  options: { codemode: false },
  async execute(_args, context) {
    const agentName = process.env.AGENTZ_AGENT_NAME?.trim() ?? ""
    if (!agentName) {
      throw new Error(
        "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before listing dashboards."
      )
    }
    await context.progress({ title: "List dashboards", agent_name: agentName })
    const dashboards: DashboardSummary[] = []
    let pageToken: string | undefined
    do {
      const result = await listAgentDashboards({
        path: { agentName },
        query: pageToken ? { page_token: pageToken } : undefined,
        signal: context.signal,
        throwOnError: false,
      })
      if (!result.data) {
        throw gatewayError(`Listing dashboards for agent ${agentName}`, result.error)
      }
      dashboards.push(...result.data.dashboards)
      pageToken = result.data.next_page_token || undefined
    } while (pageToken)

    if (dashboards.length === 0) return { content: "No dashboards exist for this agent." }
    return {
      content: dashboards
        .map(
          (dashboard) =>
            `- ${dashboard.name}: ${dashboard.title} (${dashboard.widget_count} widgets)`
        )
        .join("\n"),
    }
  },
} satisfies Info<typeof input>
