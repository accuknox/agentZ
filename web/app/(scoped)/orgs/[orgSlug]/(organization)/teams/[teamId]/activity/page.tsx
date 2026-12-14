import { AdministrationState } from "@/components/administration"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { getTeamIdentity, getTeamActivity } from "@/data/teams"
import { ActivityTable } from "@/features/event-trail/event-trail-event"

export const metadata = { title: "Activity" }

type Props = PageProps<"/orgs/[orgSlug]/teams/[teamId]/activity">

export default function TeamActivityPage(props: Props) {
  return (
    <Suspense fallback={<ActivityTable label="Loading activity" />}>
      <TeamActivity {...props} />
    </Suspense>
  )
}

async function TeamActivity({ params }: Props) {
  const { orgSlug, teamId } = await params
  const [team, activity] = await Promise.all([
    getTeamIdentity(orgSlug, teamId),
    getTeamActivity(orgSlug, teamId),
  ])
  if (team === undefined) return <AdministrationState kind="forbidden" />
  if (!team || !activity) return missingRoute()

  return (
    <>
      <RememberRoute />
      <ActivityTable events={activity} label={`${team.name} activity`} />
    </>
  )
}
