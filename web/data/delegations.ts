import "server-only"

import { createHash, randomBytes, randomUUID } from "node:crypto"
import { isDeepStrictEqual } from "node:util"
import {
  and,
  arrayContained,
  asc,
  desc,
  eq,
  gt,
  inArray,
  isNotNull,
  isNull,
  not,
  or,
  sql,
} from "drizzle-orm"
import { z } from "zod"
import { getDB, schema } from "@/db"
import { getAuth, getAuthSession } from "@/lib/auth"
import { activateOrganization, isActiveSuperadmin } from "@/data/organizations"
import {
  checkDelegationSelection,
  delegationRequest,
  externalAgentAccess,
  type DelegationRequest,
} from "@/lib/delegation"
import { DEVICE_CODE_GRANT_TYPE } from "@better-auth/oauth-provider"
import {
  apiKeyGrantType,
  apiKeyModel,
  applicationType,
  delegationModelCompatibility,
  delegationRequiresModel,
  oauthApplicationInput,
} from "@/lib/validation/delegation"
import type { DelegationCatalog } from "@/lib/gateway/client"

/** saveOAuthApplication delegates protocol metadata and secret generation to Better Auth. */
export async function saveOAuthApplication(
  organizationId: string,
  input: z.input<typeof oauthApplicationInput>,
  clientId?: string
) {
  const data = oauthApplicationInput.parse(input)
  const session = await getAuthSession()
  if (!session || !(await isActiveSuperadmin(getDB(), organizationId, session.session.user.id)))
    throw new Error("Only an organization superadmin can manage applications.")
  await activateOrganization(organizationId)
  const grantTypes =
    data.type === "api_key"
      ? [apiKeyGrantType]
      : [
          "refresh_token",
          ...data.loginMethods.map((method) =>
            method === "device_code" ? DEVICE_CODE_GRANT_TYPE : method
          ),
        ]
  const responseTypes: "code"[] = grantTypes.includes("authorization_code") ? ["code"] : []
  const auth = getAuth()
  let savedClientId: string
  let secret: string | undefined
  if (clientId) {
    const [client] = await getDB()
      .select()
      .from(schema.oauthClients)
      .where(
        and(
          eq(schema.oauthClients.clientId, clientId),
          eq(schema.oauthClients.referenceId, organizationId)
        )
      )
    if (!client) throw new Error("Application not found.")
    if (applicationType(client) !== data.type)
      throw new Error("Create a new application to change its client type.")
    if (data.type !== "api_key")
      await auth.api.adminUpdateOAuthClient({
        headers: session.requestHeaders,
        body: {
          client_id: clientId,
          update: {
            client_name: data.name,
            redirect_uris: data.redirectUris.length ? data.redirectUris : undefined,
            scope: data.scopes.join(" "),
            grant_types: grantTypes,
            response_types: responseTypes,
            skip_consent: false,
          },
        },
      })
    savedClientId = clientId
  } else if (data.type === "api_key") {
    savedClientId = randomUUID()
  } else {
    const client = await auth.api.adminCreateOAuthClient({
      headers: session.requestHeaders,
      body: {
        client_name: data.name,
        redirect_uris: data.redirectUris.length ? data.redirectUris : undefined,
        scope: data.scopes.join(" "),
        application_type: data.type === "native" ? "native" : "web",
        token_endpoint_auth_method: data.type === "confidential" ? "client_secret_basic" : "none",
        grant_types: grantTypes,
        response_types: responseTypes,
        require_pkce: true,
        skip_consent: false,
      },
    })
    savedClientId = client.client_id
    secret = client.client_secret
  }
  try {
    await getDB().transaction(async (tx) => {
      // Keep validated metadata and origins from the same save under the client lock.
      const metadata = {
        referenceId: organizationId,
        userId: null,
        name: data.name,
        redirectUris: data.redirectUris,
        scopes: data.scopes,
        grantTypes,
        responseTypes,
        skipConsent: false,
      }
      // Better Auth registers OAuth clients only. An API key client has no protocol metadata or secret.
      if (data.type === "api_key" && !clientId)
        await tx.insert(schema.oauthClients).values({
          ...metadata,
          id: randomUUID(),
          clientId: savedClientId,
          tokenEndpointAuthMethod: "none",
          createdAt: new Date(),
          updatedAt: new Date(),
        })
      else
        await tx
          .update(schema.oauthClients)
          .set(metadata)
          .where(eq(schema.oauthClients.clientId, savedClientId))
      await tx
        .delete(schema.oauthClientOrigins)
        .where(eq(schema.oauthClientOrigins.clientId, savedClientId))
      if (data.authorizedOrigins.length)
        await tx
          .insert(schema.oauthClientOrigins)
          .values(data.authorizedOrigins.map((origin) => ({ clientId: savedClientId, origin })))
      if (!clientId) return
      // A reduced scope ceiling immediately invalidates grants that exceed it.
      await tx
        .update(schema.delegationGrants)
        .set({ revokedAt: new Date() })
        .where(
          and(
            eq(schema.delegationGrants.clientId, savedClientId),
            isNull(schema.delegationGrants.revokedAt),
            not(arrayContained(schema.delegationGrants.scopes, data.scopes))
          )
        )
    })
  } catch (error) {
    if (!clientId && data.type !== "api_key")
      await auth.api.deleteOAuthClient({
        headers: session.requestHeaders,
        body: { client_id: savedClientId },
      })
    throw error
  }
  return { clientId: savedClientId, secret }
}

