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
import { listOrganizationRoles, listWorkspaceRoles } from "@/data/roles"
import { searchParamStringSchema } from "@/lib/search-params"
import { RoleTable } from "./role-table"

type Props = PageProps<"/orgs/[orgSlug]/roles"> & { workspace?: boolean }
export function RolesPage(props: Props) {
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
            <RoleTable workspace={props.workspace} />
          </>
        }
      >
        <Roles {...props} />
      </Suspense>
    </div>
  )
}

async function Roles({ params, searchParams }: Props) {
  const [paramsValue, { page_token }] = await Promise.all([params, searchParams])
  const { orgSlug, workspaceSlug }: { orgSlug: string; workspaceSlug?: string } = paramsValue
  const token = searchParamStringSchema.parse(page_token)
  const result =
    workspaceSlug === undefined
      ? await listOrganizationRoles(orgSlug, token)
      : await listWorkspaceRoles(orgSlug, workspaceSlug, token)
  if (!result) {
    return (
      <>
        <AdministrationPageHeader title="Roles" />
        <AdministrationState kind="forbidden" />
      </>
    )
  }
  const root =
    workspaceSlug === undefined
      ? `/orgs/${orgSlug}/roles`
      : `/orgs/${orgSlug}/workspaces/${workspaceSlug}/roles`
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
        scope={
          "workspace" in result && result.workspace
            ? {
                kind: "workspace",
                organizationName: result.organization.name,
                workspaceName: result.workspace.name,
              }
            : { kind: "organization", organizationName: result.organization.name }
        }
        title="Roles"
      />
      <RoleTable workspace={workspaceSlug !== undefined} page={{ ...result, orgSlug, root }} />
    </>
  )
}
