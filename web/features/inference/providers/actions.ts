"use server"

import type { GatewayScope } from "@/lib/gateway/call"
import { gatewayAction, serverCall } from "@/data/gateway"
import "server-only"
import { updateTag } from "next/cache"

import { inferenceProvidersTag, sandboxesTag } from "@/data/cache"
import {
  completeAuthorization,
  createInferenceProvider,
  deleteInferenceProvider,
  pollAuthorization,
  startInferenceProviderAuthorization,
  startInferenceProviderReauthorization,
  updateInferenceProvider,
  type Authorization,
  type CreateInferenceProviderRequestWritable,
  type InferenceModelSuggestion,
  type Error as GatewayError,
  type InferenceProvider,
  type InferenceProviderKind,
  type UpdateInferenceProviderRequestWritable,
} from "@/lib/gateway/client"
import {
  zCreateInferenceProviderRequestWritable,
  zInferenceProviderName,
  zStartInferenceProviderAuthorizationRequest,
  zStartInferenceProviderReauthorizationRequest,
  zUpdateInferenceProviderRequestWritable,
} from "@/lib/gateway/client/zod.gen"
import * as z from "zod"

const claudeRedirectURI = "http://localhost:54545/callback"

export type SubscriptionConnection = {
  /** Names the finished sign-in. The provider's save uses it once. */
  ticket: string
  models: InferenceModelSuggestion[]
}

export type SubscriptionStart =
  | { status: "challenge"; id: string; verificationUri: string; userCode: string; interval: number }
  | { status: "authorization"; id: string; verificationUri: string }
  | { status: "error"; message: string }

export type InferenceOAuthResult =
  { status: "connected"; connection: SubscriptionConnection } | { status: "error"; message: string }

type SaveInferenceProviderState =
  { provider: InferenceProvider; error?: undefined } | { provider?: undefined; error: GatewayError }

type SaveInferenceProviderInput =
  | { providerName: string; body: UpdateInferenceProviderRequestWritable }
  | { providerName?: undefined; body: CreateInferenceProviderRequestWritable }

/** Starts a subscription sign-in where the provider will run. */
export async function startInferenceProviderOAuthAction(
  scope: GatewayScope,
  id: string,
  kind: InferenceProviderKind,
  provider?: { id: string; resourceVersion: string }
): Promise<SubscriptionStart> {
  const { data, error } = provider
    ? await gatewayAction(
        scope,
        zStartInferenceProviderReauthorizationRequest.extend({ name: zInferenceProviderName }),
        { id, kind, name: provider.id, resource_version: provider.resourceVersion },
        "Select a subscription provider",
        [],
        (call, { name, ...body }) =>
          startInferenceProviderReauthorization({ ...call, path: { providerName: name }, body })
      )
    : await gatewayAction(
        scope,
        zStartInferenceProviderAuthorizationRequest,
        { id, kind },
        "Select a subscription provider",
        [],
        (call, body) => startInferenceProviderAuthorization({ ...call, body })
      )
  if (error) return { status: "error", message: error.message }
  if (!data.challenge) return { status: "error", message: data.message }
  const { interval_seconds: interval, url: verificationUri, user_code: userCode } = data.challenge
  return userCode
    ? { status: "challenge", id, verificationUri, userCode, interval: interval ?? 5 }
    : { status: "authorization", id, verificationUri }
}

function connectedSubscription({
  id,
  message,
  models,
  state,
}: Authorization): InferenceOAuthResult {
  return state === "completed" && models
    ? { status: "connected", connection: { ticket: id, models } }
    : { status: "error", message }
}

/** Checks a device sign-in once. A lost response is safe to ask for again. */
export async function pollInferenceProviderOAuthAction(
  scope: GatewayScope,
  id: string
): Promise<InferenceOAuthResult | { status: "pending" }> {
  const { data, error } = await gatewayAction(
    scope,
    z.uuid(),
    id,
    "Start this sign-in again",
    [],
    (call, authorizationId) => pollAuthorization({ ...call, path: { authorizationId } })
  )
  if (error) {
    return error.code === "cluster_unavailable" || error.code === "model_discovery_failed"
      ? { status: "pending" }
      : { status: "error", message: error.message }
  }
  return data.state === "waiting" ? { status: "pending" } : connectedSubscription(data)
}

/** Relays the code from the address Claude sent the browser to. It is never stored. */
export async function completeClaudeSubscriptionOAuthAction(
  scope: GatewayScope,
  callback: string
): Promise<InferenceOAuthResult> {
  const url = URL.parse(callback.trim())
  const code = url?.searchParams.get("code")
  const state = url?.searchParams.get("state")
  if (!url || url.origin + url.pathname !== claudeRedirectURI || !state || !code) {
    return { status: "error", message: "Paste the full callback URL from this sign-in attempt." }
  }
  const { data, error } = await completeAuthorization({
    ...serverCall(scope.workspaceId, scope.organizationId),
    body: { code, state },
  })
  return error ? { status: "error", message: error.message } : connectedSubscription(data)
}

export async function saveInferenceProviderAction(
  scope: GatewayScope,
  input: SaveInferenceProviderInput,
  operation: string
): Promise<SaveInferenceProviderState> {
  const tags = [inferenceProvidersTag, sandboxesTag]
  const message = "Provider configuration is invalid"
  if (
    input.providerName !== undefined &&
    !zInferenceProviderName.safeParse(input.providerName).success
  )
    return { error: { code: "INVALID_FORM", message: "Invalid provider ID" } }
  const result =
    input.providerName === undefined
      ? await gatewayAction(
          scope,
          zCreateInferenceProviderRequestWritable,
          input.body,
          message,
          tags,
          (call, body) =>
            createInferenceProvider({
              ...call,
              headers: { ...call.headers, "Idempotency-Key": operation },
              body,
            })
        )
      : await gatewayAction(
          scope,
          zUpdateInferenceProviderRequestWritable,
          input.body,
          message,
          tags,
          (call, body) =>
            updateInferenceProvider({
              ...call,
              headers: { ...call.headers, "Idempotency-Key": operation },
              path: { providerName: input.providerName },
              body,
            })
        )
  return result.error ? { error: result.error } : { provider: result.data }
}
export async function deleteInferenceProviderAction(
  scope: GatewayScope,
  name: string,
  revision: string,
  operation: string
): Promise<{ error?: GatewayError }> {
  const { error } = await gatewayAction(
    scope,
    zInferenceProviderName,
    name,
    "Invalid provider ID",
    [inferenceProvidersTag, sandboxesTag],
    (call, providerName) =>
      deleteInferenceProvider({
        ...call,
        headers: { ...call.headers, "Idempotency-Key": operation, "If-Match": revision },
        path: { providerName },
      })
  )
  return { error }
}

export async function refreshProviderList() {
  updateTag(inferenceProvidersTag)
  updateTag(sandboxesTag)
}
