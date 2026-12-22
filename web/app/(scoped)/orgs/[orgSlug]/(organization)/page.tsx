import { connection } from "next/server"
import { Suspense } from "react"
import { AdministrationLoadingState } from "@/components/administration"
import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Route } from "next"
import { redirect } from "next/navigation"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { getWorkspaceDirectory } from "@/data/workspaces"

export const metadata = { title: "Overview" }

type Props = PageProps<"/orgs/[orgSlug]">

export default function OrganizationPage(props: Props) {
  return (
    <Suspense fallback={<AdministrationLoadingState />}>
      <Destination {...props} />
    </Suspense>
  )
}

async function Destination({ params }: Props) {
  await connection()
  const { orgSlug } = await params
  const result = await getWorkspaceDirectory(orgSlug)
  if (result.error) return <RequestError title="Could not load workspaces" error={result.error} />
  if (result.scope.kind !== "ready" || !result.directory) {
    return null
  }

  const root = `/orgs/${result.scope.organization.slug}`
  if (result.directory.can_enter_organization) {
    redirect(`${root}/workspaces` as Route)
  }
  const [workspace] = result.directory.workspaces
  if (workspace) {
    redirect(`${root}/workspaces/${workspace.slug}` as Route)
  }

  return (
    <div className="flex min-w-0 flex-col gap-6">
      <RememberRoute />
      <AdministrationPageHeader title="Overview" />
      <AdministrationState
        description="Your Roles and Teams do not grant access to any Workspace."
        kind="empty"
        title="No Workspace access"
      />
    </div>
  )
}
