"use server"

import "server-only"
import { startOAuth } from "@/data/oauth"
import { gatewayAction, invalidForm } from "@/data/gateway"

import * as z from "zod"
import { deleteSecret, putSecret } from "@/lib/gateway/client"
import { workspaceAgentSecretsTag, secretsTag } from "@/data/cache"
import { getCurrentUserPreferences } from "@/data/user-preferences"
import { defaultMcpAuthLocation, type ParsedMcpForm } from "@/lib/validation/mcp"
import {
  oauthSecretFormInputSchema,
  secretFormInputSchema,
  secretKeySchema,
} from "@/lib/validation/secrets"
import type { FormState, PutSecretFormState } from "@/data/types"

export type SecretActionScope = {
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
export type StartOAuthSecretAction = (
  agentName: string,
  input: z.input<typeof oauthSecretFormInputSchema>
) => Promise<PutSecretFormState>
export async function startOAuthSecretFormAction(
  scope: SecretActionScope,
  agentName: string,
  input: z.input<typeof oauthSecretFormInputSchema>
): Promise<PutSecretFormState> {
  const parsed = oauthSecretFormInputSchema.safeParse(input)
  if (!parsed.success) {
    return {
      error: invalidForm(
        parsed.error.flatten().formErrors[0] ?? "OAuth secret configuration is invalid.",
        parsed.error.issues
      ),
    }
  }

  const form: ParsedMcpForm = {
    name: parsed.data.key,
    endpoint: {
      url: parsed.data.endpoint_url,
      insecure_skip_verify: false,
      headers: {},
    },
    authMode: "oauth",
    oauth: {
      issuer: parsed.data.issuer,
      authorizationEndpoint: parsed.data.authorization_endpoint,
      tokenEndpoint: parsed.data.token_endpoint,
      registrationEndpoint: parsed.data.registration_endpoint,
      resource: parsed.data.resource,
      scopes: parsed.data.scopes,
      location: defaultMcpAuthLocation,
      clientId: parsed.data.client_id || undefined,
      clientSecret: parsed.data.client_secret || undefined,
    },
  }

  return startOAuth({
    kind: "secret",
    form,
    workspaceId: scope.workspaceId,
    secret: {
      agentName,
      key: parsed.data.key,
      hosts: parsed.data.hosts,
      provider: parsed.data.provider,
    },
  })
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
