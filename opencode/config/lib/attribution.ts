import type { SessionRequestMessage } from "@opencode/plugin/promise/session"
import { z } from "zod"

const actor = z
  .object({
    version: z.literal(1),
    type: z.enum(["user", "api_key", "system"]),
    id: z.string().min(1),
    name: z.string().min(1),
  })
  .strict()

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
