"use server"

import "server-only"

import { randomUUID } from "node:crypto"
import { eq } from "drizzle-orm"
import type { Route } from "next"
import { organizationSessionTag } from "@/data/cache"
import { refresh, updateTag } from "next/cache"
import { redirect } from "next/navigation"
import { deleteOrganization, getOrganizationDeleteImpact } from "@/data/retirement"
import { z } from "zod"
import { organizationNameInputSchema } from "@/lib/validation/organization"
import {
  getOrganizationSession,
  resolveOrganizationDestination,
  rootOrganizationPath,
} from "@/data/organizations"
import { getDB, schema } from "@/db"
import { ensureOrganization, getAuth, getAuthSession } from "@/lib/auth"
import {
  createOrganizationLogoUpload,
  deleteOrganizationLogo,
  deleteOrganizationLogoUpload,
  OrganizationAssetsError,
  publishOrganizationLogo,
} from "@/lib/organization-assets"

const organizationLogoSchema = z.discriminatedUnion("kind", [
  z.object({ kind: z.literal("remove") }),
  z.object({
    kind: z.literal("replace"),
    sha256: z.string().regex(/^[a-f0-9]{64}$/),
  }),
])
const organizationLogoUploadSchema = z.object({
  byteLength: z
    .number()
    .int()
    .min(1)
    .max(2 * 1024 * 1024),
  organizationId: z.string().min(1),
  sha256: z.string().regex(/^[a-f0-9]{64}$/),
})

export type OrganizationNameFormState = {
  name: string
  saved?: boolean
  errors?: {
    form?: string
    name?: string[]
  }
}

export async function resolveOrganizationDestinationAction(organizationId: string): Promise<Route> {
  return (await resolveOrganizationDestination(organizationId)) ?? "/settings/account"
}

export async function createOrganizationAction(): Promise<{ error?: string }> {
  const authSession = await getAuthSession()
  if (!authSession) redirect("/signin")
  const { user } = authSession.session

  try {
    await ensureOrganization(user)
  } catch (error) {
    console.error("Organization creation failed", { actorId: user.id, error })
    return { error: "The Organization could not be created. Try again." }
  }

  updateTag(organizationSessionTag)
  redirect(await rootOrganizationPath())
}

async function getEditableOrganization(organizationId: string) {
  const organizationSession = await getOrganizationSession()
  const organization = organizationSession?.organizations.find(
    (candidate) => candidate.id === organizationId
  )
  if (!organizationSession || !organization?.superadmin) {
    return
  }

  try {
    const permission = await getAuth().api.hasPermission({
      body: {
        organizationId: organization.id,
        permissions: { organization: ["update"] },
      },
      headers: organizationSession.requestHeaders,
    })
    if (!permission.success) {
      return
    }
    return { organization, organizationSession }
  } catch {
    return
  }
}

export async function createOrganizationLogoUploadAction(
  input: z.infer<typeof organizationLogoUploadSchema>
): Promise<{ error: string } | { headers: Record<string, string>; uploadUrl: string }> {
  const parsed = organizationLogoUploadSchema.safeParse(input)
  if (!parsed.success) {
    return { error: "The prepared image is invalid or too large." }
  }

  const editable = await getEditableOrganization(parsed.data.organizationId)
  if (!editable) {
    return { error: "You can no longer edit this Organization." }
  }
  const { organization, organizationSession } = editable

  try {
    return await createOrganizationLogoUpload(
      organization.id,
      organizationSession.session.user.id,
      parsed.data.byteLength,
      parsed.data.sha256
    )
  } catch {
    return { error: "The image upload could not be prepared. Try again." }
  }
}

