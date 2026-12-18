import "server-only"

import { randomUUID } from "node:crypto"
import { defaultKeyHasher } from "@better-auth/api-key"
import { generateRandomString } from "better-auth/crypto"
import { and, eq, inArray, isNull, or } from "drizzle-orm"
import { serverCall } from "@/data/gateway"
import { getDB, schema } from "@/db"
import { agentAPIKeyConfigID, webhookAPIKeyConfigID } from "@/lib/api-key-config"
import { dayjs } from "@/lib/format"
import { getGatewayAuthToken } from "@/lib/gateway/auth"
import { getWorkspace, listAgents, listWorkflowSummaries, type Error } from "@/lib/gateway/client"
import { targetKey, type CreateAPIKeyFormValues } from "@/lib/validation/api-key"

type APIKeyCreator = { organizationId: string; userId: string; userName: string }

type APIKeyTargetSelection =
  | { type: "agent"; agentNames: string[] }
  | { type: "webhook"; workflows: Array<{ agentName: string; workflowName: string }> }

type APIKeyTarget = {
  targetType: "agent" | "workflow"
  agentName: string
  workflowName: string
}

const targetCheckFailed = {
  code: "API_KEY_CREATE_FAILED",
  message: "Failed to validate API key targets.",
}

function creatorCall(creator: APIKeyCreator, workspaceId?: string) {
  return {
    ...serverCall(workspaceId, creator.organizationId),
    auth: () =>
      getGatewayAuthToken(creator.organizationId, creator.userId, creator.userName, workspaceId),
  }
}

/** checkAPIKeyTargets confirms the creator may reach the Workspace and every selected target. */
export async function checkAPIKeyTargets(
  creator: APIKeyCreator,
  workspaceId: string,
  selection: APIKeyTargetSelection
): Promise<{ targets: APIKeyTarget[]; error?: undefined } | { error: Error }> {
  const access = await getWorkspace({ ...creatorCall(creator), path: { workspaceId } })
  if (access.error) return { error: access.error }

  const call = creatorCall(creator, workspaceId)
  const agents = await listAgents(call)
  if (agents.error) return { error: targetCheckFailed }
  const allowedAgents = new Set(agents.data.agents.map((agent) => agent.name))

  if (selection.type === "agent") {
    const agentNames = [...new Set(selection.agentNames)].toSorted()
    const refused = agentNames.find((agentName) => !allowedAgents.has(agentName))
    if (refused) {
      return { error: { code: "INVALID_FORM", message: `Agent ${refused} is not accessible.` } }
    }
    return {
      targets: agentNames.map((agentName) => ({
        agentName,
        targetType: "agent",
        workflowName: "",
      })),
    }
  }

  const workflowsByAgent = new Map<string, Set<string>>()
  for (const { agentName, workflowName } of selection.workflows) {
    if (!allowedAgents.has(agentName)) {
      return { error: { code: "INVALID_FORM", message: "A selected workflow is not accessible." } }
    }
    workflowsByAgent.set(
      agentName,
      (workflowsByAgent.get(agentName) ?? new Set()).add(workflowName)
    )
  }

  const workflowResults = await Promise.all(
    [...workflowsByAgent].map(async ([agentName, selectedNames]) => ({
      agentName,
      selectedNames,
      result: await listWorkflowSummaries({ ...call, path: { agentName } }),
    }))
  )
  const targets: APIKeyTarget[] = []
  for (const { agentName, selectedNames, result } of workflowResults) {
    if (result.error) return { error: targetCheckFailed }
    const allowedWorkflows = new Set(result.data.map((workflow) => workflow.workflow_name))
    for (const workflowName of selectedNames) {
      if (!allowedWorkflows.has(workflowName)) {
        return {
          error: {
            code: "INVALID_FORM",
            message: `Workflow ${agentName}/${workflowName} is not accessible.`,
          },
        }
      }
      targets.push({ agentName, targetType: "workflow", workflowName })
    }
  }
  return { targets }
}

