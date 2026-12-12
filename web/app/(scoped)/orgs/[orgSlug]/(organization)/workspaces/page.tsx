import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import { searchParamStringSchema } from "@/lib/search-params"
import { Suspense } from "react"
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
import { getWorkspacePage } from "@/data/workspaces"
import { WorkspaceTable } from "@/features/workspaces/workspace-table"

export const metadata = { title: "Workspaces" }

type Props = PageProps<"/orgs/[orgSlug]/workspaces">

export default function WorkspacesPage(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-6">
      <Suspense
        fallback={
          <>
            <AdministrationPageHeaderSkeleton
              actions={<Skeleton className="h-8 w-42" />}
              title="Workspaces"
            />
            <WorkspaceTable />
          </>
        }
      >
        <Workspaces {...props} />
      </Suspense>
    </div>
  )
}

async function Workspaces({ params, searchParams }: Props) {
  const [{ orgSlug }, { page_token }] = await Promise.all([params, searchParams])
  const result = await getWorkspacePage(orgSlug, searchParamStringSchema.parse(page_token))
  if (result.error) {
    return (
      <>
        <AdministrationPageHeader title="Workspaces" />
        <RequestError title="Could not load workspaces" error={result.error} />
      </>
    )
  }
  if (result.scope.kind !== "ready" || !result.directory) return null
  if (!result.directory.can_enter_organization) {
    return (
      <>
        <AdministrationPageHeader title="Workspaces" />
        <AdministrationState kind="forbidden" />
      </>
    )
  }

  const { directory } = result
  const slug = result.scope.organization.slug
  return (
    <>
      <RememberRoute />
      <AdministrationPageHeader
        actions={
          directory.can_create ? (
            <Button asChild>
              <Link href={`/orgs/${slug}/workspaces/new` as Route}>
                <Plus data-icon="inline-start" />
                Create workspace
              </Link>
            </Button>
          ) : undefined
        }
        title="Workspaces"
      />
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
