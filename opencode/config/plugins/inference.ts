import type { Plugin } from "@opencode/plugin"
import type { SessionContext } from "@opencode/plugin/promise/session"

const openAICodexProviderIDs = new Set(
  process.env.AGENTZ_OPENAI_CODEX_PROVIDER_IDS?.split(",") ?? []
)
const openAICodexPoolIDs = new Set(process.env.AGENTZ_OPENAI_CODEX_POOL_IDS?.split(",") ?? [])

// The Codex backend rejects an output token limit.
function omitOutputLimit(event: SessionContext) {
  if (
    openAICodexProviderIDs.has(event.model.providerID) ||
    openAICodexPoolIDs.has(`${event.model.providerID}/${event.model.id}`)
  ) {
    delete event.options.maxTokens
  }
}

export default {
  id: "agentz.inference",
  async setup(ctx) {
    await ctx.session.hook("context", omitOutputLimit)
    await ctx.session.hook("compaction", omitOutputLimit)
  },
} satisfies Plugin.Plugin
