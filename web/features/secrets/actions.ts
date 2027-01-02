"use server"

import "server-only"
import { startedAuthorization, type OAuthStart } from "@/data/oauth"
import { mcpOAuthCallbackURL } from "@/lib/mcp-oauth-callback-url"
import type { ManualClient } from "@/features/credentials/use-provider-sign-in"
import { currentGatewayAuthContext } from "@/lib/gateway/auth"
import { gatewayAction } from "@/data/gateway"

import * as z from "zod"
import {
  cancelSecretCredential,
  deleteSecret,
  prepareSecretCredential,
  putSecret,
  startSecretAuthorization,
  submitSecretCredential,
  type Credential,
  type Error as GatewayError,
  type PreparedCredential,
  type StartSecretAuthorizationRequest,
} from "@/lib/gateway/client"
import {
  zStartSecretAuthorizationRequestWritable,
  zSubmitCredentialRequest,
} from "@/lib/gateway/client/zod.gen"
import { workspaceAgentSecretsTag, secretsTag } from "@/data/cache"
import { getCurrentUserPreferences } from "@/data/user-preferences"
import {
  prepareSecretInputSchema,
  saveLoginInputSchema,
  secretFormInputSchema,
  secretKeySchema,
} from "@/lib/validation/secrets"
import type { FormState, PutSecretFormState } from "@/data/types"

type SecretActionScope = {
  basePath: string
  workspaceId: string
}

export async function putSecretFormAction(
  scope: SecretActionScope,
  agentName: string,
  _: PutSecretFormState,
  formData: FormData
): Promise<PutSecretFormState> {
  const { data, error } = await gatewayAction(
    scope,
    secretFormInputSchema,
    formData,
    "Secret configuration is invalid",
    [secretsTag, workspaceAgentSecretsTag(scope.workspaceId, agentName)],
    async (call, values) => {
      const preferences = await getCurrentUserPreferences()
      return putSecret({
        ...call,
        path: { agentName },
        query: { update_sandbox: preferences.updateSandbox },
        body: { type: "static", ...values },
      })
    }
  )
  return error ? { error } : { success: true, warning: data.warning }
}

export type SaveLoginInput = z.input<typeof saveLoginInputSchema>

/** Creates a website login, or replaces the username and password of one. */
export async function saveLoginAction(
  scope: SecretActionScope,
  agentName: string,
  input: SaveLoginInput
): Promise<PutSecretFormState> {
  const { data, error } = await gatewayAction(
    scope,
    saveLoginInputSchema,
    input,
    "This login is invalid",
    [secretsTag, workspaceAgentSecretsTag(scope.workspaceId, agentName)],
    async (call, body) => {
      const preferences = await getCurrentUserPreferences()
      return putSecret({
        ...call,
        path: { agentName },
        query: { update_sandbox: preferences.updateSandbox },
        body: { type: "login", ...body },
      })
    }
  )
  return error ? { error } : { success: true, warning: data.warning }
}

export type PrepareSecretInput = z.input<typeof prepareSecretInputSchema>

/** Authorizes a secret for the browser to encrypt. It never receives the value. */
export async function prepareSecretAction(
  scope: SecretActionScope,
  agentName: string,
  id: string,
  input: PrepareSecretInput
): Promise<{ prepared: PreparedCredential } | { error: GatewayError }> {
  const { data, error } = await gatewayAction(
    scope,
    z.object({ id: z.uuid(), settings: prepareSecretInputSchema }),
    { id, settings: input },
    "Secret configuration is invalid",
    [],
    async (call, { id, settings }) => {
      const preferences = settings.purpose === "create" ? await getCurrentUserPreferences() : null
      return prepareSecretCredential({
        ...call,
        path: { agentName },
        body: {
          id,
          ...settings,
          ...(preferences && { update_sandbox: preferences.updateSandbox }),
        },
      })
    }
  )
  return error ? { error } : { prepared: data }
}

/** Relays an encrypted value. */
export async function submitSecretAction(
  scope: SecretActionScope,
  agentName: string,
  id: string,
  envelope: string
): Promise<{ credential: Credential } | { error: GatewayError }> {
  const { data, error } = await gatewayAction(
    scope,
    zSubmitCredentialRequest.extend({ id: z.uuid() }),
    { id, envelope },
    "The encrypted secret is invalid",
    [secretsTag, workspaceAgentSecretsTag(scope.workspaceId, agentName)],
    (call, { id, envelope }) =>
      submitSecretCredential({
        ...call,
        path: { agentName, credentialId: id },
        body: { envelope },
      })
  )
  return error ? { error } : { credential: data }
}

export async function cancelSecretAction(
  scope: SecretActionScope,
  agentName: string,
  _: FormState,
  formData: FormData
): Promise<FormState> {
  const { error } = await gatewayAction(
    scope,
    z.object({ id: z.uuid() }),
    formData,
    "This request is invalid",
    [secretsTag, workspaceAgentSecretsTag(scope.workspaceId, agentName)],
    (call, { id }) => cancelSecretCredential({ ...call, path: { agentName, credentialId: id } })
  )
  return error ? { error } : { success: true }
}

export type SecretSignInSettings = Pick<
  StartSecretAuthorizationRequest,
  "auth" | "endpoint_url" | "hosts" | "key" | "provider"
>

export type StartOAuthSecretAction = (
  agentName: string,
  settings: SecretSignInSettings,
  id: string,
  client?: Partial<ManualClient>
) => Promise<OAuthStart>

/** Starts a provider sign-in where the agent runs. */
export async function startOAuthSecretAction(
  scope: SecretActionScope,
  agentName: string,
  settings: SecretSignInSettings,
  id: string,
  client?: Partial<ManualClient>
): Promise<OAuthStart> {
  const [{ organizationId }, preferences] = await Promise.all([
    currentGatewayAuthContext(),
    getCurrentUserPreferences(),
  ])
  const { data, error } = await gatewayAction(
    scope,
    zStartSecretAuthorizationRequestWritable,
    {
      ...settings,
      client,
      id,
      redirect_url: mcpOAuthCallbackURL(),
      update_sandbox: preferences.updateSandbox,
    },
    "OAuth secret configuration is invalid",
    [],
    (call, body) => startSecretAuthorization({ ...call, path: { agentName }, body })
  )
  return error
    ? { error }
    : startedAuthorization({ organizationId, workspaceId: scope.workspaceId }, data)
}

export async function deleteSecretFormAction(
  scope: SecretActionScope,
  agentName: string,
  _: FormState,
  formData: FormData
): Promise<FormState> {
  const { error } = await gatewayAction(
    scope,
    z.object({ key: secretKeySchema }),
    formData,
    "Secret configuration is invalid",
    [secretsTag, workspaceAgentSecretsTag(scope.workspaceId, agentName)],
    (call, { key }) => deleteSecret({ ...call, path: { agentName }, body: { keys: [key] } })
  )
  return error ? { error } : { success: true }
}
