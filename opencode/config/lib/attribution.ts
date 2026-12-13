import type { SessionRequestMessage } from "@opencode/plugin/promise/session"
import { z } from "zod"

import { zMessageActor, zStepId } from "./gateway"

const unprocessed = z.array(zStepId).nonempty()
const actor = z.strictObject(zMessageActor.shape)

/** Prefixes each attributed user message with a trusted marker naming its sender. */
export function attribute(messages: SessionRequestMessage[]) {
  messages.forEach((message, index) => {
    if (message.role !== "user") return
    const sender = actor.safeParse(message.metadata?.["agentz.dev/actor"])
    if (!sender.success) return
    const pending = unprocessed.safeParse(message.metadata?.["agentz.dev/unprocessed-steps"])
    const reminder = pending.success
      ? `The previous reply failed after these steps finished. Check their results with get_steps before repeating any work. Step IDs ${JSON.stringify(pending.data)}\n`
      : ""
    messages[index] = {
      ...message,
      content: [
        {
          type: "text",
          text: `[AgentZ sender attribution: ${JSON.stringify(sender.data)}]\n${reminder}`,
        },
        ...message.content,
      ],
    }
  })
}
