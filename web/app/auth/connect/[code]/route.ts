import { defaultKeyHasher } from "@better-auth/api-key"
import { and, eq, gt } from "drizzle-orm"
import { revalidateTag } from "next/cache"
import { checkAPIKeyTargets, insertAPIKey } from "@/data/api-keys"
import { apiKeysTag } from "@/data/cache"
import { getDB, schema } from "@/db"

const headers = { "Cache-Control": "no-store" }

async function redeemPairing(code: string) {
  const db = getDB()
  const pairings = schema.openCodePairings
  const unexpired = and(
    eq(pairings.codeHash, await defaultKeyHasher(code)),
    gt(pairings.expiresAt, new Date())
  )
  const [pairing] = await db
    .select({
      organizationId: pairings.organizationId,
      workspaceId: pairings.workspaceId,
      userId: pairings.creatorUserId,
      userName: schema.users.name,
      agentName: pairings.agentName,
      name: pairings.keyName,
      expiresInDays: pairings.expiresInDays,
    })
    .from(pairings)
    .innerJoin(schema.users, eq(schema.users.id, pairings.creatorUserId))
    .where(unexpired)
  if (!pairing) return null

  const { workspaceId, agentName, name, expiresInDays, ...creator } = pairing
  const input = { type: "agent" as const, agentNames: [agentName], name, expiresInDays }
  const checked = await checkAPIKeyTargets(creator, workspaceId, input)
  if (checked.error) return null

  try {
    return await db.transaction(async (tx) => {
      const consumed = await tx
        .delete(pairings)
        .where(unexpired)
        .returning({ codeHash: pairings.codeHash })
      if (!consumed.length) return null
      const key = await insertAPIKey(tx, creator, workspaceId, input, checked.targets)
      return key.secret
    })
  } catch {
    return null
  }
}

export async function GET(request: Request, context: RouteContext<"/auth/connect/[code]">) {
  // Next also routes HEAD here, but previews and probes must not consume a single-use code.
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
