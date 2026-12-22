import type { Info } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { memory } from "../lib/memory"

const target = z
  .enum(["profile", "memory"])
  .describe(
    '"profile" for the person: preferences, role, style and how they work. "memory" for their projects and environment: conventions, tool quirks and lessons learned.'
  )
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
Keep short facts across conversations. Write each entry as a compact fact, not an instruction. Leave out secrets, short-lived IDs and anything easy to look up again. Task progress belongs in the journal and procedures in skills.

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