/** changeOAuthApplication governs ownership before native deletion or rotation. */
export async function changeOAuthApplication(
  organizationId: string,
  clientId: string,
  operation: "delete" | "rotate" | "disable" | "enable"
) {
  const session = await getAuthSession()
  if (!session || !(await isActiveSuperadmin(getDB(), organizationId, session.session.user.id)))
    throw new Error("Only an organization superadmin can manage applications.")
  const [client] = await getDB()
    .select()
    .from(schema.oauthClients)
    .where(
      and(
        eq(schema.oauthClients.clientId, clientId),
        eq(schema.oauthClients.referenceId, organizationId)
      )
    )
  if (!client) throw new Error("Application not found.")
  await activateOrganization(organizationId)
  if (operation === "rotate") {
    if (client.tokenEndpointAuthMethod === "none")
      throw new Error("Public clients do not have a secret.")
    const rotated = await getAuth().api.rotateClientSecret({
      headers: session.requestHeaders,
      body: { client_id: clientId },
    })
    return { secret: rotated.client_secret }
  }
  if (operation === "delete") {
    await getAuth().api.deleteOAuthClient({
      headers: session.requestHeaders,
      body: { client_id: clientId },
    })
    return {}
  }
  await getDB().transaction(async (tx) => {
    await tx
      .update(schema.oauthClients)
      .set({ disabled: operation === "disable" })
      .where(eq(schema.oauthClients.clientId, clientId))
    if (operation === "disable") {
      await tx
        .update(schema.delegationGrants)
        .set({ revokedAt: new Date() })
        .where(
          and(
            eq(schema.delegationGrants.clientId, clientId),
            isNull(schema.delegationGrants.revokedAt)
          )
        )
      await tx
        .delete(schema.delegationTransactions)
        .where(eq(schema.delegationTransactions.clientId, clientId))
      for (const table of [
        schema.oauthRefreshTokens,
        schema.oauthAccessTokens,
        schema.oauthConsents,
      ])
        await tx.delete(table).where(eq(table.clientId, clientId))
    }
  })
  return {}
}

