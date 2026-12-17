import "server-only"

import { cacheLife, cacheTag } from "next/cache"
import { and, asc, desc, eq, inArray, isNull } from "drizzle-orm"
import { apiKeysTag, workflowRunsTag, workspaceWorkflowRunsTag } from "@/data/cache"
import { privateCall } from "@/data/gateway"
import { getDB, schema } from "@/db"
import { agentAPIKeyConfigID, webhookAPIKeyConfigID } from "@/lib/api-key-config"
import { allPages } from "@/lib/gateway/call"
import { listWorkflowWebhookTriggers } from "@/lib/gateway/client"
import { privateGatewayAuthContext } from "@/lib/gateway/auth"
import { dayjs } from "@/lib/format"

type APIKeySummaryByID = Record<
  string,
  {
    display: string
    name?: string
    revoked: boolean
  }
>

type WorkspaceAPIKeyTarget = {
  targetType: "agent" | "workflow"
  agentName: string
  workflowName: string
}

type WorkspaceAPIKey = {
  id: string
  name: string | null
  prefix: string | null
  expiresAt: Date | null
  createdAt: Date
  creatorUserId: string
  creatorName: string
  creatorEmail: string
  enabled: boolean | null
  expired: boolean
  revokedAt: string | null
  revokedReason: string | null
  targets: WorkspaceAPIKeyTarget[]
}

export type UserAPIKey = WorkspaceAPIKey & {
  workspaceId: string
  workspaceName: string
  workspaceSlug: string
}

export type APIKeyRow = {
  id: string
  name: string
  start: string
  createdAt: Date
  expiresAt: Date | null
  lastTriggeredAt?: string | null
  owned: boolean
  owner: { name: string; email: string; image: string | null }
  targets: Array<{ agentName: string; workflowName: string }>
}

/** The viewer's unrevoked OpenCode keys in the Workspace, each with every Agent it reaches. */
export async function listOpenCodeAPIKeysCachedQuery(workspaceId: string): Promise<APIKeyRow[]> {
  "use cache: private"

  cacheLife("minutes")
  cacheTag(apiKeysTag)

  return listAPIKeys(workspaceId)
}

export async function listWebhookAPIKeysCachedQuery(
  workspaceId: string,
  agentName: string,
  workflowName: string
): Promise<APIKeyRow[]> {
  "use cache: private"

  cacheLife("minutes")
  cacheTag(apiKeysTag, workflowRunsTag, workspaceWorkflowRunsTag(workspaceId))

  const keys = await listAPIKeys(workspaceId, { agentName, workflowName })
  if (!keys.length) return keys

  const call = privateCall(workspaceId)
  const { data, error } = await allPages(
    (query) =>
      listWorkflowWebhookTriggers({
        ...call,
        path: { agentName },
        query: { ...query, workflow_name: workflowName },
      }),
    (page) => page.webhook_triggers
  )
  if (error) return keys
  const lastTriggered = new Map(data.map((row) => [row.api_key_id, row.last_triggered_at]))
  return keys.map((key) => ({ ...key, lastTriggeredAt: lastTriggered.get(key.id) ?? null }))
}

async function listAPIKeys(
  workspaceId: string,
  workflow?: { agentName: string; workflowName: string }
) {
  const auth = await privateGatewayAuthContext()
  const db = getDB()
  const matchingKeys =
    workflow &&
    db
      .select({ id: schema.apiKeyTargets.apiKeyId })
      .from(schema.apiKeyTargets)
      .where(
        and(
          eq(schema.apiKeyTargets.agentName, workflow.agentName),
          eq(schema.apiKeyTargets.workflowName, workflow.workflowName)
        )
      )
  const rows = await db
    .select({
      id: schema.apikeys.id,
      name: schema.apikeys.name,
      start: schema.apikeys.start,
      createdAt: schema.apikeys.createdAt,
      expiresAt: schema.apikeys.expiresAt,
      ownerID: schema.apiKeyScopes.creatorUserId,
      owner: { name: schema.users.name, email: schema.users.email, image: schema.users.image },
      target: {
        agentName: schema.apiKeyTargets.agentName,
        workflowName: schema.apiKeyTargets.workflowName,
      },
    })
    .from(schema.apiKeyScopes)
    .innerJoin(schema.apikeys, eq(schema.apikeys.id, schema.apiKeyScopes.apiKeyId))
    .innerJoin(schema.users, eq(schema.users.id, schema.apiKeyScopes.creatorUserId))
    .innerJoin(
      schema.apiKeyTargets,
      eq(schema.apiKeyTargets.apiKeyId, schema.apiKeyScopes.apiKeyId)
    )
    .where(
      and(
        eq(schema.apiKeyScopes.organizationId, auth.organizationId),
        eq(schema.apiKeyScopes.workspaceId, workspaceId),
        eq(schema.apiKeyScopes.creatorUserId, auth.userId),
        isNull(schema.apiKeyScopes.revokedAt),
        eq(schema.apikeys.configId, workflow ? webhookAPIKeyConfigID : agentAPIKeyConfigID),
        matchingKeys && inArray(schema.apiKeyScopes.apiKeyId, matchingKeys)
      )
    )
    .orderBy(
      desc(schema.apikeys.createdAt),
      desc(schema.apikeys.id),
      asc(schema.apiKeyTargets.agentName),
      asc(schema.apiKeyTargets.workflowName)
    )

  const keys = new Map<string, APIKeyRow>()
  for (const { target, ownerID, ...key } of rows) {
    const existing = keys.get(key.id)
    if (existing) {
      existing.targets.push(target)
      continue
    }
    keys.set(key.id, {
      ...key,
      name: key.name ?? "API key",
      owned: ownerID === auth.userId,
      start: key.start ?? "",
      targets: [target],
    })
  }
  return [...keys.values()]
}

