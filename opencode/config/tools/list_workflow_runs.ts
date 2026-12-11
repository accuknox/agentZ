import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  gatewayError,
  listWorkflowRuns,
  zListWorkflowRunsQuery,
  zWorkflowName,
} from "../lib/gateway"

const { shape } = zListWorkflowRunsQuery
const input = z.object({
  workflow_name: zWorkflowName.describe("Saved workflow whose runs to list."),
  status: shape.status.describe("Only list runs with this status."),
  limit: shape.limit.describe("Most runs to list, newest first. Default 50."),
  page_token: shape.page_token.describe("Continue a listing from its next page_token."),
})

export default {
  name: "list_workflow_runs",
  description:
    "List a workflow's runs, newest first, with status, trigger, times and message. Use get_workflow_run to inspect one.",
  input,
  options: { codemode: false },
  async execute({ workflow_name, status, limit, page_token }, context) {
    await context.progress({ title: `List runs of ${workflow_name}` })
    const result = await listWorkflowRuns({
      path: { agentName: agentName(), workflowName: workflow_name },
      query: { status, limit, page_token },
      signal: context.signal,
      throwOnError: false,
    })
    if (!result.data) {
      throw gatewayError(`Listing runs of ${workflow_name}`, result.error)
    }
    const { workflow_runs, next_page_token } = result.data
    if (workflow_runs.length === 0) {
      return { content: `Workflow ${workflow_name} has no${status ? ` ${status}` : ""} runs.` }
    }
    const lines = workflow_runs.map(
      ({ name, status, trigger_type, created_at, completed_at, message }) =>
        `- name: ${name}, status: ${status}, trigger: ${trigger_type}, created: ${created_at}, finished: ${completed_at ?? "no"}, message: ${message}`
    )
    if (next_page_token) {
      lines.push(`Older runs follow: give page_token "${next_page_token}".`)
    }
    return { content: lines.join("\n") }
  },
} satisfies Info<typeof input>
