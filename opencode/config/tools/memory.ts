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
Save compact, high-signal facts that persist across sessions. The best memory prevents the user from having to repeat or correct themselves.

WHEN: save preferences, corrections, expectations, personal details, and stable environment or project facts. Prioritize user preferences and recurring corrections over procedural details.

TARGETS: "profile" is who the user is - preferences, role, style, and workflow. "memory" is durable project or environment facts, conventions, tool quirks, and lessons.

WRITE declarative facts, not instructions. Keep each entry compact and information-dense.

SKIP secrets, easily rediscovered facts, raw dumps, task progress, completed-work logs, temporary TODOs, short-lived identifiers, and project instructions. Reusable procedures belong in skills.

HOW: exact duplicate adds are no-ops. Replace and remove require a substring matching one entry. If full, list the store, remove or consolidate entries, and retry.

Memory is frozen when a session starts. Writes are durable immediately and appear in new sessions only.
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
    await context.progress({
      title: `${operation.action} ${operation.target}`,
      action: operation.action,
      target: operation.target,
    })

    switch (operation.action) {
      case "list":
        return { content: JSON.stringify(await memory.list(operation.target)) }
      case "add": {
        const result = await memory.change(operation.target, [operation])
        return {
          content: JSON.stringify({
            changed: result.changed,
            used: result.used,
            limit: result.limit,
          }),
        }
      }
      case "replace": {
        const result = await memory.change(operation.target, [operation])
        return {
          content: JSON.stringify({
            changed: result.changed,
            used: result.used,
            limit: result.limit,
          }),
        }
      }
      case "remove": {
        const result = await memory.change(operation.target, [operation])
        return {
          content: JSON.stringify({
            changed: result.changed,
            used: result.used,
            limit: result.limit,
          }),
        }
      }
    }
  },
} satisfies Info<typeof input>