/** lockTargetAccess locks the Workspace, Membership and target Agents, so access can't change before commit. */
async function lockTargetAccess(
  tx: Pick<ReturnType<typeof getDB>, "select">,
  creator: APIKeyCreator,
  workspaceId: string,
  agentNames: string[]
) {
  const [workspace] = await tx
    .select({ id: schema.workspaces.id })
    .from(schema.workspaces)
    .where(
      and(
        eq(schema.workspaces.id, workspaceId),
        eq(schema.workspaces.organizationId, creator.organizationId),
        isNull(schema.workspaces.deletedAt)
      )
    )
    .for("update")
    .limit(1)
  if (!workspace) throw new Error("active Workspace is required")

  const [member] = await tx
    .select({ id: schema.members.id })
    .from(schema.members)
    .where(
      and(
        eq(schema.members.organizationId, creator.organizationId),
        eq(schema.members.userId, creator.userId),
        isNull(schema.members.disabledAt)
      )
    )
    .for("update")
    .limit(1)
  if (!member) throw new Error("active Membership is required")
  const currentAccess = await getWorkspace({ ...creatorCall(creator), path: { workspaceId } })
  if (currentAccess.error) throw new Error("Workspace access was revoked")
  if (agentNames.length === 0) return

  const owners = await tx
    .select({ agentName: schema.agentOwners.agentName })
    .from(schema.agentOwners)
    .where(
      and(
        eq(schema.agentOwners.organizationId, creator.organizationId),
        eq(schema.agentOwners.workspaceId, workspaceId),
        inArray(schema.agentOwners.agentName, agentNames)
      )
    )
    .for("share")
  if (owners.length !== agentNames.length) throw new Error("API key target no longer exists")
}

type APIKeyInput = APIKeyTargetSelection & Pick<CreateAPIKeyFormValues, "name" | "expiresInDays">

/** createAPIKey issues a key for the creator and returns its secret, which is never stored. */
export async function createAPIKey(
  creator: APIKeyCreator,
  workspaceId: string,
  input: APIKeyInput
): Promise<
  { key: { id: string; name: string; secret: string }; error?: undefined } | { error: Error }
> {
  const checked = await checkAPIKeyTargets(creator, workspaceId, input)
  if (checked.error) return { error: checked.error }
  try {
    const key = await getDB().transaction((tx) =>
      insertAPIKey(tx, creator, workspaceId, input, checked.targets)
    )
    return { key }
  } catch {
    return { error: { code: "API_KEY_CREATE_FAILED", message: "Failed to create API key." } }
  }
}

/**
 * insertAPIKey writes a key for targets that checkAPIKeyTargets accepted, within the caller's
 * transaction. It throws when the creator's access changed since the check.
 */
export async function insertAPIKey(
  tx: Pick<ReturnType<typeof getDB>, "select" | "insert">,
  creator: APIKeyCreator,
  workspaceId: string,
  input: APIKeyInput,
  targets: APIKeyTarget[]
) {
  const configId = input.type === "agent" ? agentAPIKeyConfigID : webhookAPIKeyConfigID
  const prefix = input.type === "agent" ? "opk_" : "whk_"
  const secret = `${prefix}${generateRandomString(64, "a-z", "A-Z")}`
  const keyID = `apikey-${randomUUID()}`
  const now = dayjs()
  const expiresAt =
    input.expiresInDays === "none" ? null : now.add(Number(input.expiresInDays), "day").toDate()

  await lockTargetAccess(tx, creator, workspaceId, [
    ...new Set(targets.map((target) => target.agentName)),
  ])
  await tx.insert(schema.apikeys).values({
    configId,
    createdAt: now.toDate(),
    enabled: true,
    expiresAt,
    id: keyID,
    key: await defaultKeyHasher(secret),
    name: input.name,
    prefix,
    rateLimitEnabled: false,
    referenceId: creator.organizationId,
    requestCount: 0,
    start: secret.slice(0, 10),
    updatedAt: now.toDate(),
  })
  await tx.insert(schema.apiKeyScopes).values({
    apiKeyId: keyID,
    creatorUserId: creator.userId,
    organizationId: creator.organizationId,
    workspaceId,
  })
  await tx
    .insert(schema.apiKeyTargets)
    .values(targets.map((target) => ({ ...target, apiKeyId: keyID })))
  await tx.insert(schema.eventTrailEvents).values({
    actorId: creator.userId,
    actorType: "user",
    action: "api_key.create",
    after: [
      { field: "name", value: input.name },
      { field: "state", value: "active" },
    ],
    category: "api_key",
    id: `event-trail-${randomUUID()}`,
    organizationId: creator.organizationId,
    result: "succeeded",
    targetId: keyID,
    targetType: "api_key",
    workspaceId,
  })
  return { id: keyID, name: input.name, secret }
}

type APIKeyTargetInput = Pick<APIKeyTarget, "agentName" | "workflowName">

const invalidKey = { code: "INVALID_FORM", message: "Invalid API key." }

