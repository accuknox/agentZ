"use server"

import "server-only"

import type { Route } from "next"
import { revalidatePath, updateTag } from "next/cache"
import { z } from "zod"
import { workspaceNameSchema } from "@/lib/validation/organization"
import { inferenceProvidersTag, mcpsTag, sandboxesTag, skillsTag } from "@/data/cache"
import { deleteWorkspace, getDestructiveImpact } from "@/data/operations"
import {
  getClusterInheritance,
  provisionWorkspace,
  replaceWorkspaceInheritedResourceSelection,
  resolveWorkspaceDestination,
  retryWorkspaceProvisioning,
  updateWorkspaceName,
} from "@/data/workspaces"
import {
  zClusterIdPath,
  zCreateWorkspaceRequest,
  zReplaceWorkspaceInheritedResourcesRequest,
} from "@/lib/gateway/client/zod.gen"
import type { InheritedResourceType } from "@/lib/gateway/client"

export async function deleteWorkspaceAction(
  orgSlug: string,
  workspaceId: string,
  _state: { error?: string; fingerprint?: string },
  formData: FormData
) {
  const parsed = z.object({ fingerprint: z.string().length(64) }).safeParse({
    fingerprint: formData.get("fingerprint"),
  })
  if (!parsed.success) return { error: "Confirm the deletion again." }
  const result = await deleteWorkspace(orgSlug, workspaceId, parsed.data.fingerprint)
  if ("error" in result) {
    if (result.error === "assignment-required") {
      return {
        error: `${result.members.join(", ")} must keep at least one direct Role or Team.`,
      }
    }
    if (result.error === "stale-preview") {
      const impact = await getDestructiveImpact(orgSlug, {
        operation: "workspace_delete",
        targetId: workspaceId,
        targetType: "workspace",
      })
      return {
        error: "The Workspace changed. Confirm the deletion again.",
        fingerprint: impact?.fingerprint,
        items: impact?.items,
      }
    }
    return { error: "The Workspace no longer meets the deletion requirements." }
  }
  revalidatePath(`/orgs/${orgSlug}/workspaces`)
  return { href: `/orgs/${orgSlug}/workspaces` as Route }
}

export async function prepareWorkspaceDeleteAction(orgSlug: string, workspaceId: string) {
  const impact = await getDestructiveImpact(orgSlug, {
    operation: "workspace_delete",
    targetId: workspaceId,
    targetType: "workspace",
  })
  if (!impact) return { error: "Workspace deletion is unavailable." }
  return {
    fingerprint: impact.fingerprint,
    items: impact.items,
    name: impact.targetLabel,
  }
}

export type CreateWorkspaceFormState = {
  error?: string
  href?: Route
  errors?: {
    admin_member_ids?: string[]
    name?: string[]
  }
}

type UpdateWorkspaceFormState = {
  error?: string
  saved?: boolean
}

export async function updateWorkspaceAction(
  orgSlug: string,
  workspaceId: string,
  _state: UpdateWorkspaceFormState,
  formData: FormData
): Promise<UpdateWorkspaceFormState> {
  const parsed = workspaceNameSchema.safeParse(formData.get("name"))
  if (!parsed.success) return { error: parsed.error.issues[0]?.message }

  const result = await updateWorkspaceName(orgSlug, workspaceId, parsed.data)
  if ("error" in result) {
    return {
      error:
        result.error === "not-found"
          ? "This Workspace no longer exists."
          : "You cannot edit this Workspace.",
    }
  }
  revalidatePath(`/orgs/${orgSlug}/workspaces`)
  revalidatePath(`/orgs/${orgSlug}/workspaces/manage`)
  return { saved: true }
}

export async function resolveWorkspaceDestinationAction(
  orgSlug: string,
  workspaceSlug: string
): Promise<Route> {
  return (await resolveWorkspaceDestination(orgSlug, workspaceSlug)) ?? "/settings/account"
}

