import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { describeSchedule } from "../lib/schedule"
import { listSchedules } from "../lib/workflow"

const input = z.object({})

export default {
  name: "list_workflow_schedules",
  description:
    "List every schedule with its workflow, timing and time zone, whether it is paused, its next run, where results go, timeout and inputs.",
  input,
  options: { codemode: false },
  async execute(_, context) {
    await context.progress({ title: "List schedules" })
    const schedules = await listSchedules(context.signal)
    if (schedules.length === 0) {
      return { content: "No schedules exist." }
    }
    return {
      content: schedules
        .map((schedule) => describeSchedule(schedule, context.sessionID))
        .join("\n"),
    }
  },
} satisfies Info<typeof input>
