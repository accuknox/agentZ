import type { Plugin } from "@opencode/plugin"
import type { ToolContext } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import {
  agentName,
  gatewayError,
  type JsonValue,
  listAgentWorkflowSchedules,
  type WorkflowSchedule,
  zJsonValue,
  zWorkflowName,
  zWorkflowRunName,
} from "./gateway"

/** The WorkflowRun the calling session executes, from the session metadata the manager sets. */
async function sessionRun(ctx: Plugin.Context, context: ToolContext) {
  const { metadata } = await ctx.session.get({ sessionID: context.sessionID })
  const workflowName = zWorkflowName.safeParse(metadata?.["agentz.dev/workflow"])
  const runName = zWorkflowRunName.safeParse(metadata?.["agentz.dev/workflow-run"])
  if (!workflowName.success || !runName.success) {
    return undefined
  }
  return { agentName: agentName(), workflowName: workflowName.data, runName: runName.data }
}

/**
 * Request options for orchestrating the WorkflowRun the calling session executes. They name the
 * calling session, because the gateway accepts such calls only from the run's own session.
 */
export async function runRequest(ctx: Plugin.Context, context: ToolContext) {
  const path = await sessionRun(ctx, context)
  if (!path) {
    throw new Error("Only a workflow run's own session can use this tool.")
  }
  return { path, headers: { "X-AgentZ-Session-ID": context.sessionID }, signal: context.signal }
}

/** Every workflow schedule of the Agent. */
export async function listSchedules(signal: AbortSignal) {
  const schedules: WorkflowSchedule[] = []
  let page_token: string | undefined
  do {
    const result = await listAgentWorkflowSchedules({
      path: { agentName: agentName() },
      query: { limit: 200, page_token },
      signal,
    })
    if (!result.data) {
      throw gatewayError("Listing workflow schedules", result.error)
    }
    schedules.push(...result.data.workflow_schedules)
    page_token = result.data.next_page_token || undefined
  } while (page_token)
  return schedules
}

/** Tool arguments giving a run's inputs. */
export const runInputArgs = {
  inputs: z
    .record(z.string(), zJsonValue)
    .optional()
    .describe("Run inputs for a typed-input workflow. Omit for a workflow without inputs."),
  arbitrary_json: z
    .string()
    .optional()
    .describe(
      'JSON-encoded run input for an arbitrary_json workflow, such as {"message":"hello","count":42}. Use instead of inputs.'
    ),
}

/** The run inputs a tool was given, as one JSON value. Omitted inputs mean none. */
export function runInputs(args: {
  inputs?: Record<string, JsonValue>
  arbitrary_json?: string
}): JsonValue {
  if (args.arbitrary_json === undefined) {
    return args.inputs ?? {}
  }
  if (args.inputs !== undefined) {
    throw new Error("Give inputs or arbitrary_json, not both.")
  }
  try {
    return JSON.parse(args.arbitrary_json)
  } catch {
    throw new Error("arbitrary_json must be valid JSON.")
  }
}
