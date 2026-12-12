import { RememberRoute, missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { Skeleton } from "@/components/ui/skeleton"
import { getRoleEditorData } from "@/data/roles"
import { RoleEditor } from "@/features/roles/role-editor"

export const metadata = { title: "Permissions" }

type Props = PageProps<"/orgs/[orgSlug]/roles/[roleId]/permissions">

export default function RolePermissionsPage(props: Props) {
  return (
    <Suspense
      fallback={
        <div
          aria-label="Loading permissions"
          className="flex w-full flex-col gap-6 px-4 md:px-6"
          role="status"
        >
          <div className="grid gap-5 md:grid-cols-2">
            {["w-20", "w-28"].map((label) => (
              <div className="flex flex-col gap-2" key={label}>
                <div className="flex h-5 items-center">
                  <Skeleton className={`h-3.5 ${label}`} />
                </div>
                <Skeleton className="h-8 w-full" />
              </div>
            ))}
          </div>
          <div className="divide-y rounded-xl border">
            <div className="flex h-14 items-center bg-muted/20 px-4">
              <Skeleton className="h-4 w-28" />
            </div>
            {Array.from({ length: 3 }, (_, index) => (
              <div className="flex flex-col gap-4 p-4 sm:flex-row sm:items-center" key={index}>
                <div className="flex flex-1 flex-col gap-1">
                  <div className="flex h-6 items-center">
                    <Skeleton className="h-4 w-32" />
                  </div>
                  <div className="flex h-5 items-center">
                    <Skeleton className="h-3.5 w-64 max-w-full" />
                  </div>
                </div>
                <Skeleton className="h-8 w-60 max-w-full" />
              </div>
            ))}
          </div>
        </div>
      }
    >
      <RolePermissions {...props} />
    </Suspense>
  )
}

async function RolePermissions({ params }: Props) {
  const { orgSlug, roleId: encodedRoleId } = await params
  const roleId = decodeURIComponent(encodedRoleId)
  const data = await getRoleEditorData(orgSlug, roleId)
  if (!data?.role) {
    return missingRoute()
  }

  return (
    <>
      <RememberRoute />
      <RoleEditor key={data.role.updatedAt} data={data} />
    </>
  )
}