/** getApplicationGuardrails limits policy assignments to superadmins of the application's organization. */
export async function getApplicationGuardrails(
  organizationId: string,
  clientId: string,
  installationId?: string
) {
  const session = await getAuthSession()
  if (!session || !(await isActiveSuperadmin(getDB(), organizationId, session.session.user.id)))
    return
  if (installationId !== undefined) {
    if (!z.uuid().safeParse(installationId).success) return
    const [cluster] = await getDB()
      .select({ id: schema.installations.id })
      .from(schema.installations)
      .where(
        and(
          eq(schema.installations.id, installationId),
          eq(schema.installations.organizationId, organizationId),
          isNull(schema.installations.deletedAt)
        )
      )
    if (!cluster) return
  }
  const [application] = await getDB()
    .select({
      policies: schema.applicationGuardrails.policies,
      updatedAt: schema.applicationGuardrails.updatedAt,
    })
    .from(schema.oauthClients)
    .leftJoin(
      schema.externalAgents,
      eq(schema.externalAgents.clientId, schema.oauthClients.clientId)
    )
    .leftJoin(
      schema.applicationGuardrails,
      and(
        eq(schema.applicationGuardrails.clientId, schema.oauthClients.clientId),
        installationId
          ? eq(schema.applicationGuardrails.installationId, installationId)
          : isNull(schema.applicationGuardrails.installationId)
      )
    )
    .where(
      and(
        eq(schema.oauthClients.clientId, clientId),
        eq(schema.oauthClients.referenceId, organizationId),
        isNull(schema.externalAgents.clientId)
      )
    )
  if (!application) return
  await activateOrganization(organizationId)
  return {
    userId: session.session.user.id,
    assignment: { policies: application.policies ?? [] },
    updatedAt: application.updatedAt?.toISOString(),
  }
}

/** setOrganizationDelegation turns off resource grants permanently until fresh consent. */
export async function setOrganizationDelegation(organizationId: string, enabled: boolean) {
  const session = await getAuthSession()
  if (!session || !(await isActiveSuperadmin(getDB(), organizationId, session.session.user.id)))
    throw new Error("Only an organization superadmin can change resource delegation.")
  await getDB().transaction(async (tx) => {
    await tx
      .insert(schema.organizationDelegation)
      .values({ organizationId, enabled })
      .onConflictDoUpdate({
        target: schema.organizationDelegation.organizationId,
        set: { enabled },
      })
    await tx
      .select({
        notification: sql`pg_notify('agentz_external_agents', ${schema.externalAgents.workspaceId})`,
      })
      .from(schema.externalAgents)
      .where(eq(schema.externalAgents.organizationId, organizationId))
    if (enabled) return
    const revoked = await tx
      .update(schema.delegationGrants)
      .set({ revokedAt: new Date() })
      .where(
        and(
          eq(schema.delegationGrants.organizationId, organizationId),
          isNull(schema.delegationGrants.revokedAt)
        )
      )
      .returning({ id: schema.delegationGrants.id })
    const ids = revoked.map((grant) => grant.id)
    if (!ids.length) return
    await tx
      .delete(schema.delegationTransactions)
      .where(inArray(schema.delegationTransactions.grantId, ids))
    for (const table of [schema.oauthRefreshTokens, schema.oauthAccessTokens, schema.oauthConsents])
      await tx.delete(table).where(inArray(table.referenceId, ids))
  })
}

/** disconnectOAuthApplication revokes every snapshot, pending request and token family for this user and client. */
export async function disconnectOAuthApplication(clientId: string) {
  const session = await getAuthSession()
  if (!session) throw new Error("Sign in to manage connected applications.")
  await revokeOAuthApplication(clientId, session.session.user.id)
}

