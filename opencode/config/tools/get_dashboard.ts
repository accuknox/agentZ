import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { agentName, gatewayError, getDashboard, zDashboardName } from "../lib/gateway"

const input = z.object({ dashboard_name: zDashboardName })

export default {
  name: "get_dashboard",
  description:
    "Read a dashboard definition and each widget's data_revision. Call it before publishing data.",
  input,
  options: { codemode: false },
  async execute({ dashboard_name }, context) {
    await context.progress({ title: `Get dashboard ${dashboard_name}` })
    const result = await getDashboard({
      path: { agentName: agentName(), dashboardName: dashboard_name },
      signal: context.signal,
      throwOnError: false,
    })
    if (!result.data) {
      throw gatewayError(`Reading dashboard ${dashboard_name}`, result.error)
    }
    return { content: JSON.stringify(result.data, null, 2) }
  },
} satisfies Info<typeof input>
