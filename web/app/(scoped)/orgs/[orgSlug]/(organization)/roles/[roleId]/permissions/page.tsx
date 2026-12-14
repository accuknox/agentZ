import { AdministrationState } from "@/components/administration"
import { RoleEditorSkeleton } from "@/features/roles/role-skeletons"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { getRoleEditorData } from "@/data/roles"
import { RoleEditor } from "@/features/roles/role-editor"

export const metadata = { title: "Permissions" }

type Props = PageProps<"/orgs/[orgSlug]/roles/[roleId]/permissions">

export default function RolePermissionsPage(props: Props) {
  return (
    <Suspense fallback={<RoleEditorSkeleton />}>
      <RolePermissions {...props} />
    </Suspense>
  )
}

async function RolePermissions({ params }: Props) {
  const { orgSlug, roleId: encodedRoleId } = await params
  const roleId = decodeURIComponent(encodedRoleId)
  const data = await getRoleEditorData(orgSlug, roleId)
  if (data === undefined) return <AdministrationState kind="forbidden" />
  if (!data?.role) return missingRoute()

  return (
    <>
      <RememberRoute />
      <RoleEditor key={data.role.updatedAt} data={data} />
    </>
  )
}
