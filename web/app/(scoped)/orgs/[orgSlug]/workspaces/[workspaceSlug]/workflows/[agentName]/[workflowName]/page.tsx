import { RequestError } from "@/components/request-error"
import { missingRoute, RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import Workflow from "@/components/blocks/workflow/workflow"
import { ChevronRight } from "lucide-react"
import { Skeleton } from "@/components/ui/skeleton"
import { getWorkflowCachedQuery } from "@/data/workflow.queries"
import { getWorkspaceScope } from "@/data/workspaces"
import type { Workflow as WorkflowDefinition, WorkflowInputSchema } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"

export const metadata: Metadata = { title: "Graph" }

const graphLayout = "flex min-h-0 flex-1 flex-col md:flex-row"
// Size containment keeps a long input list scrolling inside the aside instead of stretching the canvas past the screen.
const asideLayout =
  "max-h-56 shrink-0 overflow-y-auto border-t md:max-h-none md:w-80 md:border-r md:[contain:size]"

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
  // The gateway answers forbidden for an agent the caller cannot see, including one that doesn't exist.
  if (error?.code === "not_found" || error?.code === "forbidden") return missingRoute()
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

  const entries = Object.entries(workflow.inputs ?? {}).sort(([a, left], [b, right]) => {
    if (left.required !== right.required) return left.required ? -1 : 1
    return a.localeCompare(b)
  })
  if (entries.length === 0) {
    return <p className="px-4 pb-3 text-sm text-muted-foreground">Takes no inputs.</p>
  }

  return (
    <dl className="divide-y divide-border/70 border-t border-border/70">
      {entries.map(([name, input]) => (
        <div key={name} className="flex flex-col gap-1.5 px-4 py-3">
          <dt className="flex min-w-0 items-center gap-2">
            <span className="truncate font-mono text-[13px] font-medium" title={name}>
              {name}
            </span>
            <span className="shrink-0 rounded border px-1.5 text-[11px] leading-4 text-muted-foreground">
              {input.format ?? input.type}
            </span>
            {input.required ? (
              <span className="ml-auto shrink-0 text-[11px] font-medium text-primary">
                Required
              </span>
            ) : null}
          </dt>
          {input.description ? (
            <dd className="text-[13px] leading-snug text-muted-foreground">{input.description}</dd>
          ) : null}
          <InputRules input={input} />
        </div>
      ))}
    </dl>
  )
}

const token = "rounded bg-muted px-1.5 py-0.5 font-mono text-xs text-foreground"

function InputRules({ input }: { input: WorkflowInputSchema }) {
  const range = inequality(
    "x",
    input.minimum === undefined ? input.exclusiveMinimum : input.minimum,
    input.minimum === undefined ? "<" : "≤",
    input.maximum === undefined ? input.exclusiveMaximum : input.maximum,
    input.maximum === undefined ? "<" : "≤"
  )
  const length = inequality("length", input.minLength, "≤", input.maxLength, "≤")
  const rules = [
    input.enum || input.default === undefined ? null : (
      <span key="default" className="flex items-center gap-1.5">
        Default <code className={token}>{String(input.default)}</code>
      </span>
    ),
    range ? (
      <code key="range" className={token}>
        {range}
      </code>
    ) : null,
    input.multipleOf === undefined ? null : (
      <code key="step" className={token}>
        step {format(input.multipleOf)}
      </code>
    ),
    length ? (
      <code key="length" className={token}>
        {length}
      </code>
    ) : null,
  ].filter((rule) => rule !== null)

  if (!input.enum && rules.length === 0 && input.pattern === undefined) return null
  return (
    <dd className="flex flex-col gap-1.5 text-xs text-muted-foreground">
      {input.enum ? (
        <span className="flex flex-wrap gap-1">
          {input.enum.map((value) => (
            <code
              key={String(value)}
              className={cn(
                token,
                value === input.default && "bg-primary/10 text-primary ring-1 ring-primary/30"
              )}
              title={value === input.default ? "Default" : undefined}
            >
              {String(value)}
            </code>
          ))}
        </span>
      ) : null}
      {rules.length ? <span className="flex flex-wrap items-center gap-1.5">{rules}</span> : null}
      {input.pattern === undefined ? null : (
        <details className="group">
          <summary className="flex w-fit cursor-pointer list-none items-center gap-1 rounded-sm outline-none select-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring">
            <ChevronRight
              aria-hidden
              className="size-3 transition-transform group-open:rotate-90"
            />
            Pattern
          </summary>
          <code className={cn(token, "mt-1 block break-all")}>/{input.pattern}/</code>
        </details>
      )}
    </dd>
  )
}

/** Renders bounds compactly, like "12 ≤ x ≤ 36" or "length ≤ 500". */
function inequality(
  subject: string,
  lower: number | undefined,
  lowerOp: string,
  upper: number | undefined,
  upperOp: string
) {
  if (lower === undefined && upper === undefined) return null
  return [
    lower === undefined ? "" : `${format(lower)} ${lowerOp} `,
    subject,
    upper === undefined ? "" : ` ${upperOp} ${format(upper)}`,
  ].join("")
}

const format = (value: number) => value.toLocaleString("en-US", { maximumFractionDigits: 6 })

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
