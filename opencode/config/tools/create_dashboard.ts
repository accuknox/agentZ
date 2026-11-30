import type { Info } from "@opencode/plugin/promise/tool"

import {
  createDashboard,
  gatewayErrorOutput,
  zCreateDashboardRequest,
  zError,
} from "../lib/gateway"

const input = zCreateDashboardRequest

export default {
  name: "create_dashboard",
  description: `Create an immutable dashboard definition. Load and follow the built-in "dashboard-creator" skill first. If the definition must change later, delete and recreate the dashboard.`,
  input,
  options: { codemode: false },
  async execute(body, context) {
    const agentName = process.env.AGENTZ_AGENT_NAME?.trim() ?? ""
    if (!agentName) {
      throw new Error(
        "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before creating a dashboard."
      )
    }
    await context.progress({
      title: `Create dashboard ${body.name}`,
      agent_name: agentName,
      dashboard_name: body.name,
      widget_count: body.widgets.length,
    })
    const result = await createDashboard({
      path: { agentName },
      body,
      throwOnError: false,
    })
    if (result.data) {
      const revisions = result.data.widgets
        .map((widget) => `${widget.name}=${widget.data_revision}`)
        .join(", ")
      return { content: `Created dashboard ${result.data.name}. Data revisions: ${revisions}.` }
    }
    const error = zError.safeParse(result.error)
    if (!error.success) {
      throw new Error(
        `Creating dashboard ${body.name} for agent ${agentName} failed because the gateway returned an invalid error response.`
      )
    }
    await context.progress({
      title: `Create dashboard ${body.name} failed`,
      agent_name: agentName,
      dashboard_name: body.name,
      code: error.data.code,
      errors: error.data.errors ?? [],
    })
    throw new Error(
      `Creating dashboard ${body.name} for agent ${agentName} failed.\n${gatewayErrorOutput(error.data)}`
    )
  },
} satisfies Info<typeof input>
