import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  gatewayError,
  patchWorkflowRunNodeStatus,
  patchWorkflowRunStatus,
  zWorkflowName,
  zWorkflowNodeName,
  zWorkflowRunName,
  zWorkflowRunNodePatchPhase,
} from "../lib/gateway"
import { workflowAgentName } from "../lib/workflow"

const input = z.object({
  mode: z
    .enum(["run", "node"])
    .describe(
      "Use node before and after each node. Use run exactly once when the whole workflow finishes."
    ),
  workflow_name: zWorkflowName.describe("Workflow resource name that owns this workflow run."),
  workflowrun_name: zWorkflowRunName.describe("WorkflowRun resource name to update."),
  node_name: zWorkflowNodeName
    .optional()
    .describe("Workflow node name. Required when mode is node."),
  phase: zWorkflowRunNodePatchPhase.describe(
    "Node phase for mode node. Terminal WorkflowRun phase for mode run."
  ),
  message: z.string().max(4096).optional().describe("Optional terminal summary or failure reason."),
})

export default {
  name: "set_workflowrun_status",
  description: [
    "Set WorkflowRun or workflow node status.",
    'Use mode "node" with phase "Running" before starting each node.',
    'Use mode "node" with phase "Succeeded" or "Failed" immediately after finishing each node.',
    'Use mode "node" with phase "Skipped" instead for each node the workflow does not take.',
    'Use mode "run" exactly once after the full workflow finishes; mode "run" only permits Succeeded or Failed.',
  ].join(" "),
  input,
  options: { codemode: false },
  async execute({ mode, workflow_name, workflowrun_name, node_name, phase, message }, context) {
    const agentName = workflowAgentName()
    if (!agentName) {
      throw new Error(
        "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using set_workflowrun_status."
      )
    }

    await context.progress({
      title: `Set workflow ${mode === "node" ? "node" : "run"} ${phase.toLowerCase()}`,
      agent_name: agentName,
      workflow_name,
      workflowrun_name,
      // Progress metadata must be JSON. An undefined value fails the whole call.
      node_name: node_name ?? null,
      mode,
      phase,
    })

    const path = { agentName, workflowName: workflow_name, runName: workflowrun_name }
    if (mode === "node") {
      if (!node_name) {
        throw new Error("node_name is required when mode is node.")
      }
      const result = await patchWorkflowRunNodeStatus({
        path: { ...path, nodeName: node_name },
        body: { phase, message },
        signal: context.signal,
        throwOnError: false,
      })
      if (result.error) {
        throw gatewayError("Updating the workflow run node status", result.error)
      }
      return {
        content: `workflow run ${workflowrun_name} node ${node_name} marked ${phase.toLowerCase()}`,
      }
    }

    if (phase !== "Succeeded" && phase !== "Failed") {
      throw new Error('mode "run" only permits Succeeded or Failed.')
    }
    const result = await patchWorkflowRunStatus({
      path,
      body: { phase, message },
      signal: context.signal,
      throwOnError: false,
    })
    if (result.error) {
      throw gatewayError("Updating the workflow run status", result.error)
    }
    return { content: `workflow run ${workflowrun_name} marked ${phase.toLowerCase()}` }
  },
} satisfies Info<typeof input>