/** revokeOAuthApplication removes a user's grants after the caller has checked management authority. */
export async function revokeOAuthApplication(clientId: string, userId: string) {
  await getDB().transaction(async (tx) => {
    // Consent approval takes the same lock. A concurrent approval must finish
    // before disconnect, or find its transaction removed afterwards.
    await tx
      .select({ clientId: schema.oauthClients.clientId })
      .from(schema.oauthClients)
      .where(eq(schema.oauthClients.clientId, clientId))
      .for("update")
    await tx
      .update(schema.delegationGrants)
      .set({ revokedAt: new Date() })
      .where(
        and(
          eq(schema.delegationGrants.clientId, clientId),
          eq(schema.delegationGrants.userId, userId),
          isNull(schema.delegationGrants.revokedAt)
        )
      )
    await tx
      .delete(schema.delegationTransactions)
      .where(
        and(
          eq(schema.delegationTransactions.clientId, clientId),
          eq(schema.delegationTransactions.userId, userId)
        )
      )
    for (const table of [schema.oauthRefreshTokens, schema.oauthAccessTokens, schema.oauthConsents])
      await tx.delete(table).where(and(eq(table.clientId, clientId), eq(table.userId, userId)))
    await tx
      .select({
        notification: sql`pg_notify('agentz_external_agents', ${schema.externalAgents.workspaceId})`,
      })
      .from(schema.externalAgents)
      .where(eq(schema.externalAgents.clientId, clientId))
  })
}

/** apiKeySecret returns a key to show once, with the hash and display prefix stored for it. */
function apiKeySecret() {
  const key = `azk_${randomBytes(32).toString("base64url")}`
  return {
    key,
    hash: createHash("sha256").update(key).digest("base64url"),
    start: key.slice(0, 12),
  }
}

/** APIKey is an unrevoked key with its grant's permissions and the resources its selection grants. */
export type APIKey = Awaited<ReturnType<typeof listAPIKeys>>[number]

/** listAPIKeys reads unrevoked keys of one member or one organization's applications. Callers check authority. */
export async function listAPIKeys(owner: { userId: string } | { organizationId: string }) {
  const rows = await getDB()
    .select({
      id: schema.delegationAPIKeys.id,
      start: schema.delegationAPIKeys.start,
      createdAt: schema.delegationAPIKeys.createdAt,
      expiresAt: schema.delegationAPIKeys.expiresAt,
      lastUsedAt: schema.delegationAPIKeys.lastUsedAt,
      clientId: schema.oauthClients.clientId,
      application: schema.oauthClients.name,
      organizationId: schema.delegationGrants.organizationId,
      organization: schema.organizations.name,
      scopes: schema.delegationGrants.scopes,
      owner: schema.users.name,
      email: schema.users.email,
      image: schema.users.image,
      selection: schema.delegationGrants.selection,
    })
    .from(schema.delegationAPIKeys)
    .innerJoin(
      schema.delegationGrants,
      eq(schema.delegationGrants.id, schema.delegationAPIKeys.grantId)
    )
    .innerJoin(
      schema.oauthClients,
      eq(schema.oauthClients.clientId, schema.delegationGrants.clientId)
    )
    .innerJoin(schema.users, eq(schema.users.id, schema.delegationGrants.userId))
    .leftJoin(schema.organizations, eq(schema.organizations.id, schema.oauthClients.referenceId))
    .where(
      and(
        isNull(schema.delegationGrants.revokedAt),
        "userId" in owner
          ? eq(schema.delegationGrants.userId, owner.userId)
          : eq(schema.oauthClients.referenceId, owner.organizationId)
      )
    )
    .orderBy(desc(schema.delegationAPIKeys.createdAt))
  const workspaceIds = [
    ...new Set(
      rows.flatMap((row) =>
        [...row.selection.models, ...row.selection.mcp].map((item) => item.workspace_id)
      )
    ),
  ]
  const workspaces = workspaceIds.length
    ? await getDB()
        .select({ id: schema.workspaces.id, name: schema.workspaces.name })
        .from(schema.workspaces)
        .where(inArray(schema.workspaces.id, workspaceIds))
    : []
  const workspaceNames = new Map(workspaces.map((workspace) => [workspace.id, workspace.name]))
  return rows.map(({ selection, ...row }) => ({
    ...row,
    application: row.application ?? "Application",
    expired: row.expiresAt !== null && row.expiresAt <= new Date(),
    models: selection.models.map((model) =>
      apiKeyModel(model, workspaceNames.get(model.workspace_id) ?? "Unknown workspace")
    ),
    selection: {
      models: selection.models.map(
        ({ model_info: _info, api_compatibility: _compatibility, ...model }) => model
      ),
      mcp: selection.mcp,
    },
    workspaces: Object.fromEntries(
      [...selection.models, ...selection.mcp].map((item) => [
        item.workspace_id,
        workspaceNames.get(item.workspace_id) ?? item.workspace_id,
      ])
    ),
  }))
}

