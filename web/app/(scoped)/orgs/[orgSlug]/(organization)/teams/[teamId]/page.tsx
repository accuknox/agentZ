import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { Skeleton } from "@/components/ui/skeleton"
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
        <div
          aria-label="Loading team"
          className="flex max-w-3xl flex-col gap-6 px-4 pb-6 md:px-6"
          role="status"
        >
          <div className="flex flex-col gap-5">
            {["w-10", "w-16", "w-12"].map((label) => (
              <div className="flex flex-col gap-2" key={label}>
                <div className="flex h-5 items-center">
                  <Skeleton className={`h-3.5 ${label}`} />
                </div>
                <Skeleton className="h-8 w-full" />
              </div>
            ))}
          </div>
          <div className="flex justify-end gap-2">
            <Skeleton className="h-8 w-16" />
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
  const [data, impact] = await Promise.all([
    getTeamEditorData(orgSlug, teamId),
    getDestructiveImpact(orgSlug, {
      operation: "team_delete",
      targetId: teamId,
      targetType: "team",
    }),
  ])
  if (!data?.team) return missingRoute()
  return (
    <div className="flex flex-col gap-6">
      <RememberRoute />
      <TeamForm data={data} embedded orgSlug={orgSlug} />
      {impact ? (
        <TeamDelete
          confirmation={impact.confirmation}
          fingerprint={impact.fingerprint}
          orgSlug={orgSlug}
          teamId={teamId}
          teamName={impact.targetLabel}
        />
      ) : null}
    </div>
  )
}
