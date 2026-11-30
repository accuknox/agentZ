import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { gatewayErrorOutput, getDashboard, zDashboardName, zError } from "../lib/gateway"

const input = z.object({ dashboard_name: zDashboardName })

export default {
  name: "get_dashboard",
  description:
    "Get a dashboard definition and each widget data_revision. Always call this before publishing data.",
  input,
  options: { codemode: false },
  async execute(args, context) {
    const agentName = process.env.AGENTZ_AGENT_NAME?.trim() ?? ""
    if (!agentName) {
      throw new Error(
        "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before getting a dashboard."
      )
    }
    await context.progress({
      title: `Get dashboard ${args.dashboard_name}`,
      agent_name: agentName,
      dashboard_name: args.dashboard_name,
    })
    const result = await getDashboard({
      path: { agentName, dashboardName: args.dashboard_name },
      throwOnError: false,
    })
    if (result.data) return { content: JSON.stringify(result.data, null, 2) }
    const error = zError.safeParse(result.error)
    if (!error.success) {
      throw new Error(
        `Getting dashboard ${args.dashboard_name} for agent ${agentName} failed because the gateway returned an invalid error response.`
      )
    }
    await context.progress({
      title: `Get dashboard ${args.dashboard_name} failed`,
      agent_name: agentName,
      dashboard_name: args.dashboard_name,
      code: error.data.code,
      errors: error.data.errors ?? [],
    })
    throw new Error(
      `Getting dashboard ${args.dashboard_name} for agent ${agentName} failed.\n${gatewayErrorOutput(error.data)}`
    )
  },
} satisfies Info<typeof input>