/** revokeAPIKey ends a key for its owner or a superadmin of the application's organization. */
export async function revokeAPIKey(id: string) {
  const session = await getAuthSession()
  if (!session) throw new Error("Sign in to manage API keys.")
  const userId = session.session.user.id
  const [key] = await getDB()
    .select({
      grantId: schema.delegationAPIKeys.grantId,
      userId: schema.delegationGrants.userId,
      organizationId: schema.oauthClients.referenceId,
    })
    .from(schema.delegationAPIKeys)
    .innerJoin(
      schema.delegationGrants,
      eq(schema.delegationGrants.id, schema.delegationAPIKeys.grantId)
    )
    .innerJoin(
      schema.oauthClients,
      eq(schema.oauthClients.clientId, schema.delegationGrants.clientId)
    )
    .where(eq(schema.delegationAPIKeys.id, id))
  const authorized =
    key &&
    (key.userId === userId ||
      (key.organizationId !== null &&
        (await isActiveSuperadmin(getDB(), key.organizationId, userId))))
  if (!authorized) throw new Error("API key not found.")
  await getDB()
    .update(schema.delegationGrants)
    .set({ revokedAt: new Date() })
    .where(
      and(eq(schema.delegationGrants.id, key.grantId), isNull(schema.delegationGrants.revokedAt))
    )
}

/**
 * rotateAPIKey replaces a live key's secret in place, so its grant, selection and lifetime carry
 * over. It replaces only the secret whose display prefix the caller saw, so a retried or
 * concurrent rotation cannot invalidate the replacement another response shows.
 */
export async function rotateAPIKey(id: string, start: string) {
  const session = await getAuthSession()
  if (!session) throw new Error("Sign in to manage API keys.")
  const secret = apiKeySecret()
  const keys = schema.delegationAPIKeys
  const [rotated] = await getDB()
    .update(keys)
    .set({
      hash: secret.hash,
      start: secret.start,
      createdAt: sql`now()`,
      expiresAt: sql`now() + (${keys.expiresAt} - ${keys.createdAt})`,
    })
    .where(
      and(
        eq(keys.id, id),
        eq(keys.start, start),
        or(isNull(keys.expiresAt), gt(keys.expiresAt, sql`now()`)),
        inArray(
          keys.grantId,
          getDB()
            .select({ id: schema.delegationGrants.id })
            .from(schema.delegationGrants)
            .where(
              and(
                eq(schema.delegationGrants.userId, session.session.user.id),
                isNull(schema.delegationGrants.revokedAt)
              )
            )
        )
      )
    )
    .returning({ id: keys.id })
  if (!rotated) throw new Error("This API key changed or is no longer available.")
  return { key: secret.key }
}

