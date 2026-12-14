"use server"

import "server-only"

import { invalidateRoute } from "@/data/route-memory"
import type { Route } from "next"
import { refresh, revalidatePath, updateTag } from "next/cache"
import { redirect } from "next/navigation"
import { z } from "zod"
import { socialAdmissionFormSchema } from "@/lib/validation/organization"
import { organizationSessionTag, agentsTag, apiKeysTag } from "@/data/cache"
import { getDestructiveImpact } from "@/data/operations"
import {
  acceptInvitation,
  cancelInvitation,
  createInvitation,
  removeMembership,
  restoreMembership,
  saveMemberAssignments,
  saveSocialAdmission,
} from "@/data/members"
import { getEnv } from "@/lib/env"

const invitationAccessSchema = z.object({
  roleIds: z.array(z.string().min(1)),
  teamIds: z.array(z.string().min(1)),
})
const memberAssignmentSchema = invitationAccessSchema.extend({
  previousRoleIds: z.array(z.string().min(1)),
  previousTeamIds: z.array(z.string().min(1)),
})

export type AssignmentFormState = { error?: string; saved?: boolean }

export type InvitationFormState = { error?: string; link?: string }

export type SocialAdmissionFormState = { error?: string; saved?: boolean }

export async function createInvitationAction(
  orgSlug: string,
  _state: InvitationFormState,
  formData: FormData
): Promise<InvitationFormState> {
  const parsed = invitationAccessSchema.safeParse({
    roleIds: formData.getAll("role_ids"),
    teamIds: formData.getAll("team_ids"),
  })
  if (!parsed.success || parsed.data.roleIds.length + parsed.data.teamIds.length === 0) {
    return { error: "Select at least one initial Role or Team." }
  }

  const result = await createInvitation(orgSlug, parsed.data)
  if ("error" in result) {
    return { error: "Invitation could not be created." }
  }

  revalidatePath(`/orgs/${orgSlug}/users/status/invited`)
  return { link: `${getEnv().BETTER_AUTH_URL}/accept-invitation/${result.token}` }
}

function invalidateMembership({
  organizationId,
  userId,
}: {
  organizationId: string
  userId: string
}) {
  updateTag(`organization:${organizationId}:roles`)
  updateTag(`organization:${organizationId}:teams`)
  updateTag(`organization:${organizationId}:user:${userId}:roles`)
  updateTag(organizationSessionTag)
  updateTag(agentsTag)
}

export async function saveMemberAssignmentsAction(
  orgSlug: string,
  memberId: string,
  _state: AssignmentFormState,
  formData: FormData
): Promise<AssignmentFormState> {
  const parsed = memberAssignmentSchema.safeParse({
    previousRoleIds: formData.getAll("previous_role_ids"),
    previousTeamIds: formData.getAll("previous_team_ids"),
    roleIds: formData.getAll("role_ids"),
    teamIds: formData.getAll("team_ids"),
  })
  if (!parsed.success || parsed.data.roleIds.length + parsed.data.teamIds.length === 0) {
    return { error: "Select at least one direct Role or Team." }
  }

  const result = await saveMemberAssignments(orgSlug, memberId, parsed.data)
  if ("error" in result) {
    if (result.error === "assignment-required") {
      return { error: "Select at least one direct Role or Team." }
    }
    if (result.error === "final-superadmin") {
      return { error: "The final active Superadmin cannot be removed." }
    }
    if (result.error === "final-team-member") {
      return { error: `Add another active Member to ${result.teams.join(", ")} first.` }
    }
    if (result.error === "stale") {
      return { error: "Assignments changed while you were editing. Refresh and try again." }
    }
    return { error: "The Membership assignments could not be saved." }
  }

  invalidateMembership(result)
  for (const roleId of result.roleIds) {
    updateTag(`organization:${result.organizationId}:role:${roleId}`)
  }
  for (const teamId of result.teamIds) {
    updateTag(`organization:${result.organizationId}:team:${teamId}`)
  }
  revalidatePath(`/orgs/${orgSlug}/users/${memberId}`)
  revalidatePath(`/orgs/${orgSlug}/users/status/active`)
  revalidatePath(`/orgs/${orgSlug}/teams`)
  return { saved: true }
}

export async function cancelInvitationAction(orgSlug: string, invitationId: string) {
  const result = await cancelInvitation(orgSlug, invitationId)
  if ("error" in result) throw new Error("Invitation could not be cancelled.")
  revalidatePath(`/orgs/${orgSlug}/users/status/invited`)
}

