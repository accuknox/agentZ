import type { Info } from "@opencode/plugin/promise/tool"

import { agentName, createDashboard, gatewayError, zCreateDashboardRequest } from "../lib/gateway"

const input = zCreateDashboardRequest

export default {
  name: "create_dashboard",
  description:
    "Create a dashboard definition. Load the dashboard-creator skill first. Use update_dashboard for edits. Requires an AgentZ connection.",
  input,
  options: { codemode: false },
  async execute(body, context) {
    await context.progress({ title: `Create dashboard ${body.name}` })
    const result = await createDashboard({
      path: { agentName: agentName() },
      headers: { "Idempotency-Key": `${context.messageID}:${context.id}` },
      body,
      signal: context.signal,
    })
    if (!result.data) {
      throw gatewayError(`Creating dashboard ${body.name}`, result.error)
    }
    const revisions = result.data.widgets
      .map((widget) => `${widget.name}=${widget.data_revision}`)
      .join(", ")
    return { content: `Created dashboard ${result.data.name}. Data revisions: ${revisions}.` }
  },
} satisfies Info<typeof input>