/** findOwnKey reads an unrevoked OpenCode or webhook key of the owner, with its target keys sorted. */
async function findOwnKey(
  db: Pick<ReturnType<typeof getDB>, "select">,
  owner: APIKeyCreator,
  workspaceId: string,
  keyID: string,
  lock?: "update"
) {
  const query = db
    .select({ configId: schema.apikeys.configId })
    .from(schema.apiKeyScopes)
    .innerJoin(schema.apikeys, eq(schema.apikeys.id, schema.apiKeyScopes.apiKeyId))
    .where(
      and(
        eq(schema.apiKeyScopes.apiKeyId, keyID),
        eq(schema.apiKeyScopes.organizationId, owner.organizationId),
        eq(schema.apiKeyScopes.workspaceId, workspaceId),
        eq(schema.apiKeyScopes.creatorUserId, owner.userId),
        isNull(schema.apiKeyScopes.revokedAt),
        inArray(schema.apikeys.configId, [agentAPIKeyConfigID, webhookAPIKeyConfigID])
      )
    )
    .limit(1)
  const [key] = await (lock ? query.for(lock) : query)
  if (!key) return

  const targets = await db
    .select({
      agentName: schema.apiKeyTargets.agentName,
      workflowName: schema.apiKeyTargets.workflowName,
    })
    .from(schema.apiKeyTargets)
    .where(eq(schema.apiKeyTargets.apiKeyId, keyID))
  return {
    type: key.configId === agentAPIKeyConfigID ? ("agent" as const) : ("webhook" as const),
    targets: targets.map(targetKey).toSorted(),
  }
}

/**
 * setAPIKeyTargets replaces what the owner's key reaches. Only additions are checked, so the owner
 * can always drop a target they no longer have access to.
 */
export async function setAPIKeyTargets(
  owner: APIKeyCreator,
  workspaceId: string,
  keyID: string,
  { previous, targets }: { previous: APIKeyTargetInput[]; targets: APIKeyTargetInput[] }
): Promise<{ error?: Error }> {
  const key = await findOwnKey(getDB(), owner, workspaceId, keyID)
  if (!key) return { error: invalidKey }

  const webhook = key.type === "webhook"
  if ([...previous, ...targets].some((target) => Boolean(target.workflowName) !== webhook)) {
    return { error: { code: "INVALID_FORM", message: "Invalid API key targets." } }
  }
  const desired = new Map(targets.map((target) => [targetKey(target), target]))
  if (desired.size === 0) {
    return {
      error: {
        code: "INVALID_FORM",
        message: "A key must reach at least one target. Revoke it instead.",
      },
    }
  }
  const after = [...desired.keys()].toSorted()
  if (after.join() === key.targets.join()) return {}
  const seen = [...new Set(previous.map(targetKey))].toSorted()
  if (seen.join() !== key.targets.join()) {
    return {
      error: {
        code: "API_KEY_CHANGED",
        message: "This key changed since you opened it. Refresh and try again.",
      },
    }
  }

  const current = new Set(key.targets)
  const added = [...desired].filter(([label]) => !current.has(label)).map(([, target]) => target)
  if (added.length) {
    const checked = await checkAPIKeyTargets(
      owner,
      workspaceId,
      key.type === "agent"
        ? { type: "agent", agentNames: added.map((target) => target.agentName) }
        : { type: "webhook", workflows: added }
    )
    if (checked.error) return { error: checked.error }
  }
  const targetType: APIKeyTarget["targetType"] = key.type === "agent" ? "agent" : "workflow"
  const addedAgents = [...new Set(added.map((target) => target.agentName))]

  try {
    await getDB().transaction(async (tx) => {
      await lockTargetAccess(tx, owner, workspaceId, addedAgents)
      const locked = await findOwnKey(tx, owner, workspaceId, keyID, "update")
      if (!locked) throw new Error("API key is no longer active")
      if (locked.targets.join() !== key.targets.join()) throw new Error("API key changed")

      // Kept targets keep their dates, so the key still refuses an Agent recreated since.
      const removed = previous.filter((target) => !desired.has(targetKey(target)))
      if (removed.length) {
        await tx
          .delete(schema.apiKeyTargets)
          .where(
            and(
              eq(schema.apiKeyTargets.apiKeyId, keyID),
              or(
                ...removed.map((target) =>
                  and(
                    eq(schema.apiKeyTargets.agentName, target.agentName),
                    eq(schema.apiKeyTargets.workflowName, target.workflowName)
                  )
                )
              )
            )
          )
      }
      if (added.length) {
        await tx
          .insert(schema.apiKeyTargets)
          .values(added.map((target) => ({ ...target, apiKeyId: keyID, targetType })))
      }
      await tx
        .update(schema.apikeys)
        .set({ updatedAt: dayjs().toDate() })
        .where(eq(schema.apikeys.id, keyID))
      await tx.insert(schema.eventTrailEvents).values({
        actorId: owner.userId,
        actorType: "user",
        action: "api_key.update",
        before: [{ field: "targets", value: key.targets.join(", ") }],
        after: [{ field: "targets", value: after.join(", ") }],
        category: "api_key",
        id: `event-trail-${randomUUID()}`,
        organizationId: owner.organizationId,
        result: "succeeded",
        targetId: keyID,
        targetType: "api_key",
        workspaceId,
      })
    })
  } catch {
    return { error: { code: "API_KEY_UPDATE_FAILED", message: "Failed to update API key." } }
  }
  return {}
}
