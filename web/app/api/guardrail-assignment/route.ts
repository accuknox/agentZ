import { getApplicationGuardrails } from "@/data/delegations"
import { getExternalAgentGuardrails } from "@/data/external-agents"
export async function GET(request: Request) {
  const query = new URL(request.url).searchParams
  const clientId = query.get("clientId")
  if (!clientId) return new Response(null, { status: 400 })
  const access = await guardrailAccess(query, clientId)
  if (!access || ("workspaceId" in access && access.workspaceId !== query.get("workspaceId")))
    return new Response(null, { status: 403 })
  return Response.json(
    { assignment: access.assignment, updatedAt: access.updatedAt },
    { headers: { "Cache-Control": "private, no-store" } }
  )
}

async function guardrailAccess(query: URLSearchParams, clientId: string) {
  const org = query.get("organizationId")
  if (org) return getApplicationGuardrails(org, clientId, query.get("installationId") ?? undefined)
  const slug = query.get("orgSlug")
  const workspace = query.get("workspaceSlug")
  if (!slug || !workspace) return undefined
  return getExternalAgentGuardrails(slug, workspace, clientId)
}
