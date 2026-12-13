import { Suspense } from "react"
import { resolveWorkspace } from "@/data/workspaces"
import { missingRoute } from "@/data/route-memory"
import { RequestError } from "@/components/request-error"
import { AdministrationLoadingState, AdministrationState } from "@/components/administration"
import type { Route } from "next"
import { redirect } from "next/navigation"

export const metadata = { title: "Inherited resources" }

type Props = PageProps<"/orgs/[orgSlug]/workspaces/manage/[workspaceSlug]/inherited">

export default function WorkspaceInheritancePage(props: Props) {
  return (
    <Suspense fallback={<AdministrationLoadingState />}>
      <Destination {...props} />
    </Suspense>
  )
}

async function Destination({ params }: Props) {
  const { orgSlug, workspaceSlug } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.scope.kind !== "ready" || !scope.scope.organization.superadmin)
    return <AdministrationState kind="forbidden" />
  if (scope.kind !== "ready") return missingRoute()
  return redirect(`/orgs/${orgSlug}/workspaces/manage/${workspaceSlug}/inherited/skills` as Route)
}
