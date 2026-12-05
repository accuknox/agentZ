import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { agentName, gatewayError, listWorkflowSummaries } from "../lib/gateway"

const input = z.object({})

export default {
  name: "list_workflows",
  description:
    "List every saved workflow with its name, title, lock state and summary. Use get_workflow to read a workflow's nodes and edges.",
  input,
  options: { codemode: false },
  async execute(_, context) {
    await context.progress({ title: "List workflows" })
    const result = await listWorkflowSummaries({
      path: { agentName: agentName() },
      signal: context.signal,
      throwOnError: false,
    })
    if (!result.data) {
      throw gatewayError("Listing workflows", result.error)
    }
    if (result.data.length === 0) {
      return { content: "No saved workflows exist." }
    }
    return {
      content: result.data
        .map(
          ({ workflow_name, title, lock, summary }) =>
            `- name: ${workflow_name}, title: ${title}, locked: ${lock.locked}, summary: ${summary}`
        )
        .join("\n"),
    }
  },
} satisfies Info<typeof input>
