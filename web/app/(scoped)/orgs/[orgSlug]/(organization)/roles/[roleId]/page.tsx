import { getRoleIdentity } from "@/data/roles"
import { missingRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { AdministrationLoadingState, AdministrationState } from "@/components/administration"
import type { Route } from "next"
import { redirect } from "next/navigation"

export const metadata = { title: "Summary" }

type Props = PageProps<"/orgs/[orgSlug]/roles/[roleId]">

export default function RolePage(props: Props) {
  return (
    <Suspense fallback={<AdministrationLoadingState />}>
      <Destination {...props} />
    </Suspense>
  )
}

async function Destination({ params }: Props) {
  const { orgSlug, roleId: encodedRoleId } = await params
  const roleId = decodeURIComponent(encodedRoleId)
  const data = await getRoleIdentity(orgSlug, roleId)
  if (!data) return <AdministrationState kind="forbidden" />
  if (!data.role) return missingRoute()
  return redirect(`/orgs/${orgSlug}/roles/${roleId}/permissions` as Route)
}
