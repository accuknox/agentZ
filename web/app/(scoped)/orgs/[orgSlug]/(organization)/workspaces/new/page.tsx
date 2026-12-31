import { FormVisit } from "@/components/form-visit"
import { Skeleton } from "@/components/ui/skeleton"
import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import { Suspense } from "react"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { getWorkspaceCreation, getWorkspacePlacements } from "@/data/workspaces"
import { WorkspaceForm } from "@/features/workspaces/workspace-form"

export const metadata = { title: "New workspace" }

export default function NewWorkspacePage(props: PageProps<"/orgs/[orgSlug]/workspaces/new">) {
  return (
    <div className="flex min-w-0 flex-col gap-6">
      <AdministrationPageHeader title="Create workspace" />
      <Suspense
        fallback={
          <div
            role="status"
            aria-label="Loading workspace form"
            className="flex max-w-2xl flex-col gap-6 px-4 pb-6 md:px-6"
          >
            <div className="flex flex-col gap-5">
              <WorkspaceFieldSkeleton width="w-28" />
              <Suspense fallback={null}>
                <PlacementSkeleton params={props.params} />
              </Suspense>
              <WorkspaceFieldSkeleton width="w-12" />
              <WorkspaceFieldSkeleton width="w-36" />
              <div className="grid gap-4 pt-2">
                <div className="flex h-6 items-center">
                  <Skeleton className="h-4 w-60 max-w-full" />
                </div>
                {["w-36", "w-32", "w-10", "w-20", "w-28", "w-34"].map((width) => (
                  <WorkspaceFieldSkeleton key={width} width={width} />
                ))}
              </div>
            </div>
            <div className="flex flex-wrap justify-end gap-2">
              <Skeleton className="h-8 w-16" />
              <Skeleton className="h-8 w-32" />
            </div>
          </div>
        }
      >
        <NewWorkspaceContent {...props} />
      </Suspense>
    </div>
  )
}

async function NewWorkspaceContent({ params }: PageProps<"/orgs/[orgSlug]/workspaces/new">) {
  const { orgSlug } = await params
  const result = await getWorkspaceCreation(orgSlug)
  if (result.error)
    return <RequestError title="Could not load workspace configuration" error={result.error} />
  if (result.scope.kind !== "ready") {
    return null
  }
  if (!result.candidates) {
    return <AdministrationState kind="forbidden" />
  }

  return (
    <>
      <RememberRoute />
      <FormVisit>
        <WorkspaceForm
          candidates={result.candidates}
          placements={result.placements}
          orgSlug={result.scope.organization.slug}
          resources={result.resources}
        />
      </FormVisit>
    </>
  )
}

async function PlacementSkeleton({
  params,
}: Pick<PageProps<"/orgs/[orgSlug]/workspaces/new">, "params">) {
  const { orgSlug } = await params
  const placements = await getWorkspacePlacements(orgSlug)
  if (!placements.length) return null
  return (
    <div className="flex flex-col gap-2">
      <WorkspaceFieldSkeleton width="w-20" />
      <div className="flex h-lh items-center text-sm leading-normal">
        <Skeleton className="h-3.5 w-40" />
      </div>
    </div>
  )
}

function WorkspaceFieldSkeleton({ width }: { width: string }) {
  return (
    <div className="flex flex-col gap-2">
      <div className="flex h-lh items-center text-sm leading-snug">
        <Skeleton className={`h-3.5 ${width}`} />
      </div>
      <Skeleton className="h-8 w-full" />
    </div>
  )
}
