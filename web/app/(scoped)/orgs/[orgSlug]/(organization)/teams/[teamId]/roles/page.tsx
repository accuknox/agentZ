import { EffectiveAccessSkeleton } from "@/features/members/effective-access-skeleton"
import { Skeleton } from "@/components/ui/skeleton"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { AdministrationState } from "@/components/administration"
import { AssignmentForm } from "@/components/assignment-form"
import { getTeamEffectiveAccessDetail } from "@/data/access"
import { getTeamEditorData } from "@/data/teams"
import { TeamAccessView } from "@/features/teams/team-access-view"

export const metadata = { title: "Roles & access" }

type Props = PageProps<"/orgs/[orgSlug]/teams/[teamId]/roles">

export default function TeamRolesPage(props: Props) {
  return (
    <Suspense
      fallback={
        <div className="flex min-w-0 flex-col gap-8 pb-6">
          <div
            aria-label="Loading roles and access"
            className="flex max-w-3xl min-w-0 flex-col gap-5 px-4 md:px-6"
            role="status"
          >
            <div>
              <div className="flex h-7 items-center">
                <Skeleton className="h-5 w-32" />
              </div>
              <div className="mt-1 flex h-5 items-center">
                <Skeleton className="h-3.5 w-72 max-w-full" />
              </div>
            </div>
            <div className="flex flex-col gap-2">
              <div className="flex h-5 items-center">
                <Skeleton className="h-3.5 w-10" />
              </div>
              <Skeleton className="h-8 w-full" />
            </div>
            <div className="flex justify-end">
              <Skeleton className="h-8 w-40" />
            </div>
          </div>
          <EffectiveAccessSkeleton />
        </div>
      }
    >
      <TeamRoles {...props} />
    </Suspense>
  )
}

async function TeamRoles({ params }: Props) {
  const { orgSlug, teamId } = await params
  const [detail, editor] = await Promise.all([
    getTeamEffectiveAccessDetail(orgSlug, teamId),
    getTeamEditorData(orgSlug, teamId),
  ])
  if (detail === undefined || editor === undefined) {
    return <AdministrationState kind="forbidden" />
  }
  if (detail === null || !editor.team) return missingRoute()
  return (
    <div className="flex min-w-0 flex-col gap-8 pb-6">
      <RememberRoute />
      <AssignmentForm
        kind="team"
        name={editor.team.name}
        orgSlug={orgSlug}
        roleIds={editor.team.roleIds}
        roles={editor.roles}
        teamId={teamId}
        updatedAt={editor.team.updatedAt}
      />
      <TeamAccessView detail={detail} />
    </div>
  )
}
