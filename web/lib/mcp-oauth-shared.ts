import * as z from "zod"

export const oauthWindowMessageSource = "agentz:mcp-oauth"
export const oauthBroadcastChannelName = "agentz:mcp-oauth"

export const mcpOAuthCallbackPath = "/mcps/oauth/callback"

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

/** How a sign-in ended after the browser asked to cancel it. */
export const oauthCancelResultSchema = z.object({
  state: z.enum(["completed", "failed"]),
  message: z.string(),
  warning: z.string().optional(),
})

export type OAuthCancelResult = z.infer<typeof oauthCancelResultSchema>

export type OAuthPopupMessage = z.infer<typeof oauthPopupMessageSchema>

export function parseOAuthPopupMessage(data: unknown) {
  return oauthPopupMessageSchema.safeParse(data).data
}
