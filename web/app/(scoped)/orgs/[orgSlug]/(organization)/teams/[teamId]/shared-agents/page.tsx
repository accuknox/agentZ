import { getTeamIdentity } from "@/data/teams"
import { Suspense } from "react"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { AdministrationState } from "@/components/administration"

export const metadata = { title: "Shared agents" }

export default function SharedAgentsPage({
  params,
}: PageProps<"/orgs/[orgSlug]/teams/[teamId]/shared-agents">) {
  return (
    <Suspense fallback={null}>
      <SharedAgents params={params} />
    </Suspense>
  )
}

async function SharedAgents({
  params,
}: Pick<PageProps<"/orgs/[orgSlug]/teams/[teamId]/shared-agents">, "params">) {
  const { orgSlug, teamId } = await params
  const team = await getTeamIdentity(orgSlug, teamId)
  if (team === undefined) return <AdministrationState kind="forbidden" />
  if (!team) return missingRoute()
  return (
    <>
      <RememberRoute />
      <AdministrationState description="" kind="empty" title="No shared Agents" />
    </>
  )
}
