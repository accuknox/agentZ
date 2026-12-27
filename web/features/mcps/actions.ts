"use server"

import "server-only"
import { startedAuthorization, type OAuthStart } from "@/data/oauth"
import { invalidForm, gatewayAction, serverCall } from "@/data/gateway"

import { updateTag } from "next/cache"
import * as z from "zod"
import {
  cancelMcpConnectionCredential,
  cancelMcpConnectionReplacement,
  createMcpConnection,
  getMcpConnection,
  reauthenticateMcpConnection,
  startMcpConnectionAuthorization,
  startMcpConnectionReauthorization,
  deleteMcpConnection,
  prepareMcpConnectionCredential,
  prepareMcpConnectionReplacement,
  submitMcpConnectionCredential,
  submitMcpConnectionReplacement,
  type Credential,
  type PreparedCredential,
  type Error as GatewayError,
  type McpConnectionAuthLocation,
  type McpConnectionOAuthAuth,
} from "@/lib/gateway/client"
import {
  zCredentialPurpose,
  zMcpConnectionName,
  zPrepareMcpConnectionCredentialRequest,
  zPrepareMcpConnectionReplacementRequest,
  zStartMcpConnectionAuthorizationRequestWritable,
  zStartMcpConnectionReauthorizationRequestWritable,
  zSubmitCredentialRequest,
} from "@/lib/gateway/client/zod.gen"
import { defaultMcpAuthLocation, mcpFormSchema, type McpFormInput } from "@/lib/validation/mcp"
import { mcpsTag } from "@/data/cache"
import type { FormState } from "@/data/types"
import type { ManualClient } from "@/features/credentials/use-provider-sign-in"
import { mcpOAuthCallbackURL } from "@/lib/mcp-oauth-callback-url"
import type { GatewayScope } from "@/lib/gateway/call"
import type { McpReplacement, McpServerSettings } from "./sealing"

export type McpResult =
  | { error: GatewayError }
  | { success: true }
  | { status: "oauth_pending"; oauth: { flowId: string; url: string } }

export type McpSignInSettings = Omit<McpServerSettings, "location"> & {
  auth: McpConnectionOAuthAuth
}

/** Starts a provider sign-in where the connection will run. */
export async function startMcpSignInAction(
  scope: GatewayScope,
  { auth, endpoint, name }: McpSignInSettings,
  id: string,
  client?: Partial<ManualClient>
): Promise<OAuthStart> {
  const { data, error } = await gatewayAction(
    scope,
    zStartMcpConnectionAuthorizationRequestWritable,
    { auth, client, endpoint, id, name, redirect_url: mcpOAuthCallbackURL() },
    "MCP configuration is invalid",
    [],
    (call, body) => startMcpConnectionAuthorization({ ...call, body })
  )
  return error ? { error } : startedAuthorization(scope, data)
}

export async function restartMcpSignInAction(
  scope: GatewayScope,
  name: string,
  revision: string,
  id: string,
  client?: Partial<ManualClient>
): Promise<OAuthStart> {
  const { data, error } = await gatewayAction(
    scope,
    zStartMcpConnectionReauthorizationRequestWritable.extend({ name: zMcpConnectionName }),
    { client, id, name, redirect_url: mcpOAuthCallbackURL(), revision },
    "This request is invalid",
    [],
    (call, { name, ...body }) =>
      startMcpConnectionReauthorization({ ...call, path: { name }, body })
  )
  return error ? { error } : startedAuthorization(scope, data)
}

export async function submitScopedMcpFormAction(
  scope: GatewayScope,
  operation: string,
  action: McpFormInput
): Promise<McpResult> {
  const parsed = mcpFormSchema.safeParse(action)
  if (!parsed.success)
    return { error: invalidForm("MCP configuration is invalid", parsed.error.issues) }
  const values = parsed.data
  if (values.auth_mode === "oauth") {
    return { error: { code: "oauth_required", message: "Sign in to the provider first." } }
  }
  const token = values.auth_mode === "bearer" ? values.bearer_token : undefined
  let location: McpConnectionAuthLocation = defaultMcpAuthLocation
  if (values.bearer_location_header_name) {
    const prefix = values.bearer_location_header_prefix
    location = {
      header: {
        name: values.bearer_location_header_name,
        ...(prefix !== undefined && { prefix }),
      },
    }
  }
  const call = serverCall(scope.workspaceId, scope.organizationId, scope.installationId)
  const result = await createMcpConnection({
    ...call,
    headers: { ...call.headers, "Idempotency-Key": operation },
    body: {
      name: values.name,
      endpoint: {
        url: values.endpoint_url,
        timeout: values.endpoint_timeout,
        insecure_skip_verify: false,
        headers: Object.fromEntries(values.extra_headers.map(({ key, value }) => [key, value])),
      },
      auth: token ? { bearer: { location } } : {},
      credentials: token ? { bearer: { token } } : {},
    },
  })
  if (result.error) return { error: result.error }

  updateTag(mcpsTag)
  return { success: true }
}

