import { defaultKeyHasher } from "@better-auth/api-key"
import { and, eq, gt } from "drizzle-orm"
import { revalidateTag } from "next/cache"
import { createAPIKey } from "@/data/api-keys"
import { apiKeysTag } from "@/data/cache"
import { getDB, schema } from "@/db"

const headers = { "Cache-Control": "no-store" }

async function redeemPairing(code: string) {
  const db = getDB()
  const pairings = schema.openCodePairings
  const [pairing] = await db
    .delete(pairings)
    .where(
      and(eq(pairings.codeHash, await defaultKeyHasher(code)), gt(pairings.expiresAt, new Date()))
    )
    .returning()
  if (!pairing) return null

  const [creator] = await db
    .select({ userName: schema.users.name })
    .from(schema.users)
    .where(eq(schema.users.id, pairing.creatorUserId))
  if (!creator) return null

  const result = await createAPIKey(
    {
      organizationId: pairing.organizationId,
      userId: pairing.creatorUserId,
      userName: creator.userName,
    },
    pairing.workspaceId,
    {
      type: "agent",
      agentNames: [pairing.agentName],
      name: pairing.keyName,
      expiresInDays: pairing.expiresInDays,
    }
  )
  return result.error ? null : result.key.secret
}

export async function GET(request: Request, context: RouteContext<"/auth/connect/[code]">) {
  // Next also routes HEAD here; previews and probes must not consume a single-use code.
  if (
    request.method !== "GET" ||
    !request.headers.get("accept")?.toLowerCase().includes("application/json")
  ) {
    return new Response(null, { status: 404, headers })
  }

  const { code } = await context.params
  try {
    const token = await redeemPairing(code)
    if (!token) return new Response(null, { status: 404, headers })

    revalidateTag(apiKeysTag, { expire: 0 })
    return Response.json({ token }, { headers })
  } catch {
    return new Response(null, { status: 500, headers })
  }
}
