import { AdministrationState } from "@/components/administration"
import { Skeleton } from "@/components/ui/skeleton"
import { TeamFormSkeleton } from "@/features/teams/team-form-skeleton"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { getDestructiveImpact } from "@/data/operations"
import { getTeamEditorData } from "@/data/teams"
import { TeamDelete } from "@/features/teams/team-delete"
import { TeamForm } from "@/features/teams/team-form"

export const metadata = { title: "Summary" }

type Props = PageProps<"/orgs/[orgSlug]/teams/[teamId]">

export default function TeamSummaryPage(props: Props) {
  return (
    <Suspense
      fallback={
        <div className="flex flex-col gap-6">
          <TeamFormSkeleton />
          <div className="flex max-w-3xl items-center justify-between gap-3 px-4 pb-6 md:px-6">
            <Skeleton className="h-5 w-26" />
            <Skeleton className="h-8 w-30" />
          </div>
        </div>
      }
    >
      <TeamSummary {...props} />
    </Suspense>
  )
}

async function TeamSummary({ params }: Props) {
  const { orgSlug, teamId } = await params
  const impactPromise = getDestructiveImpact(orgSlug, {
    operation: "team_delete",
    targetId: teamId,
    targetType: "team",
  })
  const data = await getTeamEditorData(orgSlug, teamId)
  if (!data) return <AdministrationState kind="forbidden" />
  if (!data.team) return missingRoute()
  return (
    <div className="flex flex-col gap-6">
      <RememberRoute />
      <TeamForm data={data} embedded orgSlug={orgSlug} />
      <Suspense fallback={null}>
        <DeleteTeam impactPromise={impactPromise} orgSlug={orgSlug} teamId={teamId} />
      </Suspense>
    </div>
  )
}

async function DeleteTeam({
  impactPromise,
  orgSlug,
  teamId,
}: {
  impactPromise: ReturnType<typeof getDestructiveImpact>
  orgSlug: string
  teamId: string
}) {
  const impact = await impactPromise
  return impact ? (
    <TeamDelete
      confirmation={impact.confirmation}
      fingerprint={impact.fingerprint}
      items={impact.items}
      orgSlug={orgSlug}
      teamId={teamId}
      teamName={impact.targetLabel}
    />
  ) : null
}