export async function updateOrganizationLogoAction(
  organizationId: string,
  input: z.infer<typeof organizationLogoSchema>
): Promise<{ error: string } | { logo: string | null }> {
  const parsed = organizationLogoSchema.safeParse(input)
  if (!parsed.success) {
    return { error: "The profile image is invalid." }
  }

  const editable = await getEditableOrganization(organizationId)
  if (!editable) {
    return { error: "You can no longer edit this Organization." }
  }
  const { organization, organizationSession } = editable

  let logo: string | null = null
  if (parsed.data.kind === "replace") {
    try {
      logo = await publishOrganizationLogo(
        organization.id,
        organizationSession.session.user.id,
        parsed.data.sha256
      )
    } catch (error) {
      const message =
        error instanceof OrganizationAssetsError && error.code === "public-access-unavailable"
          ? "The image was uploaded, but it is not publicly accessible. Check the public asset configuration."
          : "The uploaded image could not be verified. Choose it again and retry."
      return { error: message }
    } finally {
      try {
        await deleteOrganizationLogoUpload(organization.id, organizationSession.session.user.id)
      } catch {
        console.error("Organization profile staging cleanup failed", {
          actorId: organizationSession.session.user.id,
          organizationId: organization.id,
        })
      }
    }
  }

  if (logo === organization.logo) {
    return { logo }
  }

  try {
    await getAuth().api.updateOrganization({
      body: { data: { logo }, organizationId: organization.id },
      headers: organizationSession.requestHeaders,
    })
  } catch {
    if (logo) {
      try {
        await deleteOrganizationLogo(logo)
      } catch {
        console.error("Unreferenced Organization profile image cleanup failed", {
          actorId: organizationSession.session.user.id,
          organizationId: organization.id,
        })
      }
    }
    return { error: "The Organization profile image could not be saved. Try again." }
  }

  try {
    await getDB()
      .insert(schema.eventTrailEvents)
      .values({
        id: `event-trail-${randomUUID()}`,
        organizationId: organization.id,
        actorType: "user",
        actorId: organizationSession.session.user.id,
        targetType: "organization",
        targetId: organization.id,
        category: "organization",
        action: "organization.logo.update",
        result: "succeeded",
      })
  } catch {
    console.error("Organization profile audit write failed", {
      action: "organization.logo.update",
      actorId: organizationSession.session.user.id,
      organizationId: organization.id,
    })
  }

  if (organization.logo) {
    try {
      const [current] = await getDB()
        .select({ logo: schema.organizations.logo })
        .from(schema.organizations)
        .where(eq(schema.organizations.id, organization.id))
      if (current?.logo === logo) {
        await deleteOrganizationLogo(organization.logo)
      }
    } catch {
      console.error("Previous Organization profile image cleanup failed", {
        actorId: organizationSession.session.user.id,
        organizationId: organization.id,
      })
    }
  }

  updateTag(organizationSessionTag)
  refresh()
  return { logo }
}

export async function updateOrganizationNameAction(
  organizationId: string,
  state: OrganizationNameFormState,
  input: z.infer<typeof organizationNameInputSchema>
): Promise<OrganizationNameFormState> {
  const parsed = organizationNameInputSchema.safeParse(input)
  if (!parsed.success) {
    const nameErrors = parsed.error.flatten().fieldErrors.name
    return {
      name: state.name,
      errors: { name: nameErrors },
    }
  }

  const editable = await getEditableOrganization(organizationId)
  if (!editable) {
    return {
      name: parsed.data.name,
      errors: { form: "You can no longer edit this Organization." },
    }
  }
  const { organization, organizationSession } = editable
  if (parsed.data.name === organization.name) {
    return { name: organization.name, saved: true }
  }

  try {
    await getAuth().api.updateOrganization({
      body: {
        organizationId: organization.id,
        data: { name: parsed.data.name },
      },
      headers: organizationSession.requestHeaders,
    })
  } catch {
    return {
      name: parsed.data.name,
      errors: { form: "The Organization name could not be saved. Try again." },
    }
  }

  try {
    await getDB()
      .insert(schema.eventTrailEvents)
      .values({
        id: `event-trail-${randomUUID()}`,
        organizationId: organization.id,
        actorType: "user",
        actorId: organizationSession.session.user.id,
        targetType: "organization",
        targetId: organization.id,
        category: "organization",
        action: "organization.rename",
        result: "succeeded",
        before: [{ field: "name", value: organization.name }],
        after: [{ field: "name", value: parsed.data.name }],
      })
  } catch {
    console.error("Organization profile audit write failed", {
      action: "organization.rename",
      actorId: organizationSession.session.user.id,
      organizationId: organization.id,
    })
  }

  updateTag(organizationSessionTag)
  refresh()
  return { name: parsed.data.name, saved: true }
}

export async function prepareOrganizationDeleteAction(orgSlug: string) {
  return getOrganizationDeleteImpact(orgSlug)
}

export async function deleteOrganizationAction(orgSlug: string, formData: FormData) {
  const fingerprint = z.string().length(64).safeParse(formData.get("fingerprint"))
  if (!fingerprint.success) return { error: "Confirm the deletion again." }
  const result = await deleteOrganization(orgSlug, fingerprint.data)
  if ("error" in result) {
    if (result.error === "stale-preview")
      return {
        ...result.impact,
        error: "The organization changed. Review the updated list and confirm again.",
      }
    refresh()
    return { error: "You can no longer delete this organization." }
  }
  updateTag(organizationSessionTag)
  refresh()
  return { href: `/orgs/${orgSlug}/general` as Route }
}
