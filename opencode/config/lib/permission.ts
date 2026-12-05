import type { Plugin } from "@opencode/plugin"
import type { ToolContext } from "@opencode/plugin/promise/tool"

type Request = Omit<
  Parameters<Plugin.Context["permission"]["assert"]>[0],
  "sessionID" | "agent" | "source"
>

/** Evaluates the session's rules for a tool call, prompting the user when a rule asks. */
export function ask(ctx: Plugin.Context, context: ToolContext, request: Request) {
  return ctx.permission.assert({
    ...request,
    sessionID: context.sessionID,
    agent: context.agent,
    source: { type: "tool", messageID: context.messageID, id: context.id },
  })
}
