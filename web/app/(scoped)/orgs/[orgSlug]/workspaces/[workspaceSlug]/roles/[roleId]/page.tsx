import { getWorkspaceRoleIdentity } from "@/data/roles"
import { missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { AdministrationLoadingState, AdministrationState } from "@/components/administration"
import type { Route } from "next"
import { redirect } from "next/navigation"

export const metadata = { title: "Summary" }

type Props = { params: Promise<{ orgSlug: string; roleId: string; workspaceSlug: string }> }

export default function WorkspaceRolePage(props: Props) {
  return (
    <Suspense fallback={<AdministrationLoadingState />}>
      <RedirectToPermissions {...props} />
    </Suspense>
  )
}

async function RedirectToPermissions({ params }: Props) {
  const { orgSlug, roleId: encodedRoleId, workspaceSlug } = await params
  const roleId = decodeURIComponent(encodedRoleId)
  const data = await getWorkspaceRoleIdentity(orgSlug, workspaceSlug, roleId)
  if (!data) return <AdministrationState kind="forbidden" />
  if (!data.role) return missingRoute()
  return redirect(
    `/orgs/${orgSlug}/workspaces/${workspaceSlug}/roles/${roleId}/permissions` as Route
  )
}
