import type { Plugin } from "@opencode/plugin"

import { attribute } from "../lib/attribution"

export default {
  id: "agentz.sender-context",
  async setup(ctx) {
    await ctx.session.hook("context", (event) => {
      attribute(event.messages)
    })
  },
} satisfies Plugin.Plugin
