import type { Plugin } from "@opencode/plugin"
import type { SessionRequestMessage } from "@opencode/plugin/promise/session"
import { z } from "zod"

const zInput = z.uuid()
const storageKey = (sessionID: string) => `step-input/${sessionID}`

/** The newest gateway-admitted input in a model request window, if any. */
export function admittedInput(messages: readonly SessionRequestMessage[]) {
  for (let i = messages.length - 1; i >= 0; i--) {
    const input = zInput.safeParse(messages[i]!.metadata?.["agentz.dev/input-id"])
    if (input.success) return input.data
  }
  return undefined
}

/**
 * Tracks the input each session's model request answers, so a tool call can name the input that
 * caused it. A primary request always runs before the tools of its step, and a newly consumed input
 * is always the newest message of its window. A window without one, such as after compaction,
 * keeps the previous input, which storage carries across restarts.
 */
export async function trackInputs(ctx: Plugin.Context) {
  const latest = new Map<string, string>()
  await ctx.session.hook("context", async (event) => {
    const input = admittedInput(event.messages)
    if (input === undefined || latest.get(event.sessionID) === input) return
    latest.set(event.sessionID, input)
    await ctx.storage.set(storageKey(event.sessionID), input)
  })

  const events = new AbortController()
  void (async () => {
    for await (const event of ctx.event.subscribe({
      types: ["session.deleted"],
      signal: events.signal,
    })) {
      latest.delete(event.data.sessionID)
      await ctx.storage.remove(storageKey(event.data.sessionID))
    }
  })().catch(() => undefined)

  return {
    async input(sessionID: string) {
      const known = latest.get(sessionID)
      if (known !== undefined) return known
      return zInput.safeParse(await ctx.storage.get(storageKey(sessionID))).data
    },
    stop: () => events.abort(),
  }
}

export type Inputs = Awaited<ReturnType<typeof trackInputs>>
