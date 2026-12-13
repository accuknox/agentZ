import { revalidateTag } from "next/cache"
import { cookies } from "next/headers"
import { workspaceAgentSecretsTag, mcpsTag, secretsTag } from "@/data/cache"
import { getCurrentUserPreferences } from "@/data/user-preferences"
import { createMcpConnection, reauthenticateMcpConnection, putSecret } from "@/lib/gateway/client"
import type { CreateSecretRequest } from "@/lib/gateway/client"
import {
  completeOAuthFlow,
  mcpOAuthCookieName,
  oauthCookieOptions,
  openPendingOAuthState,
  type PendingOAuthState,
} from "@/lib/mcp-oauth"
import { currentGatewayAuthContext } from "@/lib/gateway/auth"
import { getGatewayServerClient } from "@/lib/gateway/server-client"

function resultResponse(input: {
  success: boolean
  flowId?: string
  message: string
  warning?: string
}) {
  const params = new URLSearchParams({
    status: input.success ? "success" : "error",
    message: input.message,
  })
  if (input.flowId) params.set("flowId", input.flowId)
  if (input.warning) params.set("warning", input.warning)
  return new Response(null, {
    status: 303,
    headers: {
      "cache-control": "no-store",
      location: `/mcps/oauth/result?${params}`,
      "referrer-policy": "no-referrer",
    },
  })
}

function clearPendingOAuthCookie(cookieStore: Awaited<ReturnType<typeof cookies>>) {
  cookieStore.set(mcpOAuthCookieName, "", {
    ...oauthCookieOptions(),
    maxAge: 0,
  })
}

function popupFailure(flowId: string | undefined, message: string) {
  return resultResponse({ success: false, flowId, message })
}

function secretRevocationMetadata(pending: PendingOAuthState) {
  const metadata = pending.discoveryState?.authorizationServerMetadata
  const endpoint = metadata?.revocation_endpoint
  if (!endpoint) {
    return undefined
  }

  const tokenEndpointAuthMethod = metadata.revocation_endpoint_auth_methods_supported?.[0]
  return {
    endpoint,
    ...(tokenEndpointAuthMethod ? { token_endpoint_auth_method: tokenEndpointAuthMethod } : {}),
  }
}

export async function GET(request: Request) {
  const cookieStore = await cookies()
  const sealed = cookieStore.get(mcpOAuthCookieName)?.value
  if (!sealed) {
    return popupFailure(undefined, "OAuth flow could not be completed.")
  }

  let pending: PendingOAuthState
  try {
    pending = await openPendingOAuthState(sealed)
  } catch {
    clearPendingOAuthCookie(cookieStore)
    return popupFailure(undefined, "OAuth flow could not be completed.")
  }

  try {
    const authContext = await currentGatewayAuthContext()
    if (
      pending.initiator.organizationId !== authContext.organizationId ||
      pending.initiator.sessionId !== authContext.sessionId ||
      pending.initiator.userId !== authContext.userId
    ) {
      clearPendingOAuthCookie(cookieStore)
      return popupFailure(
        pending.flowId,
        "OAuth flow no longer matches your signed-in session. Start again."
      )
    }

    const result = await completeOAuthFlow({
      pending,
      callbackURL: new URL(request.url),
    })
    if (!result.ok) {
      console.error("mcp oauth completion failed", {
        code: result.error.code,
        flowId: result.error.flowId,
      })
      clearPendingOAuthCookie(cookieStore)
      return popupFailure(pending.flowId, result.error.message)
    }

    let warning: string | undefined
    if (pending.operation.kind === "create") {
      const createResult = await createMcpConnection({
        body: {
          name: pending.operation.form.name,
          endpoint: pending.operation.form.endpoint,
          auth: result.value.auth,
          credentials: {
            oauth: result.value.credentials,
          },
        },
        client: getGatewayServerClient(pending.operation.workspaceId),
        headers: pending.operation.workspaceId
          ? { "X-AgentZ-Workspace-ID": pending.operation.workspaceId }
          : undefined,
      })
      if (createResult.error) {
        console.error("mcp oauth connection save failed", {
          flowId: pending.flowId,
          code: createResult.error.code,
        })
        throw new Error("MCP connection could not be saved")
      }

      revalidateTag(mcpsTag, { expire: 0 })
    } else if (pending.operation.kind === "reauthenticate") {
      const saved = await reauthenticateMcpConnection({
        path: { name: pending.operation.form.name },
        body: {
          resource_version: pending.operation.resourceVersion,
          credentials: { oauth: result.value.credentials },
        },
        client: getGatewayServerClient(pending.operation.workspaceId),
        headers: pending.operation.workspaceId
          ? { "X-AgentZ-Workspace-ID": pending.operation.workspaceId }
          : undefined,
      })
      if (saved.error) throw new Error(saved.error.message)
      revalidateTag(mcpsTag, { expire: 0 })
    } else {
      const preferences = await getCurrentUserPreferences()
      const createResult = await putSecret({
        body: {
          type: "oauth",
          key: pending.operation.secret.key,
          hosts: pending.operation.secret.hosts,
          oauth: {
            provider: pending.operation.secret.provider,
            issuer: pending.operation.form.oauth.issuer,
            authorization_endpoint: pending.operation.form.oauth.authorizationEndpoint,
            token_endpoint: pending.operation.form.oauth.tokenEndpoint ?? "",
            registration_endpoint: pending.operation.form.oauth.registrationEndpoint,
            resource: pending.operation.form.oauth.resource,
            scopes: pending.operation.form.oauth.scopes ?? [],
            credentials: {
              ...result.value.credentials,
              revocation: secretRevocationMetadata(pending),
            },
          },
        } satisfies CreateSecretRequest,
        client: getGatewayServerClient(pending.operation.workspaceId),
        headers: { "X-AgentZ-Workspace-ID": pending.operation.workspaceId },
        path: { agentName: pending.operation.secret.agentName },
        query: {
          update_sandbox: preferences.updateSandbox,
        },
      })
      if (createResult.error) {
        console.error("oauth secret save failed", {
          flowId: pending.flowId,
          code: createResult.error.code,
        })
        throw new Error("OAuth secret could not be saved")
      }
      warning = createResult.data.warning?.message

      revalidateTag(secretsTag, { expire: 0 })
      revalidateTag(
        workspaceAgentSecretsTag(pending.operation.workspaceId, pending.operation.secret.agentName),
        {
          expire: 0,
        }
      )
    }
    clearPendingOAuthCookie(cookieStore)
    return resultResponse({
      success: true,
      flowId: pending.flowId,
      message: result.value.message,
      warning,
    })
  } catch (error) {
    console.error("mcp oauth callback commit failed", {
      flowId: pending.flowId,
      message: error instanceof Error ? error.message : "unknown error",
    })
    clearPendingOAuthCookie(cookieStore)
    return popupFailure(pending.flowId, "OAuth flow could not be completed.")
  }
}
