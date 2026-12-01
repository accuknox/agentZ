import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { listWorkflowSummaries } from "../lib/gateway"
import { zError } from "../lib/gateway"
import { workflowAgentName, workflowErrorOutput } from "../lib/workflow"

const description = `
List all saved workflows.

Use this tool when you need to discover which saved workflows already exist before choosing one to inspect, replace, or delete. This returns the workflow name, title, and summary metadata for every saved workflow.

Do NOT use this tool when you need the full workflow graph, nodes, edges, or execution playbook. Use get_workflow for that.

This tool takes no arguments.
`.trim()

const input = z.object({})

export default {
  name: "list_workflows",
  description,
  input,
  options: { codemode: false },
  async execute(_, context) {
    const agentName = workflowAgentName()
    if (!agentName) {
      await context.progress({
        title: "Workflow listing unavailable",
        reason: "missing_agent_name",
      })
      return {
        content:
          "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using list_workflows.",
      }
    }

    await context.progress({ title: `List workflows for ${agentName}`, agent_name: agentName })

    const result = await listWorkflowSummaries({
      path: {
        agentName,
      },
      signal: context.signal,
      throwOnError: false,
    })
    if (result.data) {
      await context.progress({
        title: `Listed workflows for ${agentName}`,
        agent_name: agentName,
        workflow_count: result.data.length,
      })

      if (result.data.length === 0) {
        return { content: `No saved workflows exist for agent ${agentName}.` }
      }

      return {
        content: result.data
          .map(
            (workflow) =>
              `- name: ${workflow.workflow_name}, title: ${workflow.title}, locked: ${workflow.lock.locked}, summary: ${workflow.summary}`
          )
          .join("\n"),
      }
    }

    const error = zError.safeParse(result.error)
    if (!error.success) {
      await context.progress({
        title: "Workflow listing failed",
        agent_name: agentName,
        reason: "unexpected_error",
      })
      return {
        content: `Workflow listing failed for agent ${agentName}, and the service returned an unexpected error shape.`,
      }
    }

    await context.progress({
      title: "Workflow listing failed",
      agent_name: agentName,
      code: error.data.code,
      errors: error.data.errors ?? [],
    })
    return { content: workflowErrorOutput(error.data) }
  },
} satisfies Info<typeof input>
