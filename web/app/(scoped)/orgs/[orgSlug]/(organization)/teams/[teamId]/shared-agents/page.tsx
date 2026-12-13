import { getTeamIdentity } from "@/data/teams"
import { Suspense } from "react"
import { RememberRoute } from "@/data/route-memory"
import { AdministrationState } from "@/components/administration"

export const metadata = { title: "Shared agents" }

export default function SharedAgentsPage({
  params,
}: PageProps<"/orgs/[orgSlug]/teams/[teamId]/shared-agents">) {
  return (
    <>
      <Suspense fallback={null}>
        <RememberTeam params={params} />
      </Suspense>
      <AdministrationState description="" kind="empty" title="No shared Agents" />
    </>
  )
}

async function RememberTeam({
  params,
}: Pick<PageProps<"/orgs/[orgSlug]/teams/[teamId]/shared-agents">, "params">) {
  const { orgSlug, teamId } = await params
  if (!(await getTeamIdentity(orgSlug, teamId))) return null
  return <RememberRoute />
}
