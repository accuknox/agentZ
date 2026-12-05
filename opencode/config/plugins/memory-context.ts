import type { Plugin } from "@opencode/plugin"

import { memory } from "../lib/memory"

const reviewPrompt = `
Silently review the conversation for context worth carrying into future sessions. Save stable user, project, or environment facts with memory. Append meaningful work outcomes, decisions, evidence, failed approaches, unresolved questions, and next steps to the journal. Keep curated memory and dated history separate. Skip secrets, raw transcripts, routine narration, and reusable procedures. Make at most one call per applicable tool. If nothing is worth saving, do nothing. Never mention this review.
`.trim()

const reviewEvery = 10

export default {
  id: "agentz.memory-context",
  async setup(ctx) {
    if (process.env.AGENTZ_MEMORY_ENABLED !== "true") return

    const reviewDue = new Set<string>()
    const turns = (sessionID: string) => `turns/${sessionID}`
    const events = new AbortController()

    void (async () => {
      for await (const event of ctx.event.subscribe({
        types: ["session.created", "session.deleted"],
        signal: events.signal,
      })) {
        if (event.type === "session.created") {
          await memory.snapshot(event.data.sessionID).catch(() => undefined)
        }
        if (event.type === "session.deleted") {
          reviewDue.delete(event.data.sessionID)
          await ctx.storage.remove(turns(event.data.sessionID))
          await memory.removeSnapshot(event.data.sessionID).catch(() => undefined)
        }
      }
    })().catch(() => undefined)

    // Persisted so the review cadence survives restarts.
    await ctx.session.hook("prompt", async (event) => {
      const previous = await ctx.storage.get(turns(event.sessionID))
      const count = (typeof previous === "number" ? previous : 0) + 1
      await ctx.storage.set(turns(event.sessionID), count)
      if (count % reviewEvery === 0) reviewDue.add(event.sessionID)
    })

    await ctx.session.hook("context", async (event) => {
      const snapshot = await memory.snapshot(event.sessionID).catch(() => undefined)
      if (snapshot) {
        event.system.splice(Math.min(1, event.system.length), 0, { type: "text", text: snapshot })
      }
      if (reviewDue.delete(event.sessionID)) {
        event.system.push({ type: "text", text: reviewPrompt })
      }
    })

    return () => events.abort()
  },
} satisfies Plugin.Plugin
