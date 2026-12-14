import {
  CircleAlert,
  Eye,
  MessageSquareText,
  MessagesSquare,
  ScrollText,
  ShieldX,
  WandSparkles,
  Wrench,
} from "lucide-react"
import type { GuardrailConnection, GuardrailContext, GuardrailEvent } from "@/lib/gateway/client"

export const verdicts = {
  reject: { label: "Blocked", icon: ShieldX, variant: "destructive" },
  mask: { label: "Masked", icon: WandSparkles, variant: "secondary" },
  audit: { label: "Audit", icon: Eye, variant: "secondary" },
  failOpen: { label: "Fail open", icon: CircleAlert, variant: "warning" },
} as const

export const detectors: Record<string, string> = {
  regex: "Regular expression",
  openAIModeration: "OpenAI Moderation",
  bedrockGuardrails: "AWS Bedrock Guardrails",
  googleModelArmor: "Google Model Armor",
  webhook: "Custom webhook",
}

export const detectorProviders: Partial<
  Record<GuardrailEvent["evaluation"]["guard"], GuardrailConnection["provider"]>
> = {
  openAIModeration: "OpenAI",
  bedrockGuardrails: "Bedrock",
  googleModelArmor: "ModelArmor",
  webhook: "Webhook",
}

export const contentScopes: Record<GuardrailContext["scopes"][number], string> = {
  instructions: "System instructions",
  conversation: "Chat messages",
  toolArguments: "Tool inputs",
  toolResults: "Tool results",
}

/** inspectedContent names the content an evaluation matched, falling back to its phase. */
export function inspectedContent({ context, phase }: GuardrailEvent["evaluation"]) {
  const scope =
    context?.matchedScope ?? (context?.scopes.length === 1 ? context.scopes[0] : undefined)
  let icon = phase === "response" ? MessageSquareText : MessagesSquare
  let label = phase === "response" ? "Model response" : "Model request"
  if (scope) label = contentScopes[scope]
  if (scope === "instructions") icon = ScrollText
  if (scope === "toolArguments" || scope === "toolResults") icon = Wrench
  if (scope === "conversation")
    label = phase === "response" ? "Assistant response" : "Chat messages"
  return { scope, icon, label }
}
