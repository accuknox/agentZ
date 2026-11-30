import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import Workflow from "@/components/blocks/workflow/workflow"
import { Skeleton } from "@/components/ui/skeleton"
import { getWorkflowCachedQuery } from "@/data/workflow.queries"
import { getWorkspaceScope } from "@/data/workspaces"

export const metadata: Metadata = { title: "Graph" }

type Props =
  PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows/[agentName]/[workflowName]">

export default function WorkflowGraphPage(props: Props) {
  return (
    <Suspense fallback={<CanvasSkeleton />}>
      <Graph {...props} />
    </Suspense>
  )
}

async function Graph({ params }: Props) {
  const { orgSlug, workspaceSlug, agentName, workflowName } = await params
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
  if (scope.kind !== "ready") notFound()
  const { workflow, error } = await getWorkflowCachedQuery(
    agentName,
    workflowName,
    scope.workspace.id
  )
  if (error) return <RequestError title="Could not load workflow" error={error} />
  return (
    <>
      <RememberRoute />
      <Workflow workflow={workflow} />
    </>
  )
}

function CanvasSkeleton() {
  return (
    <div
      role="status"
      aria-label="Loading workflow"
      className="relative flex min-h-0 flex-1 overflow-hidden border-t bg-sidebar motion-reduce:[&_[data-slot=skeleton]]:animate-none"
    >
      <div className="pointer-events-none absolute inset-0">
        <div className="absolute inset-0 bg-[radial-gradient(circle,var(--color-sidebar-border)_1px,transparent_1px)] bg-size-[14px_14px] opacity-35" />
        <div className="absolute inset-x-0 top-0 h-32 bg-linear-to-b from-background/22 to-transparent" />
      </div>
      <div className="absolute top-4 left-4 z-10 w-[calc(100vw-2rem)] max-w-sm rounded-lg border border-border/70 bg-card/88 p-1 shadow-lg shadow-black/5 backdrop-blur-md sm:w-sm">
        <div className="flex items-start gap-2 rounded-md px-3 py-2.5">
          <Skeleton className="h-4 w-56 max-w-full" />
          <Skeleton className="mt-0.5 size-4 rounded-sm" />
        </div>
      </div>
      <div className="absolute bottom-4 left-4 z-10 flex flex-col gap-px overflow-hidden rounded-md border bg-card p-1">
        <Skeleton className="size-6.5 rounded-sm" />
        <Skeleton className="size-6.5 rounded-sm" />
        <Skeleton className="size-6.5 rounded-sm" />
      </div>
      <div className="absolute top-[53%] right-10 left-9 -translate-y-1/2">
        <div className="flex min-w-max items-center gap-12">
          <WorkflowNodeSkeleton />
          <WorkflowNodeSkeleton />
          <WorkflowNodeSkeleton />
          <WorkflowNodeSkeleton />
          <WorkflowNodeSkeleton />
          <WorkflowNodeSkeleton isLast />
        </div>
      </div>
    </div>
  )
}

function WorkflowNodeSkeleton({ isLast = false }: { isLast?: boolean }) {
  return (
    <div className="relative shrink-0">
      {isLast ? null : (
        <div className="absolute top-1/2 left-full ml-2.5 h-px w-9 -translate-y-1/2 bg-sidebar-ring/45" />
      )}
      <div className="w-[20rem] rounded-xl border border-border/70 bg-background/94 p-4 shadow-[0_16px_40px_-30px_rgb(15_23_42/0.45)] dark:bg-accent/82">
        <div className="flex items-center justify-between gap-5">
          <Skeleton className="h-4 w-32" />
          <div className="flex items-center gap-4">
            <div className="flex items-center gap-1.5">
              <Skeleton className="size-4 rounded-sm" />
              <Skeleton className="h-4 w-7" />
            </div>
            <div className="flex items-center gap-1.5">
              <Skeleton className="size-4 rounded-sm" />
              <Skeleton className="h-4 w-7" />
            </div>
          </div>
        </div>
      </div>
    </div>
  )
}
