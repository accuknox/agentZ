import { AdministrationState } from "@/components/administration"
import { RoleAssignmentsSkeleton } from "@/features/roles/role-skeletons"
import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { getOrganizationRoleUsers } from "@/data/roles"
import { RoleAssignments } from "@/features/roles/role-assignments"

export const metadata = { title: "Assignments" }

type Props = PageProps<"/orgs/[orgSlug]/roles/[roleId]/assignments">

export default function RoleAssignmentsPage(props: Props) {
  return (
    <Suspense fallback={<RoleAssignmentsSkeleton />}>
      <RoleAssignmentsContent {...props} />
    </Suspense>
  )
}

async function RoleAssignmentsContent({ params }: Props) {
  const { orgSlug, roleId: encodedRoleId } = await params
  const roleId = decodeURIComponent(encodedRoleId)
  const data = await getOrganizationRoleUsers(orgSlug, roleId)
  if (data === undefined) return <AdministrationState kind="forbidden" />
  if (!data?.role) return missingRoute()

  return (
    <>
      <RememberRoute />
      <RoleAssignments
        immutable={data.role.systemRole !== "superadmin" && data.role.immutable}
        name={data.role.name}
        orgSlug={orgSlug}
        roleId={roleId}
        users={data.users}
      />
    </>
  )
}
