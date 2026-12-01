import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { type UpdateWorkflowScheduleRequest, updateWorkflowSchedule, zError } from "../lib/gateway"
import { zUpdateWorkflowScheduleBody } from "../lib/gateway/client/zod.gen"
import {
  formatScheduleRequestValidationError,
  resolveWorkflowScheduleInputs,
} from "../lib/workflow_schedule"
import { workflowAgentName, workflowErrorOutput } from "../lib/workflow"

const input = z.object({
  name: z
    .string()
    .min(1)
    .max(32)
    .regex(/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/)
    .describe("WorkflowSchedule resource name to update."),
  workflow_name: z
    .string()
    .min(1)
    .max(32)
    .regex(/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/)
    .describe("Saved workflow name this schedule should run after the update."),
  schedule: z
    .string()
    .min(1)
    .describe("Full replacement cron expression for when the workflow should run."),
  inputs: z
    .record(z.string(), z.unknown())
    .optional()
    .describe(
      "Full replacement runtime input object for a typed-input workflow. Omit this for workflows without inputs. Do not use it for arbitrary_json workflows."
    ),
  arbitrary_json: z
    .string()
    .optional()
    .describe(
      'Full replacement JSON-encoded runtime input for an arbitrary_json workflow, for example {"message":"hello","tags":["a","b"],"count":42}. Do not use it for typed-input workflows.'
    ),
  timeout_seconds: z
    .number()
    .int()
    .min(1)
    .max(604800)
    .describe(
      "Full replacement maximum runtime in seconds before the scheduled workflow run times out."
    ),
})

const description = `
Update a workflow schedule.

Call the workflow-scheduler skill before changing an existing schedule.
Supply all replacement settings together. Conversation delivery is preserved.
`.trim()

export default {
  name: "update_workflow_schedule",
  description,
  input,
  options: { codemode: false },
  async execute(args, context) {
    const agentName = workflowAgentName()
    if (!agentName) {
      await context.progress({
        title: "Workflow schedule update unavailable",
        reason: "missing_agent_name",
      })
      return {
        content:
          "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using update_workflow_schedule.",
      }
    }

    await context.progress({
      title: `Update workflow schedule ${args.name}`,
      agent_name: agentName,
      name: args.name,
      workflow_name: args.workflow_name,
    })

    const resolved = await resolveWorkflowScheduleInputs(
      agentName,
      args.workflow_name,
      args.inputs,
      args.arbitrary_json,
      context.signal
    )
    if (resolved.error) {
      await context.progress({
        title: "Workflow schedule update failed",
        agent_name: agentName,
        name: args.name,
        workflow_name: args.workflow_name,
        ...resolved.error.metadata,
      })
      return { content: resolved.error.message }
    }

    const bodyInput = {
      schedule: args.schedule.trim(),
      inputs: resolved.value,
      timeout_seconds: args.timeout_seconds,
    }

    const bodyResult = zUpdateWorkflowScheduleBody.safeParse(bodyInput)
    if (!bodyResult.success) {
      await context.progress({
        title: "Workflow schedule update failed",
        agent_name: agentName,
        name: args.name,
        reason: "invalid_request_body",
        issues: bodyResult.error.issues.map((issue) => ({
          path: issue.path.join("."),
          message: issue.message,
        })),
      })
      return { content: formatScheduleRequestValidationError(bodyResult.error.issues) }
    }

    const body: UpdateWorkflowScheduleRequest = bodyResult.data

    const result = await updateWorkflowSchedule({
      path: {
        agentName,
        workflowName: args.workflow_name,
        scheduleName: args.name,
      },
      body,
      signal: context.signal,
      throwOnError: false,
    })
    if (result.data) {
      await context.progress({
        title: `Workflow schedule ${result.data.name} updated`,
        agent_name: result.data.agent_name,
        name: result.data.name,
        workflow_name: result.data.workflow_name,
      })
      return {
        content:
          `Updated workflow schedule ${result.data.name} for agent ` +
          `${result.data.agent_name}. It now runs workflow ` +
          `${result.data.workflow_name} on schedule ${result.data.schedule}.`,
      }
    }

    const error = zError.safeParse(result.error)
    if (!error.success) {
      await context.progress({
        title: "Workflow schedule update failed",
        agent_name: agentName,
        reason: "unexpected_error",
      })
      return {
        content:
          `Workflow schedule update failed for agent ${agentName}, and the ` +
          "service returned an unexpected error shape.",
      }
    }

    await context.progress({
      title: "Workflow schedule update failed",
      agent_name: agentName,
      name: args.name,
      workflow_name: args.workflow_name,
      code: error.data.code,
      errors: error.data.errors ?? [],
    })
    return { content: workflowErrorOutput(error.data) }
  },
} satisfies Info<typeof input>