export async function deleteScopedMcpFormAction(
  scope: GatewayScope,
  name: string,
  _: FormState,
  formData: FormData
): Promise<FormState> {
  const { error } = await gatewayAction(
    scope,
    z.object({ name: zMcpConnectionName, operation: z.uuid(), revision: z.string().min(1) }),
    { name, operation: formData.get("operation"), revision: formData.get("revision") },
    "Reload this page before deleting the connection",
    [mcpsTag],
    (call, { name, operation, revision }) =>
      deleteMcpConnection({
        ...call,
        headers: { ...call.headers, "Idempotency-Key": operation, "If-Match": revision },
        path: { name },
      })
  )
  return error ? { error } : { success: true }
}

/** Authorizes a new connection for the browser to encrypt. It never receives the token. */
export async function prepareMcpAction(
  scope: GatewayScope,
  id: string,
  { name, endpoint, location }: McpServerSettings
): Promise<{ prepared: PreparedCredential } | { error: GatewayError }> {
  const { data, error } = await gatewayAction(
    scope,
    zPrepareMcpConnectionCredentialRequest,
    { id, name, endpoint, auth: { location } },
    "MCP configuration is invalid",
    [],
    (call, body) => prepareMcpConnectionCredential({ ...call, body })
  )
  return error ? { error } : { prepared: data }
}

const submissionSchema = zSubmitCredentialRequest.extend({ id: z.uuid() })

/** Relays an encrypted token. */
export async function submitMcpAction(
  scope: GatewayScope,
  id: string,
  envelope: string
): Promise<{ credential: Credential } | { error: GatewayError }> {
  const { data, error } = await gatewayAction(
    scope,
    submissionSchema,
    { id, envelope },
    "The encrypted token is invalid",
    [mcpsTag],
    (call, { id, envelope }) =>
      submitMcpConnectionCredential({ ...call, path: { credentialId: id }, body: { envelope } })
  )
  return error ? { error } : { credential: data }
}

export async function prepareMcpReplacementAction(
  scope: GatewayScope,
  id: string,
  { expectedRevision, name }: McpReplacement
): Promise<{ prepared: PreparedCredential } | { error: GatewayError }> {
  const { data, error } = await gatewayAction(
    scope,
    zPrepareMcpConnectionReplacementRequest.extend({ name: zMcpConnectionName }),
    { expected_revision: expectedRevision, id, name },
    "This request is invalid",
    [],
    (call, { name, ...body }) => prepareMcpConnectionReplacement({ ...call, path: { name }, body })
  )
  return error ? { error } : { prepared: data }
}

export async function submitMcpReplacementAction(
  scope: GatewayScope,
  name: string,
  id: string,
  envelope: string
): Promise<{ credential: Credential } | { error: GatewayError }> {
  const { data, error } = await gatewayAction(
    scope,
    submissionSchema.extend({ name: zMcpConnectionName }),
    { id, envelope, name },
    "The encrypted token is invalid",
    [mcpsTag],
    (call, { id, envelope, name }) =>
      submitMcpConnectionReplacement({
        ...call,
        path: { name, credentialId: id },
        body: { envelope },
      })
  )
  return error ? { error } : { credential: data }
}

export async function cancelMcpCredentialAction(
  scope: GatewayScope,
  _: FormState,
  formData: FormData
): Promise<FormState> {
  const { error } = await gatewayAction(
    scope,
    z.object({ id: z.uuid(), name: zMcpConnectionName, purpose: zCredentialPurpose }),
    formData,
    "This request is invalid",
    [mcpsTag],
    (call, { id, name, purpose }) =>
      purpose === "create"
        ? cancelMcpConnectionCredential({ ...call, path: { credentialId: id } })
        : cancelMcpConnectionReplacement({ ...call, path: { name, credentialId: id } })
  )
  return error ? { error } : { success: true }
}

export async function reauthenticateMcpAction(
  { installationId, organizationId, workspaceId }: GatewayScope,
  name: string,
  operation: string,
  revision: string,
  token: string
): Promise<McpResult> {
  const call = serverCall(workspaceId, organizationId, installationId)
  const loaded = await getMcpConnection({
    path: { name },
    query: { scope: workspaceId ? "Workspace" : "Organisation" },
    ...call,
  })
  if (loaded.error) return { error: loaded.error }
  const connection = loaded.data
  if (!connection.can_reauthenticate)
    return { error: { code: "forbidden", message: "You cannot re-authenticate this connection." } }
  if (connection.revision !== revision) {
    return { error: { code: "conflict", message: "Connection changed. Reload before retrying." } }
  }
  const saved = await reauthenticateMcpConnection({
    ...call,
    headers: { ...call.headers, "Idempotency-Key": operation, "If-Match": revision },
    path: { name },
    body: { credentials: { bearer: { token } } },
  })
  if (saved.error) return { error: saved.error }
  updateTag(mcpsTag)
  return { success: true }
}
