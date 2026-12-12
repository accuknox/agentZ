"use server"

import "server-only"

import { revalidatePath } from "next/cache"
import { z } from "zod"
import { resolveWorkspace } from "@/data/workspaces"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import {
  getCopilotStudioIntegration,
  createCopilotStudioIntegration,
  updateCopilotStudioIntegration,
  type CopilotStudioIntegrationInput,
} from "@/lib/gateway/client"
import { zCopilotStudioIntegrationInput } from "@/lib/gateway/client/zod.gen"
import {
  createExternalAgent,
  changeExternalAgent,
  deleteCopilotStudio,
} from "@/data/external-agents"
import type { externalAgentInput } from "@/lib/validation/delegation"

export async function createExternalAgentAction(
  orgSlug: string,
  workspaceSlug: string,
  input: z.input<typeof externalAgentInput>
) {
  try {
    const result = await createExternalAgent(orgSlug, workspaceSlug, input)
    revalidatePath("/orgs", "layout")
    return result
  } catch (error) {
    return { error: error instanceof Error ? error.message : "The agent could not be created." }
  }
}

export async function changeExternalAgentAction(
  orgSlug: string,
  workspaceSlug: string,
  clientId: string,
  operation: "rename" | "disconnect" | "reconnect" | "delete",
  name?: string
) {
  try {
    await changeExternalAgent(orgSlug, workspaceSlug, clientId, operation, name)
    revalidatePath("/orgs", "layout")
    revalidatePath("/settings/applications")
    return { updated: true }
  } catch (error) {
    return { error: error instanceof Error ? error.message : "The agent could not be updated." }
  }
}

export async function deleteCopilotStudioAction(
  orgSlug: string,
  workspaceSlug: string,
  integrationId: string
) {
  try {
    await deleteCopilotStudio(orgSlug, workspaceSlug, integrationId)
    revalidatePath("/orgs", "layout")
    revalidatePath("/settings/applications")
    return { deleted: true }
  } catch (error) {
    return {
      error: error instanceof Error ? error.message : "The connection could not be deleted.",
    }
  }
}

export async function setCopilotStudioEnabledAction(
  orgSlug: string,
  workspaceSlug: string,
  integrationId: string,
  enabled: boolean
) {
  const id = z.uuid().parse(integrationId)
  const value = z.boolean().parse(enabled)
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind !== "ready") return { error: "Workspace unavailable." }
  const result = await getCopilotStudioIntegration({
    client: getGatewayServerClient(scope.workspace.id),
    headers: { "X-AgentZ-Workspace-ID": scope.workspace.id },
    path: { integrationId: id },
  })
  if (result.error) return { error: result.error.message }
  const integration = result.data
  return saveCopilotStudioAction(
    orgSlug,
    workspaceSlug,
    {
      name: integration.name,
      tenant_id: integration.tenant_id,
      application_id: integration.application_id,
      environment_id: integration.environment_id,
      enabled: value,
      failure_mode: integration.failure_mode,
      assignment: integration.assignment,
    },
    id
  )
}

export async function saveCopilotStudioAction(
  orgSlug: string,
  workspaceSlug: string,
  input: CopilotStudioIntegrationInput,
  id?: string
) {
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind !== "ready") return { error: "Workspace unavailable." }
  const parsed = zCopilotStudioIntegrationInput.safeParse(input)
  if (!parsed.success)
    return { error: parsed.error.issues[0]?.message ?? "Check the connection fields." }
  const options = {
    client: getGatewayServerClient(scope.workspace.id),
    headers: { "X-AgentZ-Workspace-ID": scope.workspace.id },
    body: parsed.data,
  }
  const result = id
    ? await updateCopilotStudioIntegration({ ...options, path: { integrationId: id } })
    : await createCopilotStudioIntegration(options)
  if (result.error) return { error: result.error.message }
  revalidatePath("/orgs", "layout")
  return { data: result.data }
}
