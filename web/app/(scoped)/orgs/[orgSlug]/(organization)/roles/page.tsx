import { Suspense } from "react"
import { RememberRoute } from "@/data/route-memory"
import type { Route } from "next"
import Link from "next/link"
import { Plus } from "lucide-react"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
  AdministrationState,
} from "@/components/administration"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { listOrganizationRoles } from "@/data/roles"
import { searchParamStringSchema } from "@/lib/search-params"
import { RoleTable } from "./role-table"

export const metadata = { title: "Roles" }

type Props = PageProps<"/orgs/[orgSlug]/roles">

export default function RolesPage(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <Suspense
        fallback={
          <>
            <AdministrationPageHeaderSkeleton
              actions={<Skeleton className="h-8 w-27.5" />}
              scope
              title="Roles"
            />
            <RoleTable />
          </>
        }
      >
        <Roles {...props} />
      </Suspense>
    </div>
  )
}

async function Roles({ params, searchParams }: Props) {
  const [{ orgSlug }, { page_token }] = await Promise.all([params, searchParams])
  const result = await listOrganizationRoles(orgSlug, searchParamStringSchema.parse(page_token))
  if (!result) {
    return (
      <>
        <AdministrationPageHeader title="Roles" />
        <AdministrationState kind="forbidden" />
      </>
    )
  }
  const root = `/orgs/${orgSlug}/roles`
  return (
    <>
      <RememberRoute />
      <AdministrationPageHeader
        actions={
          <Button asChild>
            <Link href={`${root}/new` as Route}>
              <Plus data-icon="inline-start" />
              Create role
            </Link>
          </Button>
        }
        scope={{ kind: "organization", organizationName: result.organization.name }}
        title="Roles"
      />
      <RoleTable page={{ ...result, orgSlug, root }} />
    </>
  )
}
