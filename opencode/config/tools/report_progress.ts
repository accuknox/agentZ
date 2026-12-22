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
    "Replace the one-line status people see while you work. Name the current stage concretely, and leave out secrets, private reasoning, raw commands, percentages and success you have not verified. It returns at once, so carry on working in the same turn.",
  input,
  options: { codemode: false },
  async execute({ text }, context) {
    await context.progress({ title: text })
    return { content: "Progress recorded" }
  },
} satisfies Info<typeof input>
