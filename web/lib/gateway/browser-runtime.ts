"use client"

import { decodeJwt } from "jose"
import { GatewayUnauthorizedError } from "./errors"
import { clientRedirectToSignIn } from "@/lib/sign-in-redirect"
import type { ClientOptions } from "@/lib/gateway/client"

const gatewayFetchInit = {
  cache: "no-store",
  credentials: "same-origin",
} as const

let gatewayBaseURLPromise: Promise<ClientOptions["baseUrl"]> | undefined
type GatewayToken = { token: Promise<string>; refreshAt: number }
const gatewayTokens = new Map<string, GatewayToken>()

/** clearGatewayTokens drops credentials when the login or organization changes. */
export function clearGatewayTokens(): void {
  gatewayTokens.clear()
}

async function fetchGatewayResponse(
  path: string,
  errorMessage: string,
  field: "baseUrl" | "token"
): Promise<string> {
  const response = await fetch(path, gatewayFetchInit)

  if (response.status === 401) throw new GatewayUnauthorizedError()
  if (!response.ok) {
    throw new Error(errorMessage)
  }

  const value: unknown = (await response.json())?.[field]
  if (typeof value !== "string" || !value) throw new Error(errorMessage)
  return value
}

// Mints are shared. Navigation belongs to the caller that is still active.
async function requireSession<T>(pending: Promise<T>, signal?: AbortSignal | null): Promise<T> {
  try {
    return await pending
  } catch (error) {
    signal?.throwIfAborted()
    if (!(error instanceof GatewayUnauthorizedError)) throw error
    clientRedirectToSignIn()
    throw new Error("Unauthorized", { cause: error })
  }
}

function gatewayOrigin(value: string): string {
  const url = new URL(value)
  if (url.protocol !== "http:" && url.protocol !== "https:") {
    throw new Error("Gateway base URL must use http or https")
  }
  return url.origin
}

/**
 * getGatewayBaseURL returns the browser-safe gateway origin for direct API
 * calls.
 */
export async function getGatewayBaseURL(
  signal?: AbortSignal | null
): Promise<ClientOptions["baseUrl"]> {
  if (!gatewayBaseURLPromise) {
    gatewayBaseURLPromise = fetchGatewayResponse(
      "/api/gateway/base-url",
      "Failed to load gateway base URL",
      "baseUrl"
    )
      .then(gatewayOrigin)
      .catch((error) => {
        gatewayBaseURLPromise = undefined
        throw error
      })
  }

  return requireSession(gatewayBaseURLPromise, signal)
}

function gatewayTokenPath(workspaceId?: string, organizationId?: string): string {
  const params = new URLSearchParams()
  if (workspaceId) params.set("workspace_id", workspaceId)
  if (organizationId !== undefined) params.set("organization_id", organizationId)
  return params.size ? `/api/gateway/token?${params}` : "/api/gateway/token"
}

/**
 * getGatewayToken shares a scoped credential until shortly before expiry.
 * Pending mints are shared too, so concurrent reads do not stampede auth.
 */
export function getGatewayToken(workspaceId?: string, organizationId?: string): Promise<string> {
  return requireSession(cachedGatewayToken(workspaceId, organizationId))
}

async function cachedGatewayToken(workspaceId?: string, organizationId?: string): Promise<string> {
  const scope = gatewayTokenPath(workspaceId, organizationId)
  const current = gatewayTokens.get(scope)
  if (current && current.refreshAt > Date.now()) return current.token
  const entry: GatewayToken = {
    refreshAt: Infinity,
    token: fetchGatewayResponse(scope, "Failed to load gateway token", "token").then((token) => {
      // Older web replicas ignore organization_id. Never send their active-org
      // token on a different organization's request. The gateway verifies the JWT.
      const { exp, organization_id } = decodeJwt(token)
      if (organizationId !== undefined && organization_id !== organizationId) {
        throw new Error("Gateway token belongs to a different organization")
      }
      if (typeof exp !== "number" || !Number.isFinite(exp)) {
        throw new Error("Gateway token has no expiry")
      }
      entry.refreshAt = (exp - 15) * 1_000
      return token
    }),
  }
  gatewayTokens.set(scope, entry)
  try {
    return await entry.token
  } catch (error) {
    if (gatewayTokens.get(scope) === entry) gatewayTokens.delete(scope)
    throw error
  }
}

/**
 * gatewayAuthenticatedFetch supplies a valid scoped JWT on every request,
 * including SDK-managed SSE retries. A rejected bearer is refreshed once.
 */
export async function gatewayAuthenticatedFetch(
  input: RequestInfo | URL,
  init?: RequestInit,
  organizationId?: string
): Promise<Response> {
  const signal = init?.signal ?? (input instanceof Request ? input.signal : undefined)
  signal?.throwIfAborted()
  const requestHeaders = init?.headers ?? (input instanceof Request ? input.headers : undefined)
  const workspaceId = new Headers(requestHeaders).get("X-AgentZ-Workspace-ID") ?? undefined
  const [token, baseUrl] = await Promise.all([
    requireSession(cachedGatewayToken(workspaceId, organizationId), signal),
    getGatewayBaseURL(signal),
  ])
  signal?.throwIfAborted()

  let target = input
  if (!(input instanceof Request)) {
    const url = new URL(input, baseUrl)
    const gateway = new URL(baseUrl)
    url.protocol = gateway.protocol
    url.host = gateway.host
    target = url
  }
  const request = new Request(target, init)
  request.headers.set("Authorization", `Bearer ${token}`)
  // Clone before dispatch so authentication failures can retry JSON, uploads
  // and other request bodies without consuming the caller's stream twice.
  const retry = request.clone()
  const response = await fetch(request)
  if (response.status !== 401) return response
  await response.body?.cancel()
  signal?.throwIfAborted()
  const scope = gatewayTokenPath(workspaceId, organizationId)
  const current = gatewayTokens.get(scope)
  const cached = await current?.token
  if (gatewayTokens.get(scope) === current && cached === token) gatewayTokens.delete(scope)
  retry.headers.set(
    "Authorization",
    `Bearer ${await requireSession(cachedGatewayToken(workspaceId, organizationId), signal)}`
  )
  signal?.throwIfAborted()
  return fetch(retry)
}
