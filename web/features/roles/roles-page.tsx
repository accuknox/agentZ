import { Badge } from "@/components/ui/badge"
import { cache, Suspense } from "react"
import { RememberRoute } from "@/data/route-memory"
import type { Route } from "next"
import Link from "next/link"
import { Plus } from "lucide-react"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { listOrganizationRoles, listWorkspaceRoles } from "@/data/roles"
import { searchParamStringSchema } from "@/lib/search-params"
import { RoleTable } from "./role-table"

type Props = PageProps<"/orgs/[orgSlug]/roles">

export function RolesPage({ workspace, ...props }: Props & { workspace?: boolean }) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader
        title="Roles"
        meta={
          <Suspense fallback={<Skeleton className="h-5 w-32" />}>
            <RoleScope {...props} />
          </Suspense>
        }
        actions={
          <Suspense fallback={<Skeleton className="h-8 w-27.5" />}>
            <CreateAction {...props} />
          </Suspense>
        }
      />
      <Suspense fallback={<RoleTable workspace={workspace} />}>
        <Roles {...props} />
      </Suspense>
    </div>
  )
}

const loadPage = cache(async (params: Props["params"], searchParams: Props["searchParams"]) => {
  const [paramsValue, { page_token }] = await Promise.all([params, searchParams])
  const { orgSlug, workspaceSlug }: { orgSlug: string; workspaceSlug?: string } = paramsValue
  const token = searchParamStringSchema.parse(page_token)
  const result =
    workspaceSlug === undefined
      ? await listOrganizationRoles(orgSlug, token)
      : await listWorkspaceRoles(orgSlug, workspaceSlug, token)
  if (!result) return null
  const root =
    workspaceSlug === undefined
      ? `/orgs/${orgSlug}/roles`
      : `/orgs/${orgSlug}/workspaces/${workspaceSlug}/roles`
  return { result, root, orgSlug, workspaceSlug }
})

async function CreateAction({ params, searchParams }: Props) {
  const page = await loadPage(params, searchParams)
  if (!page) return null
  const { root } = page
  return (
    <Button asChild>
      <Link href={`${root}/new` as Route}>
        <Plus data-icon="inline-start" />
        Create role
      </Link>
    </Button>
  )
}

async function Roles({ params, searchParams }: Props) {
  const page = await loadPage(params, searchParams)
  if (!page) return <AdministrationState kind="forbidden" />
  const { result, root, orgSlug, workspaceSlug } = page
  return (
    <>
      <RememberRoute />
      <RoleTable workspace={workspaceSlug !== undefined} page={{ ...result, orgSlug, root }} />
    </>
  )
}

async function RoleScope({ params, searchParams }: Props) {
  const page = await loadPage(params, searchParams)
  if (!page) return null
  const { result } = page
  const workspace = "workspace" in result ? result.workspace : undefined
  return (
    <Badge className="flex max-w-full font-normal" variant="secondary">
      <span className="shrink-0">{workspace ? "Workspace" : "Organization"}</span>
      <span aria-hidden="true">·</span>
      <span className="truncate">{workspace ? workspace.name : result.organization.name}</span>
    </Badge>
  )
}
