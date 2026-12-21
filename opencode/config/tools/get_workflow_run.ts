import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  gatewayError,
  getWorkflowRun,
  type WorkflowRunDetail,
  zWorkflowName,
  zWorkflowRunName,
} from "../lib/gateway"

const input = z.object({
  workflow_name: zWorkflowName.describe("Workflow of the run."),
  run_name: zWorkflowRunName.describe("Run to inspect."),
})

export default {
  name: "get_workflow_run",
  description:
    "Inspect a workflow run: its status, trigger, times, inputs, what a scheduled run observed and whether it stayed quiet, each node's progress, token usage and orchestrator session.",
  input,
  options: { codemode: false },
  async execute({ workflow_name, run_name }, context) {
    await context.progress({ title: `Get run ${run_name}` })
    const result = await getWorkflowRun({
      path: { agentName: agentName(), workflowName: workflow_name, runName: run_name },
      signal: context.signal,
    })
    if (!result.data) {
      throw gatewayError(`Reading run ${run_name}`, result.error)
    }
    return { content: render(result.data) }
  },
} satisfies Info<typeof input>

function render(run: WorkflowRunDetail) {
  const actor = run.canceled_by
  const tokens = run.orchestrator_tokens_pending ? "still being counted" : "not recorded"
  const lines = [
    `# Run ${run.name} of ${run.workflow_name}`,
    `- Status: ${run.status} (${run.reason}) ${run.message}`,
    `- Trigger: ${run.trigger_type}${run.schedule_name ? `, schedule ${run.schedule_name}` : ""}`,
    ...(actor ? [`- Canceled by: ${actor.name ?? actor.email ?? actor.id}`] : []),
    `- Created: ${run.created_at}, started: ${run.started_at ?? "no"}, finished: ${run.completed_at ?? "no"}`,
    `- Timeout: ${run.timeout_seconds ? `${run.timeout_seconds} seconds` : "none"}`,
    `- Inputs: ${JSON.stringify(run.inputs)}`,
    ...(run.quiet ? ["- Delivery: quiet, it found nothing to report"] : []),
    ...(run.observation ? [`- Observation: ${run.observation}`] : []),
    `- Orchestrator tokens: ${run.orchestrator_tokens ?? tokens}`,
    `- Orchestrator session: ${run.session_id ?? "not started"}`,
    "",
    `## Nodes (${run.stage_counts.total} in the workflow)`,
    ...run.node_statuses.map(
      ({ name, phase, message }) => `- ${name}: ${phase}${message ? `. ${message}` : ""}`
    ),
    "",
    `Read its steps, their logs, outputs and sub-agent transcripts with get_steps and artifact_get, giving run_name "${run.name}".`,
  ]
  if (run.session_id) {
    lines.push(
      `Read the orchestrator's transcript with \`opencode session export --standalone ${run.session_id}\`.`
    )
  }
  return lines.join("\n")
}