/** approveDelegation records an immutable selection against one signed authorization request. */
export async function approveDelegation(
  request: DelegationRequest,
  organizationId: string | null,
  selection: DelegationCatalog
) {
  const session = await getAuthSession()
  if (!session) throw new Error("Sign in to continue.")
  const user = session.session.user
  const transaction = await delegationRequest(request, user.id, session.session.session.id)
  const agent = await externalAgentAccess(transaction.clientId, user)
  if (
    agent &&
    ((organizationId !== null && agent.organizationId !== organizationId) ||
      [...selection.models, ...selection.mcp].some(
        (resource) => resource.workspace_id !== agent.workspaceId
      ))
  )
    throw new Error("This agent can only access its owner's selected workspace.")
  const inference = transaction.scopes.includes("inference:use")
  const mcp = transaction.scopes.includes("mcp:use")
  if ((!inference && selection.models.length) || (!mcp && selection.mcp.length))
    throw new Error("The application did not request those resources.")
  if (
    !selection.models.length &&
    delegationRequiresModel(agent?.kind, request.type, transaction.scopes)
  )
    throw new Error("Choose at least one model.")
  if (!inference && !mcp && organizationId)
    throw new Error("Identity access does not require an organization.")
  if (!selection.models.length && !selection.mcp.length) organizationId = null
  if ((selection.models.length || selection.mcp.length) && !organizationId)
    throw new Error("Select an organization.")
  if (transaction.type === "api_key" && organizationId !== transaction.organizationId)
    throw new Error("Select models from the application's organization.")
  if (organizationId)
    selection = await checkDelegationSelection(organizationId, selection, user, "consent")
  for (const model of selection.models) {
    if (delegationModelCompatibility(agent?.kind, model) === undefined) {
      throw new Error("A selected model is not supported by this application.")
    }
  }
  // Display names and click order do not change authority. Preserve the stored
  // order when reusing a grant because it identifies the projected routes.
  function matchesSelection(previous: DelegationCatalog) {
    if (
      !isDeepStrictEqual(
        new Set(previous.models.map((model) => model.id)),
        new Set(selection.models.map((model) => model.id))
      ) ||
      previous.mcp.length !== selection.mcp.length
    )
      return false
    return previous.mcp.every((connection) => {
      const selected = selection.mcp.find((item) => item.id === connection.id)
      if (!selected) return false
      return (
        isDeepStrictEqual(new Set(connection.tools), new Set(selected.tools)) &&
        isDeepStrictEqual(new Set(connection.prompts), new Set(selected.prompts)) &&
        isDeepStrictEqual(new Set(connection.resources), new Set(selected.resources))
      )
    })
  }
  let key: string | undefined
  const grantId = await getDB().transaction(async (tx) => {
    const [client] = await tx
      .select()
      .from(schema.oauthClients)
      .where(eq(schema.oauthClients.clientId, transaction.clientId))
      .for("update")
    if (
      !client ||
      client.disabled ||
      !transaction.scopes.every((scope) => client.scopes?.includes(scope))
    )
      throw new Error("This application is no longer available for the requested scopes.")
    if (organizationId) {
      const [setting] = await tx
        .select()
        .from(schema.organizationDelegation)
        .where(
          and(
            eq(schema.organizationDelegation.organizationId, organizationId),
            eq(schema.organizationDelegation.enabled, true)
          )
        )
        .for("update")
      if (!setting) throw new Error("This organization no longer allows resource delegation.")
    }
    if (transaction.type === "api_key") {
      const id = randomUUID()
      const secret = apiKeySecret()
      key = secret.key
      await tx.insert(schema.delegationGrants).values({
        id,
        clientId: transaction.clientId,
        userId: user.id,
        organizationId,
        scopes: transaction.scopes,
        resources: transaction.resources,
        selection,
        approvedAt: new Date(),
      })
      // The secret is shown once, so a retry cannot return it again. It
      // must not leave a second live key either.
      const [issued] = await tx
        .insert(schema.delegationAPIKeys)
        .values({
          id: transaction.id,
          grantId: id,
          hash: secret.hash,
          start: secret.start,
          expiresAt: transaction.expiresAt,
        })
        .onConflictDoNothing({ target: schema.delegationAPIKeys.id })
        .returning({ id: schema.delegationAPIKeys.id })
      if (!issued)
        throw new Error(
          "This API key was already created and its secret shown once. Revoke it if you did not save it, then create another."
        )
      return id
    }
    let grantId: string | null = null
    if (transaction.type === "authorization_code") {
      const [pending] = await tx
        .select()
        .from(schema.delegationTransactions)
        .where(
          and(
            eq(schema.delegationTransactions.id, transaction.id),
            gt(schema.delegationTransactions.expiresAt, new Date())
          )
        )
        .for("update")
      if (!pending) throw new Error("Authorization request expired.")
      grantId = pending.grantId
    } else {
      const [pending] = await tx
        .select()
        .from(schema.deviceCodes)
        .where(
          and(
            eq(schema.deviceCodes.id, transaction.id),
            eq(schema.deviceCodes.userId, user.id),
            eq(schema.deviceCodes.oauthClientId, client.clientId),
            eq(schema.deviceCodes.status, "pending"),
            gt(schema.deviceCodes.expiresAt, new Date())
          )
        )
        .for("update")
      if (!pending || !client.grantTypes?.includes(DEVICE_CODE_GRANT_TYPE))
        throw new Error("This device request expired or is no longer allowed.")
      grantId = pending.referenceId
    }
    if (grantId) {
      const [grant] = await tx
        .select()
        .from(schema.delegationGrants)
        .where(
          and(eq(schema.delegationGrants.id, grantId), isNull(schema.delegationGrants.revokedAt))
        )
      if (!grant || grant.organizationId !== organizationId || !matchesSelection(grant.selection))
        throw new Error(
          "This request already has a different selection. Start again from the application."
        )
      return grant.id
    }
    const existing = await tx
      .select()
      .from(schema.delegationGrants)
      .where(
        and(
          eq(schema.delegationGrants.clientId, transaction.clientId),
          eq(schema.delegationGrants.userId, user.id),
          isNull(schema.delegationGrants.revokedAt),
          isNotNull(schema.delegationGrants.approvedAt)
        )
      )
      .orderBy(asc(schema.delegationGrants.createdAt))
    const same = existing.find(
      (grant) =>
        grant.organizationId === organizationId &&
        transaction.scopes.every((scope) => grant.scopes.includes(scope)) &&
        transaction.resources.every((resource) => grant.resources.includes(resource)) &&
        matchesSelection(grant.selection)
    )
    const id = same?.id ?? randomUUID()
    if (!same)
      await tx.insert(schema.delegationGrants).values({
        id,
        clientId: transaction.clientId,
        userId: user.id,
        organizationId,
        scopes: transaction.scopes,
        resources: transaction.resources,
        selection,
        approvedAt: new Date(),
      })
    if (agent)
      await tx.execute(sql`select pg_notify('agentz_external_agents', ${agent.workspaceId})`)
    if (transaction.type === "device_code") {
      await tx
        .update(schema.deviceCodes)
        .set({ referenceId: id, sessionId: session.session.session.id, status: "approved" })
        .where(eq(schema.deviceCodes.id, transaction.id))
      return id
    }
    await tx
      .update(schema.delegationTransactions)
      .set({ grantId: id })
      .where(eq(schema.delegationTransactions.id, transaction.id))
    return id
  })
  return { grantId, key }
}

/** denyDeviceDelegation rejects only a pending device owned by the signed-in account. */
export async function denyDeviceDelegation(
  request: Extract<DelegationRequest, { type: "device_code" }>
) {
  const session = await getAuthSession()
  if (!session) throw new Error("Sign in to continue.")
  const device = await delegationRequest(
    request,
    session.session.user.id,
    session.session.session.id
  )
  if (device.type !== "device_code") throw new Error("Use a device request.")
  const denied = await getDB()
    .update(schema.deviceCodes)
    .set({ status: "denied" })
    .where(
      and(
        eq(schema.deviceCodes.id, device.id),
        eq(schema.deviceCodes.userId, session.session.user.id),
        eq(schema.deviceCodes.status, "pending"),
        gt(schema.deviceCodes.expiresAt, new Date())
      )
    )
    .returning({ id: schema.deviceCodes.id })
  if (!denied.length) throw new Error("This device request expired or was already used.")
}
