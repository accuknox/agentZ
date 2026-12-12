"use server"

import "server-only"

import { invalidateRoute } from "@/data/route-memory"
import type { Route } from "next"
import { revalidatePath, updateTag } from "next/cache"
import { z } from "zod"
import { teamFormSchema } from "@/lib/validation/organization"
import { agentsTag } from "@/data/cache"
import { getDestructiveImpact } from "@/data/operations"
import { deleteTeam, saveTeam, saveTeamRoles } from "@/data/teams"
import { type AssignmentFormState } from "@/features/members/actions"

export type TeamFormState = {
  error?: string
  href?: Route
  errors?: { name?: string[]; memberIds?: string[]; roleIds?: string[] }
}

export async function teamFormAction(
  orgSlug: string,
  teamId: string | undefined,
  _state: TeamFormState,
  formData: FormData
): Promise<TeamFormState> {
  const parsed = teamFormSchema.safeParse({
    name: formData.get("name"),
    memberIds: formData.getAll("member_ids"),
    roleIds: formData.getAll("role_ids"),
    updatedAt: formData.get("updated_at") || undefined,
  })
  if (!parsed.success) {
    const fields = z.flattenError(parsed.error).fieldErrors
    return {
      errors: {
        name: fields.name,
        memberIds: fields.memberIds,
        roleIds: fields.roleIds,
      },
    }
  }

  const result = await saveTeam(orgSlug, teamId, parsed.data)
  if ("error" in result) {
    if (result.error === "name-taken") {
      return { errors: { name: ["A Team with this name already exists."] } }
    }
    if (result.error === "stale") {
      return { error: "This Team changed while you were editing. Refresh and try again." }
    }
    if (result.error === "final-superadmin") {
      return { error: "At least one active effective Superadmin is required." }
    }
    if (result.error === "invalid") {
      return { error: "Choose active Members and current Roles, then try again." }
    }
    if (result.error === "assignment-required") {
      return {
        error: `${result.members.join(", ")} must keep at least one direct Role or Team.`,
      }
    }
    return { error: "You no longer have permission to save this Team." }
  }

  updateTag(`organization:${result.organizationId}:teams`)
  updateTag(`organization:${result.organizationId}:team:${result.teamId}`)
  updateTag(agentsTag)
  for (const memberId of result.affectedMemberIds) {
    updateTag(`organization:${result.organizationId}:member:${memberId}:access`)
  }
  revalidatePath(`/orgs/${orgSlug}/teams`)
  return { href: `/orgs/${orgSlug}/teams/${result.teamId}` as Route }
}

export async function saveTeamRolesAction(
  orgSlug: string,
  teamId: string,
  _state: AssignmentFormState,
  formData: FormData
): Promise<AssignmentFormState> {
  const parsed = z
    .object({ roleIds: z.array(z.string().min(1)).max(1_000), updatedAt: z.string() })
    .safeParse({ roleIds: formData.getAll("role_ids"), updatedAt: formData.get("updated_at") })
  if (!parsed.success) return { error: "The selected Roles are invalid." }

  const result = await saveTeamRoles(orgSlug, teamId, parsed.data)
  if ("error" in result) {
    if (result.error === "stale") {
      return { error: "This Team changed while you were editing. Refresh and try again." }
    }
    if (result.error === "final-superadmin") {
      return { error: "At least one active effective Superadmin is required." }
    }
    return { error: "The Team Role assignments could not be saved." }
  }

  updateTag(`organization:${result.organizationId}:roles`)
  updateTag(`organization:${result.organizationId}:teams`)
  updateTag(`organization:${result.organizationId}:team:${result.teamId}`)
  updateTag(agentsTag)
  for (const roleId of result.roleIds) {
    updateTag(`organization:${result.organizationId}:role:${roleId}`)
  }
  for (const memberId of result.memberIds) {
    updateTag(`organization:${result.organizationId}:member:${memberId}:access`)
  }
  revalidatePath(`/orgs/${orgSlug}/teams/${teamId}/roles`)
  revalidatePath(`/orgs/${orgSlug}/teams`)
  return { saved: true }
}

export async function deleteTeamAction(
  orgSlug: string,
  teamId: string,
  _state: { error?: string; fingerprint?: string },
  formData: FormData
) {
  const parsed = z
    .object({ confirmation: z.string(), fingerprint: z.string().length(64) })
    .safeParse({
      confirmation: formData.get("confirmation"),
      fingerprint: formData.get("fingerprint"),
    })
  if (!parsed.success) return { error: "Enter the Team name exactly as shown." }
  const result = await deleteTeam(
    orgSlug,
    teamId,
    parsed.data.confirmation,
    parsed.data.fingerprint
  )
  if ("error" in result) {
    if (result.error === "assignment-required") {
      return {
        error: `${result.members.join(", ")} must keep at least one direct Role or Team.`,
      }
    }
    if (result.error === "stale-preview") {
      const impact = await getDestructiveImpact(orgSlug, {
        operation: "team_delete",
        targetId: teamId,
        targetType: "team",
      })
      return {
        error: "The Team changed. Confirm the deletion again.",
        fingerprint: impact?.fingerprint,
      }
    }
    if (result.error === "final-superadmin") {
      return { error: "At least one active effective Superadmin is required." }
    }
    return { error: "The Team no longer meets the deletion requirements." }
  }

  await invalidateRoute(`/orgs/${orgSlug}/teams/${encodeURIComponent(teamId)}`)
  updateTag(`organization:${result.organizationId}:teams`)
  updateTag(agentsTag)
  for (const memberId of result.affectedMemberIds) {
    updateTag(`organization:${result.organizationId}:member:${memberId}:access`)
  }
  revalidatePath(`/orgs/${orgSlug}/teams`)
  return { href: `/orgs/${orgSlug}/teams` as Route }
}

export async function prepareTeamDeleteAction(orgSlug: string, teamId: string) {
  const impact = await getDestructiveImpact(orgSlug, {
    operation: "team_delete",
    targetId: teamId,
    targetType: "team",
  })
  if (!impact) return { error: "Team deletion is unavailable." }
  return {
    confirmation: impact.confirmation,
    fingerprint: impact.fingerprint,
    name: impact.targetLabel,
  }
}