export async function restoreMembershipAction(orgSlug: string, memberId: string) {
  const result = await restoreMembership(orgSlug, memberId)
  if ("error" in result) {
    throw new Error(
      result.error === "assignment-required"
        ? "Assign at least one direct Role or Team before restoring this Membership."
        : "Membership could not be restored."
    )
  }

  invalidateMembership(result)
  revalidatePath(`/orgs/${orgSlug}/users/status/active`)
  revalidatePath(`/orgs/${orgSlug}/users/status/disabled`)
  revalidatePath(`/orgs/${orgSlug}/users/${memberId}`)
}

export async function removeMembershipAction(
  orgSlug: string,
  memberId: string,
  operation: "membership_disable" | "membership_remove",
  _state: { error?: string; fingerprint?: string },
  formData: FormData
) {
  const parsed = z
    .object({ confirmation: z.string(), fingerprint: z.string().length(64) })
    .safeParse({
      confirmation: formData.get("confirmation"),
      fingerprint: formData.get("fingerprint"),
    })
  if (!parsed.success) return { error: "Enter the Member name exactly as shown." }

  const result = await removeMembership(
    orgSlug,
    memberId,
    operation,
    parsed.data.confirmation,
    parsed.data.fingerprint
  )
  if ("error" in result) {
    if (result.error === "stale-preview") {
      const impact = await getDestructiveImpact(orgSlug, {
        operation,
        targetId: memberId,
        targetType: "organization_membership",
      })
      return {
        error: "The Membership changed. Review and confirm this action again.",
        fingerprint: impact?.fingerprint,
        items: impact?.items,
      }
    }
    if (result.error === "final-superadmin") {
      return { error: "The final active Superadmin cannot be disabled or removed." }
    }
    if (result.error === "final-team-member") {
      return {
        error: `Add another active Member to ${result.teams.join(", ")} before removing this Membership.`,
      }
    }
    if (result.error === "self-removal") {
      return { error: "Administrators cannot remove their own Membership." }
    }
    return { error: "The Membership no longer satisfies this action." }
  }

  updateTag(apiKeysTag)
  if (operation === "membership_remove")
    await invalidateRoute(`/orgs/${orgSlug}/users/${encodeURIComponent(memberId)}`)
  invalidateMembership(result)
  revalidatePath(`/orgs/${orgSlug}/users/status/active`)
  revalidatePath(`/orgs/${orgSlug}/users/status/disabled`)
  revalidatePath(`/orgs/${orgSlug}/users/${memberId}`)
  return { href: `/orgs/${orgSlug}/users/status/active` as Route }
}

export async function socialAdmissionAction(
  orgSlug: string,
  _state: SocialAdmissionFormState,
  formData: FormData
): Promise<SocialAdmissionFormState> {
  const parsed = socialAdmissionFormSchema.safeParse({
    enabled: formData.get("enabled") === "on",
    githubEnabled: formData.get("github_enabled") === "on",
    githubOrganizations: formData.getAll("github_organization"),
    githubTeams: formData.getAll("github_team"),
    googleDomains: formData.getAll("google_domains"),
    googleEnabled: formData.get("google_enabled") === "on",
    roleIds: formData.getAll("role_ids"),
    teamIds: formData.getAll("team_ids"),
  })
  if (!parsed.success) {
    return { error: parsed.error.issues[0]?.message ?? "Social Admission is invalid." }
  }

  const result = await saveSocialAdmission(orgSlug, {
    enabled: parsed.data.enabled,
    githubEnabled: parsed.data.githubEnabled,
    githubRules: parsed.data.githubOrganizations.map((organization, index) => ({
      organization,
      team: parsed.data.githubTeams[index],
    })),
    googleDomains: parsed.data.googleDomains,
    googleEnabled: parsed.data.googleEnabled,
    roleIds: parsed.data.roleIds,
    teamIds: parsed.data.teamIds,
  })
  if ("error" in result) {
    switch (result.error) {
      case "default-access-required":
        return { error: "Select at least one default Role or Team." }
      case "provider-required":
        return { error: "Enable Google or GitHub." }
      case "google-rule-required":
        return { error: "Add at least one Google email domain." }
      case "github-rule-required":
        return { error: "Add at least one GitHub rule." }
      case "google-unavailable":
        return { error: "Google sign-in is not configured for this deployment." }
      case "github-unavailable":
        return { error: "GitHub sign-in is not configured for this deployment." }
      default:
        return { error: "Social Admission could not be saved." }
    }
  }

  revalidatePath(`/orgs/${orgSlug}/social-admission`)
  return { saved: true }
}

export async function acceptInvitationAction(token: string): Promise<never> {
  const result = await acceptInvitation(token)
  if ("error" in result) {
    redirect(`/accept-invitation/${token}?error=${result.error}` as Route)
  }

  updateTag(organizationSessionTag)
  refresh()
  redirect(`/orgs/${result.slug}` as Route)
}
