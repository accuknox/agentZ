import type { Info } from "@opencode/plugin/promise/tool"

import { agentName, createWorkflow, gatewayError, zCreateWorkflowRequest } from "../lib/gateway"
import { operationID } from "../lib/operation"

const { shape } = zCreateWorkflowRequest
const input = zCreateWorkflowRequest.extend({
  replace: shape.replace.describe(
    "Replace the whole saved definition, for an authorized revision. The workflow keeps its schedules, runs, threads and webhook keys."
  ),
  inputs: shape.inputs.describe(
    'Typed inputs keyed by input name, each a flat schema object such as {"type": "string", "required": true}.'
  ),
  arbitrary_json: shape.arbitrary_json.describe(
    "Use instead of inputs when the workflow takes one free-form JSON payload."
  ),
  workflow_name: shape.workflow_name.describe(
    "DNS label unique within this agent, such as triage-review."
  ),
  title: shape.title.describe("Short title that states the workflow's purpose."),
  summary: shape.summary.describe("What the workflow does, what triggers it, and its end state."),
  nodes: shape.nodes.describe(
    "Every node, each with concrete instructions, goal and done_criteria. preferred_skills and preferred_tools are optional."
  ),
  edges: shape.edges.describe(
    "Directed edges between nodes. When a node has more than one outgoing edge, each of them needs a non-empty branch_label and condition_summary."
  ),
})

export default {
  name: "create_workflow",
  description:
    "Create or replace a saved workflow, a graph of nodes and edges that runs unattended. Load the workflow-creator skill first. Requires an AgentZ connection.",
  input,
  options: { codemode: false },
  async execute(body, context) {
    await context.progress({ title: `Create workflow ${body.workflow_name}` })
    const result = await createWorkflow({
      path: { agentName: agentName() },
      headers: { "Idempotency-Key": operationID(context, "create_workflow") },
      body,
      signal: context.signal,
    })
    if (!result.data) {
      throw gatewayError(`Saving workflow ${body.workflow_name}`, result.error)
    }
    const { workflow_name, nodes, edges } = result.data
    return {
      content: `Saved workflow ${workflow_name} with ${nodes.length} nodes and ${edges.length} edges.`,
    }
  },
} satisfies Info<typeof input>
