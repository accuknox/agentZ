import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { Skeleton } from "@/components/ui/skeleton"
import { getOrganizationRoleUsers } from "@/data/roles"
import { RoleAssignments } from "@/features/roles/role-assignments"

export const metadata = { title: "Assignments" }

type Props = PageProps<"/orgs/[orgSlug]/roles/[roleId]/assignments">

export default function RoleAssignmentsPage(props: Props) {
  return (
    <Suspense
      fallback={
        <div aria-label="Loading assignments" className="flex flex-col gap-4" role="status">
          <div className="flex h-7 items-center px-4 md:px-6">
            <Skeleton className="h-5 w-40" />
          </div>
          <div aria-hidden="true" className="divide-y border-b">
            <div className="flex h-8 items-center px-4">
              <Skeleton className="h-3 w-24" />
            </div>
            {Array.from({ length: 3 }, (_, index) => (
              <div className="flex h-12 items-center gap-4 px-4" key={index}>
                <Skeleton className="mx-6 size-4 shrink-0" />
                <Skeleton className="h-4 w-48" />
              </div>
            ))}
          </div>
          <div className="flex justify-end px-4 pb-6 md:px-6">
            <Skeleton className="h-8 w-40" />
          </div>
        </div>
      }
    >
      <RoleAssignmentsContent {...props} />
    </Suspense>
  )
}

async function RoleAssignmentsContent({ params }: Props) {
  const { orgSlug, roleId: encodedRoleId } = await params
  const roleId = decodeURIComponent(encodedRoleId)
  const data = await getOrganizationRoleUsers(orgSlug, roleId)
  if (!data?.role) {
    return missingRoute()
  }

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