export async function listUserAPIKeysCachedQuery() {
  "use cache: private"

  cacheLife("minutes")
  cacheTag(apiKeysTag)

  const auth = await privateGatewayAuthContext()
  const rows = await getDB()
    .select({
      id: schema.apikeys.id,
      name: schema.apikeys.name,
      prefix: schema.apikeys.prefix,
      expiresAt: schema.apikeys.expiresAt,
      createdAt: schema.apikeys.createdAt,
      creatorUserId: schema.apiKeyScopes.creatorUserId,
      creatorName: schema.users.name,
      creatorEmail: schema.users.email,
      enabled: schema.apikeys.enabled,
      revokedAt: schema.apiKeyScopes.revokedAt,
      revokedReason: schema.apiKeyScopes.revokedReason,
      target: {
        targetType: schema.apiKeyTargets.targetType,
        agentName: schema.apiKeyTargets.agentName,
        workflowName: schema.apiKeyTargets.workflowName,
      },
      workspaceId: schema.workspaces.id,
      workspaceName: schema.workspaces.name,
      workspaceSlug: schema.workspaces.slug,
    })
    .from(schema.apiKeyScopes)
    .innerJoin(schema.apikeys, eq(schema.apikeys.id, schema.apiKeyScopes.apiKeyId))
    .innerJoin(schema.users, eq(schema.users.id, schema.apiKeyScopes.creatorUserId))
    .innerJoin(schema.workspaces, eq(schema.workspaces.id, schema.apiKeyScopes.workspaceId))
    .innerJoin(
      schema.apiKeyTargets,
      eq(schema.apiKeyTargets.apiKeyId, schema.apiKeyScopes.apiKeyId)
    )
    .where(
      and(
        eq(schema.apiKeyScopes.organizationId, auth.organizationId),
        eq(schema.apiKeyScopes.creatorUserId, auth.userId),
        inArray(schema.apikeys.configId, [agentAPIKeyConfigID, webhookAPIKeyConfigID])
      )
    )
    .orderBy(desc(schema.apikeys.createdAt), desc(schema.apikeys.id))

  const now = Date.now()
  const keys = new Map<string, UserAPIKey>()
  for (const { target, ...key } of rows) {
    const existing = keys.get(key.id)
    if (existing) {
      existing.targets.push(target)
      continue
    }
    keys.set(key.id, {
      ...key,
      expired: key.expiresAt !== null && key.expiresAt.getTime() <= now,
      revokedAt: key.revokedAt ? dayjs(key.revokedAt).toISOString() : null,
      targets: [target],
    })
  }
  return [...keys.values()]
}

/** Every member's webhook keys that can start this agent's workflows. */
export async function listWebhookAPIKeyDisplaysCachedQuery(
  workspaceId: string,
  agentName: string
): Promise<APIKeySummaryByID> {
  "use cache: private"

  cacheLife("minutes")
  cacheTag(apiKeysTag)

  const auth = await privateGatewayAuthContext()
  const keys = await getDB()
    .selectDistinct({
      id: schema.apikeys.id,
      name: schema.apikeys.name,
      prefix: schema.apikeys.prefix,
      revokedAt: schema.apiKeyScopes.revokedAt,
    })
    .from(schema.apiKeyScopes)
    .innerJoin(schema.apikeys, eq(schema.apikeys.id, schema.apiKeyScopes.apiKeyId))
    .innerJoin(
      schema.apiKeyTargets,
      eq(schema.apiKeyTargets.apiKeyId, schema.apiKeyScopes.apiKeyId)
    )
    .where(
      and(
        eq(schema.apiKeyScopes.organizationId, auth.organizationId),
        eq(schema.apiKeyScopes.workspaceId, workspaceId),
        eq(schema.apiKeyTargets.agentName, agentName),
        eq(schema.apikeys.configId, webhookAPIKeyConfigID)
      )
    )

  const displaysByID: APIKeySummaryByID = {}
  for (const key of keys) {
    const display = key.prefix
    if (!display) {
      continue
    }
    displaysByID[key.id] = {
      display: `${display}...${key.id.slice(-6)}`,
      name: key.name || undefined,
      revoked: key.revokedAt !== null,
    }
  }

  return displaysByID
}
