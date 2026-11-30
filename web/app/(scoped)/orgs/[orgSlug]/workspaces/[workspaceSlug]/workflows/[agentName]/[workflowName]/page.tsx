import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import Workflow from "@/components/blocks/workflow/workflow"
import { Skeleton } from "@/components/ui/skeleton"
import { getWorkflowCachedQuery } from "@/data/workflow.queries"
import { getWorkspaceScope } from "@/data/workspaces"
import type { Workflow as WorkflowDefinition, WorkflowInputSchema } from "@/lib/gateway/client"

export const metadata: Metadata = { title: "Graph" }

const graphLayout = "flex min-h-0 flex-1 flex-col md:flex-row"
const asideLayout = "max-h-56 shrink-0 overflow-y-auto border-t md:max-h-none md:w-72 md:border-r"

type Props =
  PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows/[agentName]/[workflowName]">

export default function WorkflowGraphPage(props: Props) {
  return (
    <Suspense
      fallback={
        <div className={graphLayout}>
          <div className={`${asideLayout} flex flex-col gap-3 px-4 py-3`}>
            <Skeleton className="h-4 w-24" />
            <Skeleton className="h-12 w-full" />
            <Skeleton className="h-12 w-full" />
          </div>
          <CanvasSkeleton />
        </div>
      }
    >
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
    <div className={graphLayout}>
      <RememberRoute />
      <aside aria-labelledby="workflow-inputs" className={asideLayout}>
        <div className="flex items-baseline gap-2 px-4 py-3">
          <h2 id="workflow-inputs" className="text-sm font-medium">
            Inputs
          </h2>
          <span className="text-xs text-muted-foreground">{inputCount(workflow)}</span>
        </div>
        <InputSchema workflow={workflow} />
      </aside>
      <Workflow workflow={workflow} />
    </div>
  )
}

function inputCount(workflow: WorkflowDefinition) {
  if (workflow.arbitrary_json) return "Any JSON"
  const count = Object.keys(workflow.inputs ?? {}).length
  if (count === 0) return "None"
  return count === 1 ? "1 input" : `${count} inputs`
}

function InputSchema({ workflow }: { workflow: WorkflowDefinition }) {
  const arbitrary = workflow.arbitrary_json
  if (arbitrary) {
    return (
      <div className="flex flex-col gap-2 px-4 pb-3 text-sm">
        <p className="text-muted-foreground">{arbitrary.description ?? "Takes one JSON value."}</p>
        {arbitrary.default_payload === undefined ? null : (
          <pre className="max-h-40 overflow-auto rounded-sm bg-muted/50 p-2 font-mono text-xs">
            {JSON.stringify(arbitrary.default_payload, null, 2)}
          </pre>
        )}
      </div>
    )
  }

  const entries = Object.entries(workflow.inputs ?? {})
  if (entries.length === 0) {
    return <p className="px-4 pb-3 text-sm text-muted-foreground">Takes no inputs.</p>
  }

  return (
    <dl className="divide-y divide-border/70 border-t border-border/70">
      {entries.map(([name, input]) => {
        const constraints = inputConstraints(input)
        return (
          <div key={name} className="flex flex-col gap-0.5 px-4 py-2.5">
            <dt className="flex items-baseline gap-2">
              <span className="font-mono text-sm">{name}</span>
              <span className="text-xs text-muted-foreground">
                {input.format ?? input.type}
                {input.required ? "" : ", optional"}
              </span>
            </dt>
            {input.description ? (
              <dd className="text-sm text-muted-foreground">{input.description}</dd>
            ) : null}
            {constraints.length > 0 ? (
              <dd className="font-mono text-xs text-muted-foreground">{constraints.join(" · ")}</dd>
            ) : null}
          </div>
        )
      })}
    </dl>
  )
}

function inputConstraints(input: WorkflowInputSchema) {
  return [
    input.enum ? `one of ${input.enum.map((value) => JSON.stringify(value)).join(", ")}` : null,
    input.default === undefined ? null : `default ${JSON.stringify(input.default)}`,
    input.minimum === undefined ? null : `≥ ${input.minimum}`,
    input.exclusiveMinimum === undefined ? null : `> ${input.exclusiveMinimum}`,
    input.maximum === undefined ? null : `≤ ${input.maximum}`,
    input.exclusiveMaximum === undefined ? null : `< ${input.exclusiveMaximum}`,
    input.multipleOf === undefined ? null : `multiple of ${input.multipleOf}`,
    input.minLength === undefined ? null : `min length ${input.minLength}`,
    input.maxLength === undefined ? null : `max length ${input.maxLength}`,
    input.pattern === undefined ? null : `matches /${input.pattern}/`,
  ].filter((constraint) => constraint !== null)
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
