import { EffectiveAccessSkeleton } from "@/features/members/effective-access-skeleton"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { AdministrationState } from "@/components/administration"
import { AssignmentForm, AssignmentFormSkeleton } from "@/components/assignment-form"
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
          <AssignmentFormSkeleton kind="team" />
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
