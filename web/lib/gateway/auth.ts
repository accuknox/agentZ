import "server-only"

import { cache } from "react"
import { and, eq, isNull } from "drizzle-orm"
import { getOrganizationSession, getPrivateOrganizationSession } from "@/data/organizations"
import { getDB, schema } from "@/db"
import { getAuth } from "@/lib/auth"
import type { GenericEndpointContext } from "@better-auth/core"
import { resolveSigningKey, signJWT, type ResolvedSigningKey } from "better-auth/plugins/jwt"
import type { JWTPayload } from "jose"
import { dayjs } from "@/lib/format"
import { GatewayUnauthorizedError, OrganizationAccessError } from "@/lib/gateway/errors"

type GatewayAuthContext = {
  organizationId: string
  sessionId: string
  userId: string
  userName: string
}

/** currentGatewayAuthContext checks access to the requested or active organization. */
export async function currentGatewayAuthContext(
  organizationId?: string
): Promise<GatewayAuthContext> {
  return gatewayAuthContext(await getOrganizationSession(), organizationId)
}

/** privateGatewayAuthContext is currentGatewayAuthContext for "use cache: private" scopes. */
export async function privateGatewayAuthContext(
  organizationId?: string
): Promise<GatewayAuthContext> {
  return gatewayAuthContext(await getPrivateOrganizationSession(), organizationId)
}

function gatewayAuthContext(
  organizationSession: Awaited<ReturnType<typeof getPrivateOrganizationSession>>,
  organizationId?: string
): GatewayAuthContext {
  if (!organizationSession) {
    throw new GatewayUnauthorizedError()
  }

  const organization = organizationSession.organizations.find(
    (candidate) => candidate.id === (organizationId ?? organizationSession.activeOrganizationId)
  )
  if (!organization) {
    if (organizationId !== undefined) throw new OrganizationAccessError()
    throw new GatewayUnauthorizedError()
  }

  return {
    organizationId: organization.id,
    sessionId: organizationSession.session.session.id,
    userId: organizationSession.session.user.id,
    userName: organizationSession.session.user.name,
  }
}

/** currentGatewayAuthToken signs identity for the selected scope, and the gateway resolves grants per request. */
export async function currentGatewayAuthToken(
  workspaceId?: string,
  organizationId?: string
): Promise<string> {
  const state = await currentGatewayAuthContext(organizationId)
  return getGatewayAuthToken(
    state.organizationId,
    state.userId,
    state.userName,
    workspaceId,
    state.sessionId
  )
}

/** privateGatewayAuthToken is currentGatewayAuthToken for "use cache: private" scopes. */
export async function privateGatewayAuthToken(
  workspaceId?: string,
  organizationId?: string
): Promise<string> {
  const state = await privateGatewayAuthContext(organizationId)
  return signGatewayAuthToken(
    state.organizationId,
    state.userId,
    state.userName,
    workspaceId,
    state.sessionId,
    privateWorkspaceExists
  )
}

/** getGatewayAuthToken signs server-selected scope without changing browser context. */
export const getGatewayAuthToken = cache(signGatewayAuthToken)

async function signGatewayAuthToken(
  organizationId: string,
  userId: string,
  userName: string,
  workspaceId?: string,
  browserSessionId?: string,
  exists = workspaceExists
): Promise<string> {
  if (workspaceId && !(await exists(organizationId, workspaceId))) {
    throw new GatewayUnauthorizedError()
  }
  return signGatewayJWT({
    // Streams revalidate this server-side session instead of disconnecting
    // whenever the short-lived request credential expires.
    ...(browserSessionId ? { browser_session_id: browserSessionId } : {}),
    iat: dayjs().unix(),
    organization_id: organizationId,
    scope_id: workspaceId ?? organizationId,
    scope_type: workspaceId ? "workspace" : "organization",
    sub: userId,
    user_id: userId,
    user_name: userName,
  })
}

async function privateWorkspaceExists(organizationId: string, workspaceId: string) {
  "use cache: private"
  return workspaceExists(organizationId, workspaceId)
}

async function workspaceExists(organizationId: string, workspaceId: string) {
  const [workspace] = await getDB()
    .select({ id: schema.workspaces.id })
    .from(schema.workspaces)
    .where(
      and(
        eq(schema.workspaces.id, workspaceId),
        eq(schema.workspaces.organizationId, organizationId),
        isNull(schema.workspaces.deletedAt)
      )
    )
    .limit(1)
  return workspace !== undefined
}

// Keys rotate monthly and stay published for a grace period afterwards, so a
// key held for a few minutes past rotation still verifies. Holding it avoids
// reading, decrypting and importing the key for every token.
const signingKeyLifetimeMs = 2 * 60_000
let signingKey: { expiresAt: number; key: Promise<ResolvedSigningKey | null> } | undefined

async function signGatewayJWT(payload: JWTPayload): Promise<string> {
  const context = await getAuth().$context
  const ctx = { context } as GenericEndpointContext
  const options = context.getPlugin("jwt")?.options
  if (!signingKey || signingKey.expiresAt <= Date.now()) {
    const key = resolveSigningKey(ctx, options)
    signingKey = { expiresAt: Date.now() + signingKeyLifetimeMs, key }
  }
  const current = signingKey
  try {
    return await signJWT(ctx, {
      options,
      payload,
      resolvedKey: (await current.key) ?? undefined,
    })
  } catch (error) {
    if (signingKey === current) signingKey = undefined
    throw error
  }
}
