import { revalidateTag } from "next/cache"
import { mcpsTag, secretsTag } from "@/data/cache"
import { serverCall } from "@/data/gateway"
import { forgetAuthorization, pendingAuthorization } from "@/data/oauth"
import { cancelAuthorization } from "@/lib/gateway/client"
import type { OAuthCancelResult } from "@/lib/mcp-oauth-shared"

/** Cancels a sign-in and says how it ended. A 409 means it may still finish, so ask again. */
export async function POST(request: Request) {
  const pending = await pendingAuthorization("id", new URL(request.url).searchParams.get("flowId"))
  if (!pending) {
    return result({
      state: "failed",
      message: "This sign-in already ended. Check whether it finished before you start again.",
    })
  }
  const { data, error, response } = await cancelAuthorization({
    ...serverCall(pending.workspaceId, pending.organizationId),
    path: { authorizationId: pending.id },
  })
  const refused =
    error?.code === "oauth_failed" || response?.status === 403 || response?.status === 404
  if (error && !refused) {
    return new Response(null, { status: 409, headers: { "cache-control": "no-store" } })
  }
  await forgetAuthorization(pending.id)
  if (data?.state !== "completed") {
    return result({ state: "failed", message: (error ?? data).message })
  }
  revalidateTag(mcpsTag, { expire: 0 })
  revalidateTag(secretsTag, { expire: 0 })
  return result({ state: "completed", message: data.message, warning: data.warning?.message })
}

function result(body: OAuthCancelResult) {
  return Response.json(body, { headers: { "cache-control": "no-store" } })
}
