import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { getTeamDetail } from "@/data/teams"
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
  const team = await getTeamDetail(orgSlug, teamId)
  if (!team) return missingRoute()

  return (
    <>
      <RememberRoute />
      <ActivityTable events={team.activity} label={`${team.name} activity`} />
    </>
  )
}
