import { FormVisit } from "@/components/form-visit"
import { RoleEditorSkeleton } from "@/features/roles/role-skeletons"
import { RememberRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { AdministrationState } from "@/components/administration"
import { getWorkspaceRoleEditorData } from "@/data/roles"
import { RoleEditor } from "@/features/roles/role-editor"

export const metadata = { title: "New role" }

export default function NewWorkspaceRolePage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/roles/new">
) {
  return (
    <Suspense fallback={<RoleEditorSkeleton workspace create />}>
      <NewWorkspaceRoleContent {...props} />
    </Suspense>
  )
}

async function NewWorkspaceRoleContent({
  params,
}: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/roles/new">) {
  const { orgSlug, workspaceSlug } = await params
  const data = await getWorkspaceRoleEditorData(orgSlug, workspaceSlug)
  if (!data) {
    return <AdministrationState kind="forbidden" />
  }

  return (
    <>
      <RememberRoute />
      <FormVisit>
        <RoleEditor data={data} />
      </FormVisit>
    </>
  )
}
