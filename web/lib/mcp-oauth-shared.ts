import * as z from "zod"

export const oauthWindowMessageSource = "agentz:mcp-oauth"
export const oauthBroadcastChannelName = "agentz:mcp-oauth"

export const oauthPendingCookieBudget = 3000

export const mcpOAuthCallbackPath = "/mcps/oauth/callback"

export const oauthErrorFieldNames = ["oauth_client_id", "oauth_client_secret"] as const

export type OAuthErrorFieldName = (typeof oauthErrorFieldNames)[number]

const oauthPopupMessageSchema = z.discriminatedUnion("kind", [
  z.object({
    source: z.literal(oauthWindowMessageSource),
    kind: z.literal("result"),
    flowId: z.string().min(1),
    status: z.enum(["success", "error"]),
    message: z.string(),
    warning: z.string().optional(),
  }),
  z.object({
    source: z.literal(oauthWindowMessageSource),
    kind: z.literal("ack"),
    flowId: z.string().min(1),
  }),
])

export type OAuthPopupMessage = z.infer<typeof oauthPopupMessageSchema>

export function parseOAuthPopupMessage(data: unknown) {
  return oauthPopupMessageSchema.safeParse(data).data
}
