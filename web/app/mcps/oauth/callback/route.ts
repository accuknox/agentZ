import { revalidateTag } from "next/cache"
import { mcpsTag, secretsTag } from "@/data/cache"
import { serverCall } from "@/data/gateway"
import { forgetAuthorization, pendingAuthorization, type PendingAuthorization } from "@/data/oauth"
import {
  completeAuthorization,
  getAuthorization,
  type Authorization,
  type Error as GatewayError,
} from "@/lib/gateway/client"

// How often to look for a result whose response was lost. The code is never sent again.
const lookupDelays = [0, 1000, 3000]

type Result = { authorization?: Authorization; error?: GatewayError }

function resultResponse(input: {
  success: boolean
  flowId?: string
  message: string
  warning?: string
}) {
  const params = new URLSearchParams({
    status: input.success ? "success" : "error",
    message: input.message,
  })
  if (input.flowId) params.set("flowId", input.flowId)
  if (input.warning) params.set("warning", input.warning)
  return new Response(null, {
    status: 303,
    headers: {
      "cache-control": "no-store",
      location: `/mcps/oauth/result?${params}`,
      "referrer-policy": "no-referrer",
    },
  })
}

export async function GET(request: Request) {
  const query = new URL(request.url).searchParams
  const pending = await pendingAuthorization("state", query.get("state"))
  if (!pending) {
    return resultResponse({
      success: false,
      message: "This sign-in expired or belongs to another browser. Start again.",
    })
  }
  await forgetAuthorization(pending.id)
  const { error, authorization }: Result = await complete(pending, {
    state: pending.state,
    code: query.get("code") || undefined,
    issuer: query.get("iss") || undefined,
    error: query.has("error") ? "refused" : undefined,
  })
  if (authorization?.state !== "completed") {
    return resultResponse({
      success: false,
      flowId: pending.id,
      message: error?.message ?? authorization?.message ?? "The sign-in was not completed.",
    })
  }
  revalidateTag(mcpsTag, { expire: 0 })
  revalidateTag(secretsTag, { expire: 0 })
  return resultResponse({
    success: true,
    flowId: pending.id,
    message: authorization.message,
    warning: authorization.warning?.message,
  })
}

async function complete(
  { id, organizationId, workspaceId }: PendingAuthorization,
  body: { state: string; code?: string; issuer?: string; error?: string }
): Promise<Result> {
  const call = serverCall(workspaceId, organizationId)
  const answer = await completeAuthorization({ ...call, body })
  if (!undecided(answer)) return { authorization: answer.data, error: answer.error }
  for (const delay of lookupDelays) {
    await new Promise((resolve) => setTimeout(resolve, delay))
    const current = await getAuthorization({ ...call, path: { authorizationId: id } })
    if (!undecided(current) && current.data?.state !== "waiting") {
      return { authorization: current.data, error: current.error }
    }
  }
  return { error: answer.error }
}

// The sign-in may still finish after a server error or without any response.
function undecided({ error, response }: { error?: unknown; response?: Response }) {
  return Boolean(error) && (!response || response.status >= 500)
}
