import "server-only"
import { cookies } from "next/headers"
import {
  beginOAuthFlow,
  type PendingOAuthOperation,
  mcpOAuthCookieName,
  oauthCookieOptions,
  sealPendingOAuthState,
} from "@/lib/mcp-oauth"
import { oauthErrorFieldNames } from "@/lib/mcp-oauth-shared"
import { currentGatewayAuthContext } from "@/lib/gateway/auth"

export async function startOAuth(operation: PendingOAuthOperation) {
  const result = await beginOAuthFlow({ initiator: await currentGatewayAuthContext(), operation })
  if (!result.ok) {
    const { code, message, field } = result.error
    if (operation.kind === "reauthenticate") return { error: { code, message } }
    const secret = operation.kind === "secret"
    let errors: { field: string; message: string }[] | undefined
    if (code === "manual_client_credentials_required") {
      errors = secret
        ? [
            { field: "client_id", message: "Client ID is required." },
            { field: "client_secret", message: "Client secret is required." },
          ]
        : oauthErrorFieldNames.map((field) => ({ field, message }))
    } else if (field) {
      errors = [{ field: secret ? field.slice("oauth_".length) : field, message }]
    }
    return { error: { code, message, errors } }
  }
  try {
    const { pending, authorizationURL } = result.value
    const cookieStore = await cookies()
    cookieStore.set(mcpOAuthCookieName, await sealPendingOAuthState(pending), oauthCookieOptions())
    return {
      status: "oauth_pending" as const,
      oauth: { flowId: pending.flowId, url: authorizationURL.toString() },
    }
  } catch {
    return { error: { code: "OAUTH_START_FAILED", message: "OAuth flow could not be started" } }
  }
}
