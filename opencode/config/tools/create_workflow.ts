import type { Info } from "@opencode/plugin/promise/tool"

import { createWorkflow, zCreateWorkflowRequest, zError } from "../lib/gateway"
import {
  formatRequestValidationError,
  validateWorkflowDefinition,
  workflowAgentName,
  workflowErrorOutput,
} from "../lib/workflow"

const { shape } = zCreateWorkflowRequest
const input = zCreateWorkflowRequest.extend({
  replace: shape.replace.describe(
    "Replace the complete workflow definition while preserving its schedules, runs, threads, and webhook keys. Read its definition first."
  ),
  inputs: shape.inputs.describe(
    "Optional flat object keyed by input name. " +
      "Each value must be a typed schema object with explicit fields like type, required, default, and enum. " +
      'Plain strings like {target_url: "string"} and extra JSON Schema metadata are NOT valid.'
  ),
  arbitrary_json: shape.arbitrary_json.describe(
    "Optional arbitrary JSON input contract. Use this instead of inputs when the workflow accepts one free-form JSON payload."
  ),
  workflow_name: shape.workflow_name.describe(
    "Stable DNS-label workflow identifier scoped to this agent, for example triage-review."
  ),
  title: shape.title.describe("Short human title that explains the workflow's purpose."),
  summary: shape.summary.describe(
    "High-level summary of the overall workflow, its trigger, and intended end state."
  ),
  nodes: shape.nodes.describe(
    "All workflow nodes. Each node must define concrete instructions, goal, done_criteria and can optionally declare preferred_skills and preferred_tools."
  ),
  edges: shape.edges.describe(
    "Directed edges between nodes. Use branch_label for branch names. " +
      "When a node has multiple outgoing edges, every outgoing edge must define a non-empty branch_label and condition_summary."
  ),
})

const description = `
Create or replace a reusable workflow DAG.

Call the workflow-creator skill before creating or revising a saved workflow definition.
Use replace: true for an authorized revision; replacement preserves workflow identity, schedules, runs, threads, and webhook keys.
`.trim()

export default {
  name: "create_workflow",
  description,
  input,
  options: { codemode: false },
  async execute(body, context) {
    const agentName = workflowAgentName()
    if (!agentName) {
      await context.progress({
        title: "Workflow creation unavailable",
        reason: "missing_agent_name",
      })
      return {
        content:
          "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using create_workflow.",
      }
    }

    await context.progress({
      title: `Create workflow ${body.workflow_name}`,
      agent_name: agentName,
      workflow_name: body.workflow_name,
    })

    const validationIssues = validateWorkflowDefinition(body)
    if (validationIssues.length > 0) {
      await context.progress({
        title: "Workflow save failed",
        agent_name: agentName,
        workflow_name: body.workflow_name,
        reason: "invalid_workflow_definition",
        issues: validationIssues,
      })
      return {
        content: formatRequestValidationError(
          "Workflow definition validation failed.",
          validationIssues
        ),
      }
    }

    const result = await createWorkflow({
      path: { agentName },
      body,
      signal: context.signal,
      throwOnError: false,
    })
    if (result.data) {
      await context.progress({
        title: `Workflow ${result.data.workflow_name} saved`,
        agent_name: result.data.agent_name,
        workflow_name: result.data.workflow_name,
        node_count: result.data.nodes.length,
        edge_count: result.data.edges.length,
      })
      return {
        content:
          `Saved workflow ${result.data.workflow_name} for agent ` +
          `${result.data.agent_name} with ${result.data.nodes.length} nodes ` +
          `and ${result.data.edges.length} edges.`,
      }
    }

    const error = zError.safeParse(result.error)
    if (!error.success) {
      await context.progress({
        title: "Workflow save failed",
        agent_name: agentName,
        reason: "unexpected_error",
      })
      return {
        content:
          `Workflow save failed for agent ${agentName}, and the service ` +
          "returned an unexpected error shape.",
      }
    }

    await context.progress({
      title: "Workflow save failed",
      agent_name: agentName,
      workflow_name: body.workflow_name,
      code: error.data.code,
      errors: error.data.errors ?? [],
    })

    if (error.data.code === "conflict") {
      return {
        content:
          `Workflow ${body.workflow_name} already exists for agent ${agentName}. ` +
          "Read the saved definition and use replace: true with the complete revised definition.",
      }
    }

    return { content: workflowErrorOutput(error.data) }
  },
} satisfies Info<typeof input>
