import { FormVisit } from "@/components/form-visit"
import { TeamFormSkeleton } from "@/features/teams/team-form-skeleton"
import { RememberRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { getTeamEditorData } from "@/data/teams"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { TeamForm } from "@/features/teams/team-form"

export const metadata = { title: "New team" }

export default function NewTeamPage(props: PageProps<"/orgs/[orgSlug]/teams/new">) {
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <AdministrationPageHeader title="Create Team" />
      <Suspense fallback={<TeamFormSkeleton />}>
        <NewTeamContent {...props} />
      </Suspense>
    </div>
  )
}

async function NewTeamContent({ params }: PageProps<"/orgs/[orgSlug]/teams/new">) {
  const { orgSlug } = await params
  const data = await getTeamEditorData(orgSlug)
  if (!data) return <AdministrationState kind="forbidden" />
  return (
    <>
      <RememberRoute />
      <FormVisit>
        <TeamForm embedded data={data} orgSlug={orgSlug} />
      </FormVisit>
    </>
  )
}
