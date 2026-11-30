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
    "Update the live status at the start and before each work step or group of tools. Refresh it when findings change your next action. Use 3–8 concrete words, e.g. 'Checking deployment logs'. Call alongside the next tool when possible. Avoid stale or generic labels, secrets, private reasoning, raw commands, percentages, and unverified success. Continue working afterward.",
  input,
  options: { codemode: false },
  async execute({ text }, context) {
    await context.progress({ title: text })
    return { content: "Progress recorded" }
  },
} satisfies Info<typeof input>
