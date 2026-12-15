"use server"

import "server-only"
import { startOAuth } from "@/data/oauth"
import type { PendingOAuthOperation } from "@/lib/mcp-oauth"
import { invalidForm, gatewayAction, serverCall } from "@/data/gateway"

import { updateTag } from "next/cache"
import {
  createMcpConnection,
  getMcpConnection,
  reauthenticateMcpConnection,
  deleteMcpConnection,
  type Error as GatewayError,
  type McpConnectionAuthLocation,
} from "@/lib/gateway/client"
import { zMcpConnectionName } from "@/lib/gateway/client/zod.gen"
import { defaultMcpAuthLocation, mcpFormSchema, type McpFormInput } from "@/lib/validation/mcp"
import { mcpsTag } from "@/data/cache"
import type { FormState } from "@/data/types"
import { activateOrganization } from "@/data/organizations"
import type { GatewayScope } from "@/lib/gateway/call"

export type McpResult =
  | { error: GatewayError }
  | { success: true }
  | { status: "oauth_pending"; oauth: { flowId: string; url: string } }

async function startConnectionOAuth(
  organizationId: string,
  operation: PendingOAuthOperation
): Promise<McpResult> {
  // The OAuth callback verifies the active organization against the initiating session.
  if (!(await activateOrganization(organizationId))) {
    return { error: { code: "FORBIDDEN", message: "Organization access is unavailable." } }
  }
  return startOAuth(operation)
}

function authLocationFromInputs(
  name?: string,
  prefix?: string
): McpConnectionAuthLocation | undefined {
  if (!name) return undefined
  return { header: { name, ...(prefix !== undefined && { prefix }) } }
}

export async function submitScopedMcpFormAction(
  scope: GatewayScope,
  action: McpFormInput
): Promise<McpResult> {
  const parsed = mcpFormSchema.safeParse(action)
  if (!parsed.success)
    return { error: invalidForm("MCP configuration is invalid", parsed.error.issues) }
  const values = parsed.data
  const endpoint = {
    url: values.endpoint_url,
    timeout: values.endpoint_timeout,
    insecure_skip_verify: false,
    headers: Object.fromEntries(values.extra_headers.map(({ key, value }) => [key, value])),
  }
  if (values.auth_mode === "oauth") {
    return startConnectionOAuth(scope.organizationId, {
      kind: "create",
      workspaceId: scope.workspaceId,
      form: {
        name: values.name,
        endpoint,
        authMode: "oauth",
        oauth: {
          issuer: values.oauth_issuer,
          authorizationEndpoint: values.oauth_authorization_endpoint,
          tokenEndpoint: values.oauth_token_endpoint,
          registrationEndpoint: values.oauth_registration_endpoint,
          resource: values.oauth_resource,
          scopes: values.oauth_scopes.length > 0 ? values.oauth_scopes : undefined,
          location: authLocationFromInputs(
            values.oauth_location_header_name,
            values.oauth_location_header_prefix
          ),
          clientId: values.oauth_client_id,
          clientSecret: values.oauth_client_secret,
        },
      },
    })
  }
  const token = values.auth_mode === "bearer" ? values.bearer_token : undefined
  const location =
    authLocationFromInputs(
      values.bearer_location_header_name,
      values.bearer_location_header_prefix
    ) ?? defaultMcpAuthLocation
  const result = await createMcpConnection({
    body: {
      name: values.name,
      endpoint,
      auth: token ? { bearer: { location } } : {},
      credentials: token ? { bearer: { token } } : {},
    },
    ...serverCall(scope.workspaceId, scope.organizationId),
  })
  if (result.error) return { error: result.error }

  updateTag(mcpsTag)
  return { success: true }
}

export async function deleteScopedMcpFormAction(
  scope: GatewayScope,
  name: string,
  _: FormState,
  _formData: FormData
): Promise<FormState> {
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
  { organizationId, workspaceId }: GatewayScope,
  name: string,
  resourceVersion: string,
  token: string,
  clientId?: string,
  clientSecret?: string
): Promise<McpResult> {
  const call = serverCall(workspaceId, organizationId)
  const loaded = await getMcpConnection({
    path: { name },
    query: { scope: workspaceId ? "Workspace" : "Organisation" },
    ...call,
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
    return startConnectionOAuth(organizationId, {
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
    ...call,
  })
  if (saved.error) return { error: saved.error }
  updateTag(mcpsTag)
  return { success: true }
}
