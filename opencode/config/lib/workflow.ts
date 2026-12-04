import type { Plugin } from "@opencode/plugin"
import type { ToolContext } from "@opencode/plugin/promise/tool"

import {
  agentName,
  gatewayError,
  type JsonValue,
  listAgentWorkflowSchedules,
  type WorkflowSchedule,
  zWorkflowName,
  zWorkflowRunName,
} from "./gateway"

/**
 * Request options for a run-scoped gateway call. They name the WorkflowRun the calling session
 * executes, read from the session metadata the manager sets. They also name the calling session,
 * because the gateway accepts such calls only from the run's own session.
 */
export async function runRequest(ctx: Plugin.Context, context: ToolContext) {
  const { metadata } = await ctx.session.get({ sessionID: context.sessionID })
  const workflowName = zWorkflowName.safeParse(metadata?.["agentz.dev/workflow"])
  const runName = zWorkflowRunName.safeParse(metadata?.["agentz.dev/workflow-run"])
  if (!workflowName.success || !runName.success) {
    throw new Error("Only a workflow run's own session can use this tool.")
  }
  return {
    path: { agentName: agentName(), workflowName: workflowName.data, runName: runName.data },
    headers: { "X-AgentZ-Session-ID": context.sessionID },
    signal: context.signal,
  }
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
      throwOnError: false,
    })
    if (!result.data) {
      throw gatewayError("Listing workflow schedules", result.error)
    }
    schedules.push(...result.data.workflow_schedules)
    page_token = result.data.next_page_token || undefined
  } while (page_token)
  return schedules
}

/** The run inputs a schedule tool was given, as one JSON value. Omitted inputs mean none. */
export function scheduleInputs(args: {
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
