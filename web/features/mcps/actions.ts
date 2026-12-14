"use server"

import "server-only"
import { startOAuth } from "@/data/oauth"
import { invalidForm, gatewayAction, serverCall } from "@/data/gateway"

import { updateTag } from "next/cache"
import {
  createMcpConnection,
  getMcpConnection,
  reauthenticateMcpConnection,
  deleteMcpConnection,
  type Error as GatewayError,
} from "@/lib/gateway/client"
import { zMcpConnectionName } from "@/lib/gateway/client/zod.gen"
import { defaultMcpAuthLocation, mcpFormSchema, parseMcpForm } from "@/lib/validation/mcp"
import { mcpsTag } from "@/data/cache"
import type { FormState } from "@/data/types"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import { activateOrganization } from "@/data/organizations"

type McpActionScope = { basePath: string; organizationId: string; workspaceId?: string }

export type McpFormState =
  | {
      status?: undefined
      error?: undefined
      success?: undefined
      oauth?: undefined
      message?: undefined
    }
  | {
      error?: GatewayError
      success?: undefined
      oauth?: undefined
    }
  | {
      status: "success"
      error?: undefined
      success: true
      message?: string
      oauth?: undefined
    }
  | {
      status: "oauth_pending"
      error?: undefined
      success?: undefined
      oauth: {
        flowId: string
        url: string
      }
    }

export async function submitScopedMcpFormAction(
  scope: McpActionScope,
  _: McpFormState,
  action: import("@/lib/validation/mcp").McpFormInput
): Promise<McpFormState> {
  if (!(await activateOrganization(scope.organizationId))) {
    return { error: { code: "FORBIDDEN", message: "Organization access is unavailable." } }
  }
  const parsed = mcpFormSchema.safeParse(action)
  if (!parsed.success)
    return { error: invalidForm("MCP configuration is invalid", parsed.error.issues) }
  const form = parseMcpForm(parsed.data)
  if (form.authMode === "oauth")
    return startOAuth({ kind: "create", form, workspaceId: scope.workspaceId })
  const token = form.authMode === "bearer" ? form.bearerToken : undefined
  if (form.authMode === "bearer" && !token)
    return { error: { code: "INVALID_FORM", message: "Token is required" } }
  const result = await createMcpConnection({
    body: {
      name: form.name,
      endpoint: form.endpoint,
      auth: token ? { bearer: { location: form.bearerLocation ?? defaultMcpAuthLocation } } : {},
      credentials: token ? { bearer: { token } } : {},
    },
    ...serverCall(scope.workspaceId),
  })
  if (result.error) return { error: result.error }

  updateTag(mcpsTag)
  return { status: "success", success: true }
}

export async function deleteScopedMcpFormAction(
  scope: McpActionScope,
  name: string,
  _: FormState,
  _formData: FormData
): Promise<FormState> {
  if (!(await activateOrganization(scope.organizationId))) {
    return { error: { code: "FORBIDDEN", message: "Organization access is unavailable." } }
  }
  const { error } = await gatewayAction(
    scope,
    zMcpConnectionName,
    name,
    "Invalid MCP name",
    [mcpsTag],
    (call, name) => deleteMcpConnection({ ...call, path: { name } })
  )
  return error ? { error } : { success: true }
}
export async function reauthenticateMcpAction(
  name: string,
  resourceVersion: string,
  token: string,
  workspaceId?: string,
  clientId?: string,
  clientSecret?: string
): Promise<McpFormState> {
  const client = getGatewayServerClient(workspaceId)
  const headers = workspaceId ? { "X-AgentZ-Workspace-ID": workspaceId } : undefined
  const loaded = await getMcpConnection({
    path: { name },
    query: { scope: workspaceId ? "Workspace" : "Organisation" },
    client,
    headers,
  })
  if (loaded.error) return { error: loaded.error }
  const connection = loaded.data
  if (!connection.can_reauthenticate)
    return { error: { code: "forbidden", message: "You cannot re-authenticate this connection." } }
  if (connection.resource_version !== resourceVersion) {
    return { error: { code: "conflict", message: "Connection changed. Reload before retrying." } }
  }
  if (connection.auth.oauth) {
    const oauth = connection.auth.oauth
    return startOAuth({
      kind: "reauthenticate",
      resourceVersion,
      workspaceId,
      form: {
        name,
        endpoint: connection.endpoint,
        authMode: "oauth",
        oauth: {
          issuer: oauth.issuer,
          authorizationEndpoint: oauth.authorization_endpoint,
          tokenEndpoint: oauth.token_endpoint,
          registrationEndpoint: oauth.registration_endpoint,
          resource: oauth.resource,
          scopes: oauth.scopes,
          location: oauth.location,
          clientId,
          clientSecret,
        },
      },
    })
  }
  const saved = await reauthenticateMcpConnection({
    path: { name },
    body: { resource_version: resourceVersion, credentials: { bearer: { token } } },
    client,
    headers,
  })
  if (saved.error) return { error: saved.error }
  updateTag(mcpsTag)
  return { status: "success", success: true }
}
