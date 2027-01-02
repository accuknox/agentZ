import { RequestError } from "@/components/request-error"
import { missingRoute } from "@/data/route-memory"
import type { Metadata, Route } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import {
  AdministrationPageHeader,
  AdministrationPageHeaderSkeleton,
} from "@/components/administration"
import { RouteTabs } from "@/components/route-tabs"
import { Skeleton } from "@/components/ui/skeleton"
import { RelativeDateTime } from "@/components/ui/table"
import { listAgentsCachedQuery } from "@/data/agent.queries"
import { startWorkflowRunAction } from "@/features/workflows/runs/actions"
import { listWorkflowRunsCachedQuery } from "@/data/workflow-run.queries"
import { listWorkflowSchedulesCachedQuery } from "@/data/workflow-schedule.queries"
import { getWorkflowCachedQuery } from "@/data/workflow.queries"
import { resolveWorkspace } from "@/data/workspaces"
import { workflowPath } from "@/lib/workflow-routes"
import { LastRun } from "@/features/workflows/last-run"
import { Publication, runnable } from "@/features/workflows/publication"
import { RunNow } from "@/features/workflows/run-now"
import { WorkflowActions } from "@/features/workflows/workflow-actions"
import { WorkflowBreadcrumb } from "@/features/workflows/workflow-breadcrumb"
import { WorkflowLock } from "@/features/workflows/workflow-lock"

type Props =
  LayoutProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows/[agentName]/[workflowName]">

export async function generateMetadata({ params }: Props): Promise<Metadata> {
  const { workflowName } = await params
  return { title: { default: workflowName, template: `${workflowName} - %s | AgentZ` } }
}

const actionsPlaceholder = (
  <WorkflowActions>
    <Skeleton className="size-8 rounded-lg" />
    <Skeleton className="h-7 w-22 rounded-lg" />
  </WorkflowActions>
)

export default function WorkflowLayout({ children, params }: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col">
      <Suspense
        fallback={
          <AdministrationPageHeaderSkeleton
            actions={actionsPlaceholder}
            breadcrumb
            description
            meta
            tabs={<Skeleton className="h-8 w-80 max-w-full rounded-lg" />}
          />
        }
      >
        <Header params={params} />
      </Suspense>
      <div className="mt-3 flex min-h-0 min-w-0 flex-1 flex-col">{children}</div>
    </div>
  )
}

/** The page body reports a failed workflow lookup, so this header only drops what needs it. */
async function Header({ params }: Pick<Props, "params">) {
  const { orgSlug, workspaceSlug, agentName, workflowName } = await params
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready" || scope.workspace.type === "coding") notFound()
  const workspacePath =
    `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}` as const
  const root = workflowPath(workspacePath, agentName, workflowName)
  const parents = [
    { href: workspacePath, label: scope.workspace.name },
    { href: `${workspacePath}/workflows` as const, label: "Workflows" },
    {
      href: `${workspacePath}/workflows?agent_name=${encodeURIComponent(agentName)}` as const,
      label: agentName,
    },
  ]
  const crumb = <WorkflowBreadcrumb root={root} workflowName={workflowName} />
  const tabs = (
    <RouteTabs
      label="Workflow views"
      tabs={[
        { href: root, label: "Graph" },
        { href: `${root}/runs` as Route, label: "Runs" },
        { href: `${root}/triggers` as Route, label: "Triggers" },
        { href: `${root}/evaluations` as Route, label: "Evaluations" },
      ]}
    />
  )
  const workspaceId = scope.workspace.id
  const [result, agents, runs, schedules] = await Promise.all([
    getWorkflowCachedQuery(agentName, workflowName, workspaceId),
    listAgentsCachedQuery({ agent_name: [agentName], limit: 1 }, workspaceId),
    listWorkflowRunsCachedQuery(agentName, workflowName, workspaceId, { limit: 1 }),
    listWorkflowSchedulesCachedQuery(agentName, workflowName, workspaceId, { limit: 200 }),
  ])
  // The gateway answers forbidden for an agent the caller cannot see, including one that doesn't exist.
  if (result.error?.code === "not_found" || result.error?.code === "forbidden")
    return missingRoute()
  if (result.error)
    return (
      <AdministrationPageHeader crumb={crumb} parents={parents} tabs={tabs} title={workflowName} />
    )
  const { workflow } = result
  const title = workflow.title || workflow.workflow_name
  const canUse = agents.agents?.[0]?.capabilities.use ?? false
  const nextRunAt = schedules.workflowSchedules
    ?.flatMap((schedule) => schedule.next_run_at ?? [])
    .sort()
    .at(0)

  return (
    <AdministrationPageHeader
      actions={
        <WorkflowActions>
          <WorkflowLock
            agentName={agentName}
            workflowName={workflowName}
            lock={workflow.lock}
            workspaceId={workspaceId}
            disabled={!canUse}
          />
          <RunNow
            title={title}
            contract={{ inputs: workflow.inputs ?? {}, arbitrary_json: workflow.arbitrary_json }}
            disabled={!canUse || !runnable(workflow.publication)}
            startWorkflowRunAction={startWorkflowRunAction.bind(
              null,
              { basePath: workspacePath, workspaceId },
              agentName,
              workflowName
            )}
          />
        </WorkflowActions>
      }
      crumb={crumb}
      parents={parents}
      description={
        workflow.summary && (
          <span className="block max-w-4xl wrap-break-word whitespace-pre-line">
            {workflow.summary}
          </span>
        )
      }
      meta={
        <>
          {runs.workflowRuns ? (
            <LastRun
              run={runs.workflowRuns[0]}
              workspacePath={workspacePath}
              agentName={agentName}
              workflowName={workflowName}
              workspaceId={workspaceId}
            />
          ) : null}
          {nextRunAt ? (
            <span className="flex items-center gap-1.5">
              <span className="text-muted-foreground">Next run</span>
              <RelativeDateTime value={nextRunAt} />
            </span>
          ) : null}
          {workflow.publication ? <Publication publication={workflow.publication} /> : null}
        </>
      }
      tabs={tabs}
      title={title}
    />
  )
}
