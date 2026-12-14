import { listExternalAgents } from "@/data/external-agents"
import { z } from "zod"
const clientIds = z.array(z.string().min(1).max(512)).max(10)
export async function GET(request: Request) {
  const query = new URL(request.url).searchParams
  const org = query.get("org")
  const workspace = query.get("workspace")
  const ids = clientIds.safeParse(query.getAll("clientId"))
  if (!org || !workspace || !ids.success) return new Response(null, { status: 400 })
  const data = await listExternalAgents(org, workspace, ids.data.length ? ids.data : undefined)
  if (!data) return new Response(null, { status: 403 })
  return Response.json(
    { agents: data.agents, integrations: data.integrations },
    { headers: { "Cache-Control": "private, no-store" } }
  )
}
