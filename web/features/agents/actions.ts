"use server"

import "server-only"
import { gatewayAction, serverCall } from "@/data/gateway"

import { invalidateResource } from "@/data/page-selection"
import * as z from "zod"
import { revalidatePath, updateTag } from "next/cache"
import {
  createAgent,
  createAgentTool,
  deleteAgent,
  deleteAgentTool,
  deleteAgentShare,
  transferAgentOwner,
  updateAgent,
  updateAgentTool,
  type AgentTool,
  upsertAgentShare,
  type Workspace,
} from "@/lib/gateway/client"
import type { FormState, WorkspacePath } from "@/data/types"
import { createAgentSimpleFormSchema, type AgentFormValues } from "@/lib/validation/agent"
import {
  agentsTag,
  skillsTag,
  agentWorkflowsTag,
  workspaceWorkflowRunsTag,
  workspaceDashboardsTag,
  workspaceWorkflowsTag,
  workspaceAgentSecretsTag,
} from "@/data/cache"
import { zAgentShareCapability, zWriteAgentToolRequest } from "@/lib/gateway/client/zod.gen"

/** saveAgentToolAction preserves uploaded source as a structured action argument. */
export async function saveAgentToolAction(
  workspaceId: string,
  agentName: string,
  resourceVersion: string,
  tool: AgentTool,
  replacing: boolean
) {
  return gatewayAction(
    { workspaceId },
    zWriteAgentToolRequest,
    { resource_version: resourceVersion, tool },
    "Check the tool fields before uploading.",
    [agentsTag],
    (call, body) =>
      replacing
        ? updateAgentTool({ ...call, path: { agentName, toolName: body.tool.name }, body })
        : createAgentTool({ ...call, path: { agentName }, body })
  )
}
/** deleteAgentToolAction removes the resource version reviewed in the confirmation. */
export async function deleteAgentToolAction(
  workspaceId: string,
  agentName: string,
  toolName: string,
  resourceVersion: string
) {
  const result = await deleteAgentTool({
    ...serverCall(workspaceId),
    path: { agentName, toolName },
    query: { resource_version: resourceVersion },
  })
  if (result.error) return { error: result.error }
  updateTag(agentsTag)
  return { data: result.data }
}

export type AgentActionScope = {
  workspaceType: Workspace["type"]
  workspaceId: string
  workspacePath: WorkspacePath
}

export type AgentAccessFormState = {
  error?: string
  success?: boolean
}

const transferAgentOwnerFormSchema = z.object({
  owner_user_id: z.string().min(1, "Choose a new owner"),
})

const upsertAgentShareFormSchema = z.object({
  target_kind: z.enum(["user", "team"]),
  target_id: z.string().min(1, "Choose a share target"),
  capabilities: z.array(zAgentShareCapability).min(1, "Choose at least one capability"),
})

const deleteAgentShareFormSchema = z.object({
  share_id: z.string().min(1, "Choose a share"),
})

