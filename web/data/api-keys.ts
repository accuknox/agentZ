import "server-only"

import { randomUUID } from "node:crypto"
import { defaultKeyHasher } from "@better-auth/api-key"
import { generateRandomString } from "better-auth/crypto"
import { and, eq, inArray, isNull } from "drizzle-orm"
import { serverCall } from "@/data/gateway"
import { getDB, schema } from "@/db"
import { agentAPIKeyConfigID, webhookAPIKeyConfigID } from "@/lib/api-key-config"
import { dayjs } from "@/lib/format"
import { getGatewayAuthToken } from "@/lib/gateway/auth"
import { getWorkspace, listAgents, listWorkflowSummaries, type Error } from "@/lib/gateway/client"
import type { CreateAPIKeyFormValues } from "@/lib/validation/api-key"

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

/** createAPIKey issues a key for the creator and returns its secret, which is never stored. */
export async function createAPIKey(
  creator: APIKeyCreator,
  workspaceId: string,
  input: APIKeyTargetSelection & Pick<CreateAPIKeyFormValues, "name" | "expiresInDays">
): Promise<
  { key: { id: string; name: string; secret: string }; error?: undefined } | { error: Error }
> {
  const checked = await checkAPIKeyTargets(creator, workspaceId, input)
  if (checked.error) return { error: checked.error }

  const configId = input.type === "agent" ? agentAPIKeyConfigID : webhookAPIKeyConfigID
  const prefix = input.type === "agent" ? "opk_" : "whk_"
  const secret = `${prefix}${generateRandomString(64, "a-z", "A-Z")}`
  const keyID = `apikey-${randomUUID()}`
  const now = dayjs()
  const expiresAt =
    input.expiresInDays === "none" ? null : now.add(Number(input.expiresInDays), "day").toDate()
  const targetAgents = [...new Set(checked.targets.map((target) => target.agentName))]

  try {
    const hash = await defaultKeyHasher(secret)
    await getDB().transaction(async (tx) => {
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

      const owners = await tx
        .select({ agentName: schema.agentOwners.agentName })
        .from(schema.agentOwners)
        .where(
          and(
            eq(schema.agentOwners.organizationId, creator.organizationId),
            eq(schema.agentOwners.workspaceId, workspaceId),
            inArray(schema.agentOwners.agentName, targetAgents)
          )
        )
        .for("share")
      if (owners.length !== targetAgents.length) throw new Error("API key target no longer exists")

      await tx.insert(schema.apikeys).values({
        configId,
        createdAt: now.toDate(),
        enabled: true,
        expiresAt,
        id: keyID,
        key: hash,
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
        .values(checked.targets.map((target) => ({ ...target, apiKeyId: keyID })))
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
    })
  } catch {
    return { error: { code: "API_KEY_CREATE_FAILED", message: "Failed to create API key." } }
  }

  return { key: { id: keyID, name: input.name, secret } }
}
