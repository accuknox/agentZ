import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { memory } from "../lib/memory"

const target = z
  .enum(["profile", "memory"])
  .describe('Use "profile" for user facts and "memory" for project or environment facts.')
const action = z.enum(["list", "add", "replace", "remove"])
const text = z
  .string()
  .min(1)
  .refine((value) => value.trim().length > 0, "value cannot be blank")
const content = text.describe("Fact to add or replacement fact.")
const oldText = text.describe("Unique substring of the entry to replace or remove.")

const request = z.discriminatedUnion("action", [
  z.object({ target, action: z.literal("list") }),
  z.object({ target, action: z.literal("add"), content }),
  z.object({
    target,
    action: z.literal("replace"),
    content,
    old_text: oldText,
  }),
  z.object({ target, action: z.literal("remove"), old_text: oldText }),
])

const description = `
Save short facts that should carry into future conversations, so nobody has to repeat or correct themselves. Use "profile" for who the person is: preferences, role, style and how they work. Use "memory" for lasting facts about their projects and environment, such as conventions, tool quirks and lessons learned.

Write each entry as a compact fact, not an instruction. Leave out secrets, anything easy to look up again, task progress, work logs, short-lived IDs and step-by-step procedures, which belong in skills.

Adding an exact duplicate does nothing. Replace and remove match one entry by a unique substring. When a store is full, list it, merge or remove entries, then retry. Saved facts appear from the next conversation.
`.trim()

const input = z.object({
  target,
  action,
  content: content.optional(),
  old_text: oldText.optional(),
})

export default {
  name: "memory",
  description,
  input,
  options: { codemode: false },
  async execute(args, context) {
    const parsed = request.safeParse(args)
    if (!parsed.success) {
      throw new Error(`invalid memory request: ${z.prettifyError(parsed.error)}`)
    }
    const operation = parsed.data
    await context.progress({ title: `${operation.action} ${operation.target}` })
    if (operation.action === "list") {
      return { content: JSON.stringify(await memory.list(operation.target)) }
    }
    const { changed, used, limit } = await memory.change(operation.target, [operation])
    return { content: JSON.stringify({ changed, used, limit }) }
  },
} satisfies Info<typeof input>
