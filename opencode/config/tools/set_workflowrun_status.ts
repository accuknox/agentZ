import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  patchWorkflowRunNodeStatus,
  patchWorkflowRunStatus,
  type PatchWorkflowRunNodeStatusRequest,
  type PatchWorkflowRunStatusRequest,
  zError,
} from "../lib/gateway"
import { workflowAgentName } from "../lib/workflow"

const input = z.object({
  mode: z
    .enum(["run", "node"])
    .describe(
      "Use node before and after each step. Use run exactly once when the whole workflow finishes."
    ),
  workflow_name: z
    .string()
    .min(1)
    .max(32)
    .describe("Workflow resource name that owns this workflow run."),
  workflowrun_name: z.string().min(1).max(253).describe("WorkflowRun resource name to update."),
  node_name: z
    .string()
    .min(1)
    .max(64)
    .optional()
    .describe("Workflow node name. Required when mode is node."),
  phase: z
    .enum(["Running", "Succeeded", "Failed", "Skipped"])
    .describe("Node phase for mode node. Terminal WorkflowRun phase for mode run."),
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
  async execute(args, context) {
    const agentName = workflowAgentName()
    if (!agentName) {
      return {
        content:
          "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using set_workflowrun_status.",
      }
    }

    await context.progress({
      title:
        args.mode === "node"
          ? `Set workflow node ${args.phase.toLowerCase()}`
          : `Set workflow run ${args.phase.toLowerCase()}`,
      agent_name: agentName,
      workflow_name: args.workflow_name,
      workflowrun_name: args.workflowrun_name,
      // Progress metadata must be JSON. An undefined value fails the whole call.
      node_name: args.node_name ?? null,
      mode: args.mode,
      phase: args.phase,
    })

    try {
      if (args.mode === "node") {
        if (!args.node_name) {
          return {
            content:
              "workflow run node status update failed: node_name is required when mode is node",
          }
        }

        const body = {
          phase: args.phase,
          message: args.message,
        } satisfies PatchWorkflowRunNodeStatusRequest
        const result = await patchWorkflowRunNodeStatus({
          path: {
            agentName,
            workflowName: args.workflow_name,
            runName: args.workflowrun_name,
            nodeName: args.node_name,
          },
          body,
          throwOnError: false,
        })
        if (!result.error) {
          return {
            content:
              `workflow run ${args.workflowrun_name} node ${args.node_name} ` +
              `marked ${args.phase.toLowerCase()}`,
          }
        }

        const error = zError.safeParse(result.error)
        if (error.success) {
          return {
            content: `workflow run node status update failed: ${error.data.code}: ${error.data.message}`,
          }
        }

        return { content: "workflow run node status update failed: unexpected gateway error" }
      }

      if (args.phase !== "Succeeded" && args.phase !== "Failed") {
        return {
          content: 'workflow run status update failed: mode "run" only permits Succeeded or Failed',
        }
      }

      const body = {
        phase: args.phase,
        message: args.message,
      } satisfies PatchWorkflowRunStatusRequest
      const result = await patchWorkflowRunStatus({
        path: {
          agentName,
          workflowName: args.workflow_name,
          runName: args.workflowrun_name,
        },
        body,
        throwOnError: false,
      })
      if (!result.error) {
        return {
          content: `workflow run ${args.workflowrun_name} marked ${args.phase.toLowerCase()}`,
        }
      }

      const error = zError.safeParse(result.error)
      if (error.success) {
        return {
          content: `workflow run status update failed: ${error.data.code}: ${error.data.message}`,
        }
      }

      return { content: "workflow run status update failed: unexpected gateway error" }
    } catch {
      return { content: "workflow run status update failed: gateway client request failed" }
    }
  },
} satisfies Info<typeof input>
