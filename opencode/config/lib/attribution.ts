import type { SessionRequestMessage } from "@opencode/plugin/promise/session"
import { z } from "zod"

import { zMessageActor } from "./gateway"

const actor = z.strictObject(zMessageActor.shape)

/** Prefixes each attributed user message with a trusted marker naming its sender. */
export function attribute(messages: SessionRequestMessage[]) {
  messages.forEach((message, index) => {
    if (message.role !== "user") return
    const sender = actor.safeParse(message.metadata?.["agentz.dev/actor"])
    if (!sender.success) return
    messages[index] = {
      ...message,
      content: [
        { type: "text", text: `[AgentZ sender attribution: ${JSON.stringify(sender.data)}]\n` },
        ...message.content,
      ],
    }
  })
}
