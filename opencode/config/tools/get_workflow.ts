import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  gatewayError,
  getWorkflow,
  type Workflow,
  type WorkflowEdge,
  type WorkflowNode,
  zWorkflowName,
} from "../lib/gateway"

const input = z.object({
  workflow_name: zWorkflowName.describe("Saved workflow name, such as triage-review."),
})

export default {
  name: "get_workflow",
  description:
    "Read a saved workflow as a Markdown playbook: its summary, input contract, start and terminal nodes, nodes in execution order with their full instructions, goals, done criteria, preferred skills and tools, and every edge with its branch label and condition. Read the saved definition instead of reconstructing it from memory.",
  input,
  options: { codemode: false },
  async execute({ workflow_name }, context) {
    await context.progress({ title: `Get workflow ${workflow_name}` })
    const result = await getWorkflow({
      path: { agentName: agentName(), workflowName: workflow_name },
      signal: context.signal,
      throwOnError: false,
    })
    if (!result.data) {
      throw gatewayError(`Reading workflow ${workflow_name}`, result.error)
    }
    return { content: render(result.data) }
  },
} satisfies Info<typeof input>

function render(workflow: Workflow) {
  const incoming = new Map<string, WorkflowEdge[]>()
  const outgoing = new Map<string, WorkflowEdge[]>()
  for (const edge of workflow.edges) {
    incoming.set(edge.target, [...(incoming.get(edge.target) ?? []), edge])
    outgoing.set(edge.source, [...(outgoing.get(edge.source) ?? []), edge])
  }

  const order: WorkflowNode[] = []
  const placed = new Set<string>()
  for (;;) {
    const next = workflow.nodes.find(
      (node) =>
        !placed.has(node.name) &&
        (incoming.get(node.name) ?? []).every((edge) => placed.has(edge.source))
    )
    if (!next) break
    order.push(next)
    placed.add(next.name)
  }
  const nodes = order.length === workflow.nodes.length ? order : workflow.nodes
  const conditional = workflow.edges.filter((edge) => edge.condition_summary).length
  const { actor } = workflow.lock

  const lines = [
    `# ${workflow.title} (\`${workflow.workflow_name}\`)`,
    "",
    "## Metadata",
    `- Agent: \`${workflow.agent_name}\``,
    `- Summary: ${workflow.summary}`,
    `- Locked: ${workflow.lock.locked}`,
    ...(actor ? [`- Lock last changed by: ${actor.name ?? actor.id}`] : []),
    `- Created at: ${workflow.created_at}`,
    `- Updated at: ${workflow.updated_at}`,
    "",
    "## Graph overview",
    `- Start nodes: ${names(nodes.filter((node) => !incoming.has(node.name)).map((node) => node.name))}`,
    `- Terminal nodes: ${names(nodes.filter((node) => !outgoing.has(node.name)).map((node) => node.name))}`,
    `- Conditional edges: ${conditional}`,
    `- Unconditional edges: ${workflow.edges.length - conditional}`,
    "",
    "## Inputs",
    ...inputs(workflow),
    "",
    "## Execution order",
    ...nodes.map((node, index) => `${index + 1}. \`${node.name}\``),
  ]

  for (const [index, node] of nodes.entries()) {
    const out = outgoing.get(node.name) ?? []
    lines.push(
      "",
      `## Node ${index + 1}: \`${node.name}\``,
      `- Goal: ${node.goal}`,
      `- Done criteria: ${node.done_criteria}`,
      `- Preferred skills: ${names(node.preferred_skills ?? [])}`,
      `- Preferred tools: ${names(node.preferred_tools ?? [])}`,
      `- Incoming transitions: ${transitions(incoming.get(node.name) ?? [])}`,
      `- Outgoing transitions: ${transitions(out)}`,
      "",
      "### Instructions",
      node.instructions,
      "",
      "### Transition details"
    )
    if (out.length === 0) {
      lines.push("- No outgoing transitions. This is a terminal node.")
    }
    for (const edge of out) {
      lines.push(
        `- Path: \`${edge.source}\` -> \`${edge.target}\``,
        `  Branch: ${edge.branch_label || "unconditional"}`,
        `  Condition summary: ${edge.condition_summary || "none"}`
      )
    }
  }

  return lines.join("\n")
}

function names(values: string[]) {
  return values.length === 0 ? "none" : values.map((value) => `\`${value}\``).join(", ")
}

function transitions(edges: WorkflowEdge[]) {
  if (edges.length === 0) {
    return "none"
  }
  return edges
    .map((edge) => {
      const branch = edge.branch_label ? ` [${edge.branch_label}]` : ""
      return `\`${edge.source}\` -> \`${edge.target}\`${branch}`
    })
    .join(", ")
}

function inputs({ arbitrary_json, inputs }: Workflow) {
  if (arbitrary_json) {
    return [
      "- Mode: arbitrary JSON",
      ...(arbitrary_json.description ? [`- Description: ${arbitrary_json.description}`] : []),
      ...(arbitrary_json.default_payload === undefined
        ? []
        : [`- Default payload: ${JSON.stringify(arbitrary_json.default_payload)}`]),
    ]
  }
  const entries = Object.entries(inputs ?? {}).sort(([left], [right]) => left.localeCompare(right))
  if (entries.length === 0) {
    return ["- No declared inputs."]
  }
  return entries.map(([name, schema]) => {
    const attributes = Object.entries(schema).map(
      ([key, value]) => `${key}=${JSON.stringify(value)}`
    )
    return `- \`${name}\`: ${attributes.join(", ")}`
  })
}
