import { getApplicationGuardrails } from "@/data/delegations"
import { getExternalAgentGuardrails } from "@/data/external-agents"
export async function GET(request: Request) {
  const query = new URL(request.url).searchParams
  const clientId = query.get("clientId")
  const org = query.get("organizationId")
  const slug = query.get("orgSlug")
  const workspace = query.get("workspaceSlug")
  if (!clientId) return new Response(null, { status: 400 })
  const access = org
    ? await getApplicationGuardrails(org, clientId)
    : slug && workspace
      ? await getExternalAgentGuardrails(slug, workspace, clientId)
      : undefined
  if (!access || ("workspaceId" in access && access.workspaceId !== query.get("workspaceId")))
    return new Response(null, { status: 403 })
  return Response.json(
    { assignment: access.assignment, updatedAt: access.updatedAt },
    { headers: { "Cache-Control": "private, no-store" } }
  )
}
