import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { listAgentWorkflowSchedules, type WorkflowSchedule, zError } from "../lib/gateway"
import { workflowAgentName, workflowErrorOutput } from "../lib/workflow"

const description = `
List all saved workflow schedules.

Use this tool when you need to discover or review existing workflow schedules before choosing one to update or delete. This returns concise markdown with the schedule name, workflow name, cron schedule, time zone, timeout, run history limits, and inputs for every saved schedule.

This tool takes no arguments.
`.trim()

const input = z.object({})

export default {
  name: "list_workflow_schedules",
  description,
  input,
  options: { codemode: false },
  async execute(_, context) {
    const agentName = workflowAgentName()
    if (!agentName) {
      await context.progress({
        title: "Workflow schedule listing unavailable",
        reason: "missing_agent_name",
      })
      return {
        content:
          "AGENTZ_AGENT_NAME is not set. Configure the agent runtime before using list_workflow_schedules.",
      }
    }

    await context.progress({
      title: `List workflow schedules for ${agentName}`,
      agent_name: agentName,
    })

    const schedules: WorkflowSchedule[] = []
    let pageToken: string | undefined

    while (true) {
      const result = await listAgentWorkflowSchedules({
        path: {
          agentName,
        },
        query: pageToken ? { page_token: pageToken, limit: 200 } : { limit: 200 },
        signal: context.signal,
        throwOnError: false,
      })
      if (result.data) {
        schedules.push(...result.data.workflow_schedules)
        if (!result.data.next_page_token) {
          break
        }
        pageToken = result.data.next_page_token
        continue
      }

      const error = zError.safeParse(result.error)
      if (!error.success) {
        await context.progress({
          title: "Workflow schedule listing failed",
          agent_name: agentName,
          reason: "unexpected_error",
        })
        return {
          content:
            `Workflow schedule listing failed for agent ${agentName}, and the ` +
            "service returned an unexpected error shape.",
        }
      }

      await context.progress({
        title: "Workflow schedule listing failed",
        agent_name: agentName,
        code: error.data.code,
        errors: error.data.errors ?? [],
      })
      return { content: workflowErrorOutput(error.data) }
    }

    await context.progress({
      title: `Listed workflow schedules for ${agentName}`,
      agent_name: agentName,
      workflow_schedule_count: schedules.length,
    })

    if (schedules.length === 0) {
      return { content: `No saved workflow schedules exist for agent ${agentName}.` }
    }

    return {
      content: schedules
        .map((schedule) =>
          [
            `- name: ${schedule.name}`,
            `workflow_name: ${schedule.workflow_name}`,
            `schedule: ${schedule.schedule}`,
            `time_zone: ${schedule.time_zone ?? "UTC"}`,
            `timeout_seconds: ${schedule.timeout_seconds}`,
            `successful_runs_history_limit: ${schedule.successful_runs_history_limit}`,
            `failed_runs_history_limit: ${schedule.failed_runs_history_limit}`,
            `inputs: ${JSON.stringify(schedule.inputs)}`,
          ].join(", ")
        )
        .join("\n"),
    }
  },
} satisfies Info<typeof input>
