import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { listSchedules } from "../lib/workflow"

const input = z.object({})

export default {
  name: "list_workflow_schedules",
  description:
    "List every workflow schedule with its workflow, cron expression, time zone, timeout, run history limits and inputs.",
  input,
  options: { codemode: false },
  async execute(_, context) {
    await context.progress({ title: "List workflow schedules" })
    const schedules = await listSchedules(context.signal)
    if (schedules.length === 0) {
      return { content: "No workflow schedules exist." }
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
