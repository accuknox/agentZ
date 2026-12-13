"use server"

import "server-only"

import { invalidateRoute } from "@/data/route-memory"
import type { Route } from "next"
import { revalidatePath, updateTag } from "next/cache"
import { z } from "zod"
import { roleNameSchema } from "./schema"
import { organizationSessionTag, agentsTag } from "@/data/cache"
import {
  assignScopedRoleUsers,
  deleteScopedRole,
  previewScopedRole,
  saveScopedRole,
  type RoleLocation,
  type RoleImpact,
} from "@/data/roles"
import { schema } from "@/db"
import { type AssignmentFormState } from "@/features/members/actions"

const roleGrantSchema = z.object({
  workspaceId: z.string().min(1).nullable(),
  resource: z.enum(schema.permissionResource.enumValues),
  action: z.enum(schema.permissionAction.enumValues),
})
const roleFormSchema = z.object({
  name: roleNameSchema,
  grants: z.array(roleGrantSchema).max(1_000, "This Role has too many Permission Grants."),
  updatedAt: z.string().optional(),
})
export type RoleFormInput = z.infer<typeof roleFormSchema> & {
  intent: "save" | "preview"
  previewFingerprint: string
}

export type RoleFormState = {
  error?: string
  href?: Route
  errors?: { name?: string[] }
  preview?: {
    fingerprint: string
    input: string
    items: RoleImpact["items"]
    reduction: boolean
  }
}

export type DeleteRoleFormState = { error?: string; href?: Route; references?: string[] }

function roleRoot({ orgSlug, workspaceSlug }: RoleLocation) {
  return workspaceSlug === undefined
    ? `/orgs/${orgSlug}/roles`
    : `/orgs/${orgSlug}/workspaces/${workspaceSlug}/roles`
}
function refreshRoles(
  location: RoleLocation,
  result: { organizationId: string; workspaceId?: string },
  roleId?: string
) {
  const root =
    `organization:${result.organizationId}` +
    (result.workspaceId ? `:workspace:${result.workspaceId}` : "")
  updateTag(`organization:${result.organizationId}:teams`)
  updateTag(root + ":roles")
  if (roleId) updateTag(root + ":role:" + roleId)
  updateTag(organizationSessionTag)
  updateTag(agentsTag)
  revalidatePath(roleRoot(location))
}
export async function roleFormAction(
  location: RoleLocation,
  roleId: string | undefined,
  input: RoleFormInput
): Promise<RoleFormState> {
  const parsed = roleFormSchema.safeParse(input)
  if (!parsed.success) {
    const errors = z.flattenError(parsed.error).fieldErrors
    return { errors: { name: errors.name }, error: errors.grants?.[0] ?? errors.updatedAt?.[0] }
  }
  if (input.intent === "preview") {
    const previewInput = JSON.stringify(parsed.data)
    if (!roleId || !parsed.data.updatedAt) {
      return {
        preview: { fingerprint: "", input: previewInput, items: [], reduction: false },
      }
    }
    const preview = await previewScopedRole(
      location,
      roleId,
      parsed.data.name,
      parsed.data.grants,
      parsed.data.updatedAt
    )
    if ("error" in preview) {
      return {
        error:
          preview.error === "stale"
            ? "This Role changed while you were editing. Refresh before reviewing impact."
            : "The impact preview is unavailable. Refresh and try again.",
      }
    }
    return {
      preview: {
        fingerprint: preview.fingerprint,
        input: previewInput,
        items: preview.items,
        reduction: preview.reduction,
      },
    }
  }

  const previewFingerprint = z.string().safeParse(input.previewFingerprint)
  if (!previewFingerprint.success) {
    return { error: "Review the access impact before saving this Role." }
  }
  const result = await saveScopedRole(location, roleId, {
    name: parsed.data.name,
    grants: parsed.data.grants,
    updatedAt: parsed.data.updatedAt,
    previewFingerprint: previewFingerprint.data,
  })
  if ("error" in result) {
    if (result.error === "name-taken") {
      return { errors: { name: ["A Role with this name already exists."] } }
    }
    if (result.error === "preview-required") {
      return { error: "Review the access impact before saving this reduction." }
    }
    if (result.error === "stale") {
      return { error: "This Role changed while you were editing. Refresh and try again." }
    }
    if (result.error === "immutable") {
      return { error: "Built-in Roles are read-only." }
    }
    return { error: "You no longer have permission to save this Role." }
  }

  refreshRoles(location, result, result.roleId)
  return { href: `${roleRoot(location)}/${result.roleId}/permissions` as Route }
}

export async function assignRoleUsersAction(
  location: RoleLocation,
  roleId: string,
  _state: AssignmentFormState,
  formData: FormData
): Promise<AssignmentFormState> {
  const parsed = z.array(z.string().min(1)).max(1_000).safeParse(formData.getAll("member_ids"))
  if (!parsed.success) {
    return { error: "The selected Users are invalid." }
  }
  const result = await assignScopedRoleUsers(location, roleId, parsed.data)
  if ("error" in result) {
    return {
      error:
        result.error === "final-superadmin"
          ? "At least one active Superadmin is required."
          : result.error === "assignment-required"
            ? `${result.members.join(", ")} must keep at least one direct Role or Team.`
            : "The Role assignments could not be saved.",
    }
  }

  refreshRoles(location, result, roleId)
  return { saved: true }
}

export async function deleteRoleAction(
  location: RoleLocation,
  roleId: string,
  _state: DeleteRoleFormState,
  _formData: FormData
): Promise<DeleteRoleFormState> {
  const result = await deleteScopedRole(location, roleId)
  if ("error" in result) {
    return {
      error:
        result.error === "referenced"
          ? "Remove every Role reference before deleting it."
          : result.error === "immutable"
            ? "Built-in Roles cannot be deleted."
            : "The Role could not be deleted.",
      references: result.error === "referenced" ? result.references : undefined,
    }
  }

  await invalidateRoute(`${roleRoot(location)}/${encodeURIComponent(roleId)}`)
  refreshRoles(location, result)
  return { href: `${roleRoot(location)}` as Route }
}
