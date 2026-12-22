import type { Plugin } from "@opencode/plugin"

import { memory } from "../lib/memory"

const reviewPrompt = `
Check this conversation for anything worth carrying into future ones. Save stable facts about the person, project or environment with memory, and append work outcomes, decisions, evidence, failed approaches, open questions and next steps to the journal. Skip secrets, raw transcripts, routine narration and reusable procedures. Make at most one call per tool, none if nothing is worth saving, and leave this check out of your replies.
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
        event.system.splice(1, 0, { type: "text", text: snapshot })
      }
      if (reviewDue.delete(event.sessionID)) {
        event.system.push({ type: "text", text: reviewPrompt })
      }
    })

    return () => events.abort()
  },
} satisfies Plugin.Plugin
