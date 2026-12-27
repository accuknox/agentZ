import "server-only"

import { cookies } from "next/headers"
import * as z from "zod"
import { type Authorization, type Error as GatewayError } from "@/lib/gateway/client"
import type { GatewayScope } from "@/lib/gateway/call"
import type { PreparedCredential } from "@/lib/gateway/client"

// Each sign-in has its own cookie, so tabs and late responses cannot affect another one.
const cookiePrefix = "agentz-oauth-"
const cookiePath = "/mcps/oauth"

// The gateway binds each sign-in to its session, resource and target. This only says
// which sign-in a callback answers and which scope to call the gateway for.
const pendingSchema = z.object({
  id: z.uuid(),
  state: z.string().min(1),
  organizationId: z.string().min(1),
  workspaceId: z.string().min(1).optional(),
})

export type PendingAuthorization = z.infer<typeof pendingSchema>

/** pendingAuthorization returns the matching sign-in that this browser started. */
export async function pendingAuthorization(
  key: "id" | "state",
  value: string | null
): Promise<PendingAuthorization | undefined> {
  for (const cookie of (await cookies()).getAll()) {
    if (!cookie.name.startsWith(cookiePrefix)) continue
    try {
      const pending = pendingSchema.parse(JSON.parse(cookie.value))
      if (pending[key] === value) return pending
    } catch {
      // The browser can send anything here.
    }
  }
  return undefined
}

export async function forgetAuthorization(id: string) {
  const cookieStore = await cookies()
  cookieStore.delete({ name: cookiePrefix + id, path: cookiePath })
}

export type OAuthStart =
  | { error: GatewayError }
  | { status: "oauth_pending"; oauth: { flowId: string; url: string } }
  | { status: "client_required"; prepared: PreparedCredential }

/** startedAuthorization turns the gateway's answer into the next step for the browser. */
export async function startedAuthorization(
  scope: GatewayScope,
  authorization: Authorization
): Promise<OAuthStart> {
  const { challenge, id, message, prepared, state } = authorization
  if (state === "client_required" && prepared) return { status: "client_required", prepared }
  if (state !== "waiting" || !challenge) return { error: { code: "oauth_failed", message } }
  const callbackState = new URL(challenge.url).searchParams.get("state")
  if (!callbackState) {
    return { error: { code: "oauth_failed", message: "The sign-in could not be started." } }
  }
  const pending = {
    id,
    state: callbackState,
    organizationId: scope.organizationId,
    workspaceId: scope.workspaceId,
  } satisfies PendingAuthorization
  const cookieStore = await cookies()
  cookieStore.set(cookiePrefix + id, JSON.stringify(pending), {
    httpOnly: true,
    sameSite: "lax",
    secure: process.env.NODE_ENV === "production",
    path: cookiePath,
    maxAge: 15 * 60,
  })
  return { status: "oauth_pending", oauth: { flowId: id, url: challenge.url } }
}