export async function createWorkspaceAction(
  orgSlug: string,
  _state: CreateWorkspaceFormState,
  formData: FormData
): Promise<CreateWorkspaceFormState> {
  const parsed = zCreateWorkspaceRequest.safeParse({
    admin_member_ids: formData.getAll("admin_member_ids"),
    name: formData.get("name"),
    type: formData.get("type"),
    installation_id: formData.get("installation_id") ?? undefined,
    selected_organization_resources: {
      skills: formData.getAll("inherited_skills"),
      sandboxes: formData.getAll("inherited_sandboxes"),
      mcp_connections: formData.getAll("inherited_mcp_connections"),
      inference_providers: formData.getAll("inherited_inference_providers"),
      guardrail_connections: formData.getAll("inherited_guardrail_connections"),
      guardrail_policies: formData.getAll("inherited_guardrail_policies"),
    },
  })
  if (!parsed.success) {
    const fields = z.flattenError(parsed.error).fieldErrors
    if (fields.installation_id) return { error: "Choose a valid workspace placement." }
    return {
      errors: {
        admin_member_ids: fields.admin_member_ids,
        name: fields.name,
      },
    }
  }

  const key = z.uuid().safeParse(formData.get("idempotency_key"))
  if (!key.success) return { error: "Invalid workspace creation attempt." }
  const result = await provisionWorkspace(orgSlug, parsed.data, key.data)
  if (!result) {
    return { error: "You no longer have permission to create a Workspace." }
  }
  if (result.error) {
    return { error: result.error.message }
  }

  revalidatePath(`/orgs/${orgSlug}`)
  return { href: `/orgs/${orgSlug}/workspaces/${result.data.slug}` as Route }
}

export type WorkspaceInheritanceFormState = { error?: string; saved?: boolean }

export async function replaceWorkspaceInheritanceAction(
  orgSlug: string,
  workspaceSlug: string,
  resourceType: InheritedResourceType,
  _state: WorkspaceInheritanceFormState,
  formData: FormData
): Promise<WorkspaceInheritanceFormState> {
  const parsed = zReplaceWorkspaceInheritedResourcesRequest.safeParse({
    names: formData.getAll("names"),
  })
  if (!parsed.success) {
    return { error: "The resource selection is invalid. Refresh and try again." }
  }
  const result = await replaceWorkspaceInheritedResourceSelection(
    orgSlug,
    workspaceSlug,
    resourceType,
    parsed.data.names
  )
  if (!result) {
    return { error: "You no longer have permission to manage inherited resources." }
  }
  const page = `/orgs/${orgSlug}/workspaces/manage/${workspaceSlug}/inherited`
  if (result.error) {
    // The gateway keeps an unconfirmed change, so show it as pending.
    if (result.error.code === "inheritance_pending") revalidatePath(page)
    return { error: result.error.message }
  }
  const resourceTag: Record<InheritedResourceType, string | undefined> = {
    guardrail_connection: undefined,
    guardrail_policy: undefined,
    inference_provider: inferenceProvidersTag,
    mcp_connection: mcpsTag,
    sandbox: sandboxesTag,
    skill: skillsTag,
  }
  const tag = resourceTag[resourceType]
  if (tag) updateTag(tag)
  revalidatePath(page)
  return { saved: true }
}

export async function retryWorkspaceAction(orgSlug: string, workspaceId: string): Promise<void> {
  const result = await retryWorkspaceProvisioning(orgSlug, workspaceId)
  if (!result) {
    throw new Error("You no longer have permission to retry this Workspace.")
  }
  if (result.error) {
    throw new Error(result.error.message)
  }

  revalidatePath(`/orgs/${orgSlug}`)
}

export async function clusterInheritanceAction(orgSlug: string, clusterId: string) {
  const parsed = zClusterIdPath.safeParse(clusterId)
  if (!parsed.success) return { kind: "error" as const, error: "Choose a registered cluster." }
  return getClusterInheritance(orgSlug, parsed.data)
}
