"use server"

import "server-only"

import { randomUUID } from "node:crypto"
import { and, eq } from "drizzle-orm"
import { updateTag } from "next/cache"
import { redirect } from "next/navigation"
import * as z from "zod"
import { createAPIKeyFormSchema, type CreateAPIKeyFormValues } from "@/lib/validation/api-key"
import { apiKeysTag } from "@/data/cache"
import { isActiveSuperadmin } from "@/data/organizations"
import type { CreateAPIKeyFormState, FormState } from "@/data/types"
import { getDB, schema } from "@/db"
import { getAuthSession } from "@/lib/auth"
import { currentGatewayAuthContext } from "@/lib/gateway/auth"
import { createAPIKey, setAPIKeyTargets } from "@/data/api-keys"
import { dayjs } from "@/lib/format"
import { signInURL } from "@/lib/sign-in-redirect"

const revokeAPIKeyFormSchema = z.object({
  keyID: z.string({ error: "API key ID is required" }).min(1, "API key ID is required"),
})

const apiKeyTargetsSchema = z
  .array(
    z.object({
      agentName: z.string().trim().min(1, "Agent name is required"),
      workflowName: z.string().trim(),
    })
  )
  .max(500, "Select at most 500 targets.")

const setAPIKeyTargetsSchema = z.object({
  keyID: revokeAPIKeyFormSchema.shape.keyID,
  previous: apiKeyTargetsSchema,
  targets: apiKeyTargetsSchema,
})

type APIKeyActionScope = {
  workspaceId: string
}

export async function createAPIKeyFormAction(
  scope: APIKeyActionScope,
  input: CreateAPIKeyFormValues
): Promise<CreateAPIKeyFormState> {
  if (!(await getAuthSession())) redirect(signInURL({ error: "session_expired" }))

  const parsed = createAPIKeyFormSchema.safeParse(input)
  if (!parsed.success) {
    return {
      error: {
        code: "INVALID_FORM",
        message: parsed.error.issues[0]?.message ?? "Invalid API key configuration",
      },
    }
  }

  const result = await createAPIKey(
    await currentGatewayAuthContext(),
    scope.workspaceId,
    parsed.data
  )
  if (result.error) return { error: result.error }
  updateTag(apiKeysTag)
  return result
}

/** setAPIKeyTargetsAction replaces the Agents or workflows the viewer's own key reaches. */
export async function setAPIKeyTargetsAction(
  scope: APIKeyActionScope,
  input: z.input<typeof setAPIKeyTargetsSchema>
): Promise<FormState> {
  if (!(await getAuthSession())) redirect(signInURL({ error: "session_expired" }))

  const parsed = setAPIKeyTargetsSchema.safeParse(input)
  if (!parsed.success) {
    return {
      error: {
        code: "INVALID_FORM",
        message: parsed.error.issues[0]?.message ?? "Invalid API key targets.",
      },
    }
  }

  const result = await setAPIKeyTargets(
    await currentGatewayAuthContext(),
    scope.workspaceId,
    parsed.data.keyID,
    parsed.data
  )
  if (result.error) return { error: result.error }
  updateTag(apiKeysTag)
  return { success: true }
}

/** revokeAPIKeyFormAction ends a key for its owner or a superadmin of its organization. */
export async function revokeAPIKeyFormAction(_: FormState, formData: FormData): Promise<FormState> {
  const parsed = revokeAPIKeyFormSchema.safeParse(Object.fromEntries(formData))
  if (!parsed.success) {
    return { error: { code: "INVALID_FORM", message: "Invalid API key." } }
  }

  if (!(await getAuthSession())) redirect(signInURL({ error: "session_expired" }))

  const authContext = await currentGatewayAuthContext()
  const result = await getDB().transaction(async (tx) => {
    const [key] = await tx
      .select({
        workspaceId: schema.apiKeyScopes.workspaceId,
        name: schema.apikeys.name,
        creatorUserId: schema.apiKeyScopes.creatorUserId,
        revokedAt: schema.apiKeyScopes.revokedAt,
      })
      .from(schema.apiKeyScopes)
      .innerJoin(schema.apikeys, eq(schema.apikeys.id, schema.apiKeyScopes.apiKeyId))
      .where(
        and(
          eq(schema.apiKeyScopes.apiKeyId, parsed.data.keyID),
          eq(schema.apiKeyScopes.organizationId, authContext.organizationId)
        )
      )
      .for("update")
      .limit(1)
    const owned = key?.creatorUserId === authContext.userId
    if (
      !key ||
      (!owned && !(await isActiveSuperadmin(tx, authContext.organizationId, authContext.userId)))
    ) {
      return "not-found" as const
    }
    if (key.revokedAt) {
      return "revoked" as const
    }

    const now = dayjs().toDate()
    await tx
      .update(schema.apiKeyScopes)
      .set({
        revokedAt: now,
        revokedReason: owned ? "Revoked by its owner." : "Revoked by an administrator.",
      })
      .where(eq(schema.apiKeyScopes.apiKeyId, parsed.data.keyID))
    await tx
      .update(schema.apikeys)
      .set({ enabled: false, updatedAt: now })
      .where(eq(schema.apikeys.id, parsed.data.keyID))
    await tx.insert(schema.eventTrailEvents).values({
      actorId: authContext.userId,
      actorType: "user",
      action: "api_key.revoke",
      before: [
        { field: "name", value: key.name ?? "API key" },
        { field: "state", value: "active" },
      ],
      after: [
        { field: "name", value: key.name ?? "API key" },
        { field: "state", value: "revoked" },
      ],
      category: "api_key",
      id: `event-trail-${randomUUID()}`,
      organizationId: authContext.organizationId,
      result: "succeeded",
      targetId: parsed.data.keyID,
      targetType: "api_key",
      workspaceId: key.workspaceId,
    })
    return "revoked" as const
  })

  if (result === "not-found") {
    return { error: { code: "INVALID_FORM", message: "Invalid API key." } }
  }
  updateTag(apiKeysTag)
  return { success: true }
}
