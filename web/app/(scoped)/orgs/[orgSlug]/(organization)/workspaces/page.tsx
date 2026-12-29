import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import { searchParamStringSchema } from "@/lib/search-params"
import { cache, Suspense } from "react"
import type { Route } from "next"
import Link from "next/link"
import { connection } from "next/server"
import { Plus } from "lucide-react"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { listWorkspaceRemovals } from "@/data/retirement"
import { getWorkspacePage } from "@/data/workspaces"
import { WorkspaceRemovals } from "@/features/workspaces/workspace-removals"
import { WorkspaceTable } from "@/features/workspaces/workspace-table"

// OrganizationGate can replace the page entirely. Validate instant navigation at the layout.
export const instant = false

export const metadata = { title: "Workspaces" }

type Props = PageProps<"/orgs/[orgSlug]/workspaces">

export default function WorkspacesPage(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <AdministrationPageHeader
        title="Workspaces"
        actions={
          <Suspense fallback={<Skeleton className="h-8 w-42" />}>
            <CreateAction {...props} />
          </Suspense>
        }
      />
      <Suspense fallback={<WorkspaceTable />}>
        <Workspaces {...props} />
      </Suspense>
    </div>
  )
}

const loadPage = cache(async (params: Props["params"], searchParams: Props["searchParams"]) => {
  await connection()
  const [{ orgSlug }, { page_token }] = await Promise.all([params, searchParams])
  return getWorkspacePage(orgSlug, searchParamStringSchema.parse(page_token))
})

async function CreateAction({ params, searchParams }: Props) {
  const page = await loadPage(params, searchParams)
  if (
    page.error ||
    page.scope.kind !== "ready" ||
    !page.directory?.can_enter_organization ||
    !page.directory.can_create
  )
    return null
  const slug = page.scope.organization.slug
  return (
    <Button asChild>
      <Link href={`/orgs/${slug}/workspaces/new` as Route}>
        <Plus data-icon="inline-start" />
        Create workspace
      </Link>
    </Button>
  )
}

async function Workspaces({ params, searchParams }: Props) {
  const result = await loadPage(params, searchParams)
  if (result.error) {
    return <RequestError title="Could not load workspaces" error={result.error} />
  }
  if (result.scope.kind !== "ready" || !result.directory) return null
  if (!result.directory.can_enter_organization) {
    return <AdministrationState kind="forbidden" />
  }

  const { directory } = result
  const { slug, id, superadmin } = result.scope.organization
  const removals = superadmin ? await listWorkspaceRemovals(id) : []

  return (
    <>
      <RememberRoute />
      {removals.length > 0 && <WorkspaceRemovals rows={removals} />}
      <WorkspaceTable
        page={{
          canCreate: directory.can_create,
          nextPageToken: directory.next_page_token,
          orgSlug: slug,
          workspaces: directory.workspaces,
        }}
      />
    </>
  )
}