export async function createAgentFormAction(
  scope: AgentActionScope,
  values: AgentFormValues,
  operation: string
): Promise<FormState> {
  const { error } = await gatewayAction(
    scope,
    createAgentSimpleFormSchema,
    values,
    "Agent configuration is invalid",
    [agentsTag, skillsTag],
    (call, data) =>
      createAgent({
        ...call,
        headers: { ...call.headers, "Idempotency-Key": operation },
        body: { name: data.name, ...agentBody(data) },
      })
  )
  return error ? { error } : { success: true }
}
export async function updateAgentFormAction(
  scope: AgentActionScope,
  agentName: string,
  values: AgentFormValues,
  operation: string,
  revision?: string
): Promise<FormState> {
  const { error } = await gatewayAction(
    scope,
    createAgentSimpleFormSchema.omit({ name: true }),
    values,
    "Agent configuration is invalid",
    [agentsTag, skillsTag],
    (call, data) =>
      updateAgent({
        ...call,
        headers: {
          ...call.headers,
          "Idempotency-Key": operation,
          ...(revision && { "If-Match": revision }),
        },
        path: { agentName },
        body: agentBody(data),
      })
  )
  return error ? { error } : { success: true }
}
function agentBody(data: Omit<AgentFormValues, "name">) {
  return {
    appearance: data.appearance,
    auto_archive_hours: data.autoArchiveHours,
    sandbox: data.sandbox,
    skills: data.skills,
    browser: { enabled: data.browserEnabled },
    memory: { enabled: data.memoryEnabled },
    opencode: {
      instruction: data.instruction,
      override_base_instructions: data.overrideBaseInstructions,
    },
  }
}
export async function deleteAgentFormAction(
  scope: AgentActionScope,
  agentName: string,
  createdAt: string,
  _: FormState,
  _formData: FormData
): Promise<FormState> {
  const result = await deleteAgent({
    ...serverCall(scope.workspaceId),
    path: { agentName },
    query: { created_at: createdAt },
  })
  if (result.error) {
    return { error: result.error }
  }

  await invalidateResource(scope.workspaceId, { agent_name: agentName })
  updateTag(`${agentWorkflowsTag(agentName)}:${scope.workspaceId}`)
  updateTag(workspaceWorkflowRunsTag(scope.workspaceId))
  updateTag(workspaceWorkflowsTag(scope.workspaceId))
  updateTag(workspaceDashboardsTag(scope.workspaceId))
  updateTag(workspaceAgentSecretsTag(scope.workspaceId, agentName))
  updateTag(agentsTag)
  updateTag(skillsTag)
  return { success: true }
}

export async function transferAgentOwnerFormAction(
  scope: AgentActionScope,
  agentName: string,
  _: AgentAccessFormState,
  formData: FormData
): Promise<AgentAccessFormState> {
  const parsed = transferAgentOwnerFormSchema.safeParse(Object.fromEntries(formData))
  if (!parsed.success) {
    return { error: parsed.error.issues[0]?.message ?? "Invalid owner" }
  }

  const result = await transferAgentOwner({
    body: { owner_user_id: parsed.data.owner_user_id },
    ...serverCall(scope.workspaceId),
    path: { agentName },
  })
  if (result.error) {
    return { error: result.error.message }
  }

  refreshAgentRoutes(scope, agentName)
  return { success: true }
}

export async function upsertAgentShareFormAction(
  scope: AgentActionScope,
  agentName: string,
  _: AgentAccessFormState,
  formData: FormData
): Promise<AgentAccessFormState> {
  const parsed = upsertAgentShareFormSchema.safeParse({
    ...Object.fromEntries(formData),
    capabilities: formData.getAll("capabilities"),
  })
  if (!parsed.success) {
    return { error: parsed.error.issues[0]?.message ?? "Invalid share" }
  }

  const result = await upsertAgentShare({
    body: {
      capabilities: parsed.data.capabilities,
      ...(parsed.data.target_kind === "user"
        ? { target_user_id: parsed.data.target_id }
        : { target_team_id: parsed.data.target_id }),
    },
    ...serverCall(scope.workspaceId),
    path: { agentName },
  })
  if (result.error) {
    return { error: result.error.message }
  }

  refreshAgentRoutes(scope, agentName)
  return { success: true }
}

export async function deleteAgentShareFormAction(
  scope: AgentActionScope,
  agentName: string,
  _: AgentAccessFormState,
  formData: FormData
): Promise<AgentAccessFormState> {
  const parsed = deleteAgentShareFormSchema.safeParse(Object.fromEntries(formData))
  if (!parsed.success) {
    return { error: parsed.error.issues[0]?.message ?? "Invalid share" }
  }

  const result = await deleteAgentShare({
    ...serverCall(scope.workspaceId),
    path: { agentName, shareId: parsed.data.share_id },
  })
  if (result.error) {
    return { error: result.error.message }
  }

  refreshAgentRoutes(scope, agentName)
  return { success: true }
}

function refreshAgentRoutes(scope: AgentActionScope, agentName: string) {
  updateTag(agentsTag)
  updateTag(`${agentsTag}:${scope.workspaceId}`)
  updateTag(`${agentsTag}:${scope.workspaceId}:${agentName}`)
  revalidatePath(`${scope.workspacePath}/agents`)
  revalidatePath(`${scope.workspacePath}/agents/${agentName}`)
}
