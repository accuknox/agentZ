import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

const input = z.object({
  text: z
    .string()
    .trim()
    .min(1)
    .max(120)
    .regex(/^[^\r\n]+$/),
})

export default {
  name: "report_progress",
  description:
    "Update the live status line. Call it at the start, before each work step or group of tool calls, and when findings change your next action. Write 3 to 8 concrete words, such as 'Checking deployment logs'. Call it alongside the next tool when you can. Never write stale or generic labels, secrets, private reasoning, raw commands, percentages or unverified success. Keep working after the call.",
  input,
  options: { codemode: false },
  async execute({ text }, context) {
    await context.progress({ title: text })
    return { content: "Progress recorded" }
  },
} satisfies Info<typeof input>
