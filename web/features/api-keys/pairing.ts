"use server"

import "server-only"

import { randomBytes } from "node:crypto"
import { defaultKeyHasher } from "@better-auth/api-key"
import { and, eq, lte } from "drizzle-orm"
import { redirect } from "next/navigation"
import { z } from "zod"
import { checkAPIKeyTargets } from "@/data/api-keys"
import { getDB, schema } from "@/db"
import { getAuthSession } from "@/lib/auth"
import { getEnv } from "@/lib/env"
import { dayjs } from "@/lib/format"
import { currentGatewayAuthContext } from "@/lib/gateway/auth"
import { signInURL } from "@/lib/sign-in-redirect"
import { createAPIKeyFormSchema } from "@/lib/validation/api-key"

const pairingSchema = z.object({
  agentName: createAPIKeyFormSchema.shape.agentNames.element,
  name: createAPIKeyFormSchema.shape.name,
  expiresInDays: createAPIKeyFormSchema.shape.expiresInDays,
})

export async function createOpenCodePairingAction(
  { workspaceId }: { workspaceId: string },
  input: z.infer<typeof pairingSchema>
) {
  if (!(await getAuthSession())) redirect(signInURL({ error: "session_expired" }))

  const baseURL = getEnv().OPENCODE_BASE_URL
  if (!baseURL) {
    return {
      error: { code: "PAIRING_UNAVAILABLE", message: "OPENCODE_BASE_URL is not configured." },
    }
  }

  const parsed = pairingSchema.safeParse(input)
  if (!parsed.success) {
    return {
      error: {
        code: "INVALID_FORM",
        message: parsed.error.issues[0]?.message ?? "Invalid pairing.",
      },
    }
  }
  const { agentName, name, expiresInDays } = parsed.data
  const creator = await currentGatewayAuthContext()
  const checked = await checkAPIKeyTargets(creator, workspaceId, {
    type: "agent",
    agentNames: [agentName],
  })
  if (checked.error) return { error: checked.error }

  const db = getDB()
  const pairings = schema.openCodePairings
  await db
    .delete(pairings)
    .where(
      and(
        eq(pairings.creatorUserId, creator.userId),
        eq(pairings.organizationId, creator.organizationId),
        lte(pairings.expiresAt, new Date())
      )
    )

  const code = randomBytes(16).toString("base64url")
  await db.insert(pairings).values({
    codeHash: await defaultKeyHasher(code),
    creatorUserId: creator.userId,
    organizationId: creator.organizationId,
    workspaceId,
    agentName,
    keyName: name,
    expiresInDays,
    expiresAt: dayjs().add(5, "minute").toDate(),
  })

  const url = new URL(baseURL).origin
  const query = new URLSearchParams({ code, url, name: agentName })
  return { code, url: `opencode://pair?${query}` }
}
