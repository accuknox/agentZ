import { RequestError } from "@/components/request-error"
import { missingRoute } from "@/data/route-memory"
import type { Metadata, Route } from "next"
import Link from "next/link"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import { AdministrationLoadingState } from "@/components/administration"
import { RouteTabs } from "@/components/route-tabs"
import {
  Breadcrumb,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbList,
  BreadcrumbSeparator,
} from "@/components/ui/breadcrumb"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { Status } from "@/components/status"
import { Skeleton } from "@/components/ui/skeleton"
import { RelativeDateTime } from "@/components/ui/table"
import { listAgentsCachedQuery } from "@/data/agent.queries"
import { startWorkflowRunAction } from "@/data/workflow-run.actions"
import { listWorkflowRunsCachedQuery } from "@/data/workflow-run.queries"
import { listWorkflowSchedulesCachedQuery } from "@/data/workflow-schedule.queries"
import { getWorkflowCachedQuery } from "@/data/workflow.queries"
import { getWorkspaceScope } from "@/data/workspaces"
import { workflowPath } from "@/lib/workflow-routes"
import { LastRun } from "./last-run"
import { RunNow } from "./run-now"
import { WorkflowBreadcrumb } from "./workflow-breadcrumb"
import { WorkflowLock } from "./workflow-lock"

type Props =
  LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows/[agentName]/[workflowName]">

export async function generateMetadata({ params }: Props): Promise<Metadata> {
  const { workflowName } = await params
  return { title: { default: workflowName, template: `${workflowName} - %s | AgentZ` } }
}

export default function WorkflowLayout({ children, params }: Props) {
  return (
    <main className="flex min-w-0 flex-1 flex-col">
      <Suspense fallback={<HeaderSkeleton />}>
        <Header params={params} />
      </Suspense>
      <Suspense fallback={<AdministrationLoadingState />}>{children}</Suspense>
    </main>
  )
}

async function Header({ params }: Pick<Props, "params">) {
  const { orgSlug, workspaceSlug, agentName, workflowName } = await params
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready" || scope.workspace.type === "coding") notFound()
  const workspaceId = scope.workspace.id
  const [result, agents, runs, schedules] = await Promise.all([
    getWorkflowCachedQuery(agentName, workflowName, workspaceId),
    listAgentsCachedQuery({ agent_name: [agentName], limit: 1 }, workspaceId),
    listWorkflowRunsCachedQuery(agentName, workflowName, workspaceId, { limit: 1 }),
    listWorkflowSchedulesCachedQuery(agentName, workflowName, workspaceId, { limit: 200 }),
  ])
  if (result.error?.code === "not_found") return missingRoute()
  if (result.error) return <RequestError title="Could not load workflow" error={result.error} />
  const { workflow } = result
  const workspacePath = `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`
  const root = workflowPath(workspacePath, agentName, workflowName)
  const canUse = agents.agents?.[0]?.capabilities.use ?? false
  const lastRun = runs.workflowRuns?.[0]
  const nextRunAt = schedules.workflowSchedules
    ?.flatMap((schedule) => schedule.next_run_at ?? [])
    .sort()
    .at(0)

  return (
    <header className="flex min-w-0 flex-col gap-3 px-4 pt-4 pb-3 md:px-6 md:pt-6">
      <div className="flex min-w-0 items-center gap-2">
        <SidebarTrigger className="-ml-1.5 shrink-0" />
        <Breadcrumb className="min-w-0">
          <BreadcrumbList className="flex-nowrap">
            <BreadcrumbItem className="hidden sm:inline-flex">
              <BreadcrumbLink asChild>
                <Link href={workspacePath as Route}>{scope.workspace.name}</Link>
              </BreadcrumbLink>
            </BreadcrumbItem>
            <BreadcrumbSeparator className="hidden sm:block" />
            <BreadcrumbItem>
              <BreadcrumbLink asChild>
                <Link href={`${workspacePath}/workflows` as Route}>Workflows</Link>
              </BreadcrumbLink>
            </BreadcrumbItem>
            <BreadcrumbSeparator />
            <BreadcrumbItem className="min-w-0">
              <BreadcrumbLink asChild className="truncate">
                <Link
                  href={
                    `${workspacePath}/workflows?agent_name=${encodeURIComponent(agentName)}` as Route
                  }
                >
                  {agentName}
                </Link>
              </BreadcrumbLink>
            </BreadcrumbItem>
            <BreadcrumbSeparator />
            <WorkflowBreadcrumb root={root} workflowName={workflowName} />
          </BreadcrumbList>
        </Breadcrumb>
      </div>
      <div className="flex min-w-0 items-start justify-between gap-4">
        <div className="min-w-0">
          <h1 className="truncate text-2xl font-semibold tracking-normal">
            {workflow.title || workflow.workflow_name}
          </h1>
          {workflow.summary ? (
            <p className="mt-1 line-clamp-2 max-w-3xl text-sm text-muted-foreground">
              {workflow.summary}
            </p>
          ) : null}
          <p className="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
            {lastRun ? (
              <LastRun
                key={lastRun.name}
                run={lastRun}
                workspacePath={workspacePath}
                agentName={agentName}
                workspaceId={workspaceId}
              />
            ) : runs.workflowRuns ? (
              <span className="flex items-center gap-1.5">
                <span className="text-muted-foreground">Last run</span>
                <Status status="pending" label="Never" className="text-muted-foreground" />
              </span>
            ) : null}
            {nextRunAt ? (
              <span className="flex items-center gap-1.5">
                <span className="text-muted-foreground">Next run</span>
                <RelativeDateTime value={nextRunAt} className="text-foreground" />
              </span>
            ) : null}
          </p>
        </div>
        <div className="flex shrink-0 items-center gap-2">
          <WorkflowLock
            agentName={agentName}
            workflowName={workflowName}
            lock={workflow.lock}
            workspaceId={workspaceId}
            disabled={!canUse}
          />
          <RunNow
            title={workflow.title || workflow.workflow_name}
            contract={{ inputs: workflow.inputs ?? {}, arbitrary_json: workflow.arbitrary_json }}
            disabled={!canUse}
            startWorkflowRunAction={startWorkflowRunAction.bind(
              null,
              { basePath: workspacePath, workspaceId },
              agentName,
              workflowName
            )}
          />
        </div>
      </div>
      <RouteTabs
        label="Workflow views"
        tabs={[
          { href: root, label: "Graph" },
          { href: `${root}/runs` as Route, label: "Runs" },
          { href: `${root}/triggers` as Route, label: "Triggers" },
          { href: `${root}/evaluations` as Route, label: "Evaluations" },
        ]}
      />
    </header>
  )
}

function HeaderSkeleton() {
  return (
    <div className="flex flex-col gap-3 px-4 pt-4 md:px-6 md:pt-6">
      <Skeleton className="h-5 w-72" />
      <Skeleton className="h-8 w-56" />
      <Skeleton className="h-9 w-80" />
    </div>
  )
}
