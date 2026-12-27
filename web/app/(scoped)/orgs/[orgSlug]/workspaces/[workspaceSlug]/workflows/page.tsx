import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import Link from "next/link"
import { notFound } from "next/navigation"
import { Suspense, type ReactNode } from "react"
import { Button } from "@/components/ui/button"
import { Lock, SquarePen } from "lucide-react"
import * as z from "zod"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { AgentAvatar } from "@/components/interior/agent-presence"
import { RoutedTableRow } from "@/components/routed-table-row"
import { runStatus, Status } from "@/components/status"
import { Skeleton } from "@/components/ui/skeleton"
import {
  RelativeDateTime,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { listAllAgentsCachedQuery } from "@/data/agent.queries"
import { listWorkspaceWorkflowsCachedQuery } from "@/data/workflow.queries"
import { resolveWorkspace } from "@/data/workspaces"
import { searchParamStringSchema } from "@/lib/search-params"
import { workflowPath, workflowRunPath } from "@/lib/workflow-routes"
import { AgentFilter } from "@/features/workflows/agent-filter"
import { changeLabel } from "@/features/workflows/publication"

export const metadata: Metadata = { title: "Workflows" }

const searchSchema = z.object({ agent_name: searchParamStringSchema })

type Props = PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows">

export default function WorkflowsPage(props: Props) {
  return (
    <div className="flex min-w-0 flex-1 flex-col">
      <AdministrationPageHeader title="Workflows" />
      <Suspense fallback={<WorkflowsSkeleton />}>
        <Workflows {...props} />
      </Suspense>
    </div>
  )
}

async function Workflows({ params, searchParams }: Props) {
  const [{ orgSlug, workspaceSlug }, search] = await Promise.all([params, searchParams])
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready" || scope.workspace.type === "coding") notFound()
  const workspaceId = scope.workspace.id
  const workspacePath =
    `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}` as const
  const { agent_name } = searchSchema.parse(search)
  const [agents, result] = await Promise.all([
    listAllAgentsCachedQuery(workspaceId),
    listWorkspaceWorkflowsCachedQuery(workspaceId, { agent_name }),
  ])
  if (agents.error) return <RequestError title="Could not load agents" error={agents.error} />
  if (result.error) return <RequestError title="Could not load workflows" error={result.error} />
  const appearances = new Map(agents.agents.map((agent) => [agent.name, agent.appearance]))
  const empty = agent_name
    ? {
        title: `${agent_name} has no workflows`,
        description: "Ask this agent to turn a recurring task into a workflow, or show all agents.",
      }
    : {
        title: "No workflows yet",
        description: "Try asking an agent to turn a weekly report into a workflow.",
      }

  return (
    <>
      <RememberRoute />
      <Toolbar>
        <AgentFilter agents={agents.agents} selected={agent_name} />
        <span className="text-xs whitespace-nowrap text-muted-foreground tabular-nums">
          {result.workflows.length === 1 ? "1 workflow" : `${result.workflows.length} workflows`}
        </span>
      </Toolbar>
      {result.workflows.length ? (
        <WorkflowsTable>
          {result.workflows.map(
            ({ agent_name: agentName, workflow, last_run: lastRun, next_run_at: nextRunAt }) => {
              const title = workflow.title || workflow.workflow_name
              const change = workflow.publication && changeLabel(workflow.publication)
              return (
                <RoutedTableRow
                  key={`${agentName}/${workflow.workflow_name}`}
                  href={workflowPath(workspacePath, agentName, workflow.workflow_name)}
                >
                  <TableCell>
                    <span className="flex min-w-0 items-center gap-1.5">
                      <Tooltip>
                        <TooltipTrigger asChild>
                          <Link
                            href={workflowPath(workspacePath, agentName, workflow.workflow_name)}
                            className="truncate rounded-sm font-medium outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background"
                          >
                            {title}
                          </Link>
                        </TooltipTrigger>
                        {workflow.summary ? (
                          <TooltipContent side="bottom" align="start" className="max-w-md">
                            {workflow.summary}
                          </TooltipContent>
                        ) : null}
                      </Tooltip>
                      {workflow.lock.locked ? (
                        <Lock
                          aria-label="Locked"
                          className="size-3.5 shrink-0 text-muted-foreground"
                        />
                      ) : null}
                      {change ? (
                        <span className="shrink-0 text-xs text-muted-foreground">{change}</span>
                      ) : null}
                    </span>
                  </TableCell>
                  <TableCell className="hidden md:table-cell">
                    <span className="flex min-w-0 items-center gap-2" title={agentName}>
                      <AgentAvatar appearance={appearances.get(agentName)} />
                      <span className="truncate">{agentName}</span>
                    </span>
                  </TableCell>
                  <TableCell>
                    {lastRun ? (
                      <span className="flex min-w-0 items-center gap-2">
                        <Link
                          href={workflowRunPath(
                            workspacePath,
                            agentName,
                            workflow.workflow_name,
                            lastRun.name
                          )}
                          className="inline-flex rounded-sm outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background"
                        >
                          <Status {...runStatus(lastRun)} />
                        </Link>
                        <RelativeDateTime
                          value={lastRun.started_at ?? lastRun.created_at}
                          className="hidden truncate text-xs sm:inline"
                        />
                      </span>
                    ) : (
                      <span className="text-xs text-muted-foreground">Never run</span>
                    )}
                  </TableCell>
                  <TableCell className="hidden lg:table-cell">
                    {nextRunAt ? (
                      <RelativeDateTime value={nextRunAt} className="text-xs" />
                    ) : (
                      <span className="text-xs text-muted-foreground">Not scheduled</span>
                    )}
                  </TableCell>
                </RoutedTableRow>
              )
            }
          )}
        </WorkflowsTable>
      ) : (
        <AdministrationState
          kind="empty"
          {...empty}
          actions={
            agents.agents.some(
              (agent) => agent.capabilities.use && (!agent_name || agent.name === agent_name)
            ) ? (
              <Button asChild>
                <Link
                  prefetch={false}
                  href={{
                    pathname: `${workspacePath}/sessions/new`,
                    query: agent_name ? { agent: agent_name } : undefined,
                  }}
                >
                  <SquarePen />
                  Start a chat
                </Link>
              </Button>
            ) : undefined
          }
        />
      )}
    </>
  )
}

function Toolbar({ children }: { children: ReactNode }) {
  return (
    <div className="mt-4 flex items-center justify-between gap-4 border-t px-4 py-2 md:px-6">
      {children}
    </div>
  )
}

function WorkflowsTable({ children }: { children: ReactNode }) {
  return (
    <Table aria-label="Workflows" className="w-full table-fixed">
      <colgroup>
        <col />
        <col className="hidden w-44 md:table-column" />
        <col className="w-28 sm:w-48" />
        <col className="hidden w-36 lg:table-column" />
      </colgroup>
      <TableHeader>
        <TableRow>
          <TableHead>Workflow</TableHead>
          <TableHead className="hidden md:table-cell">Agent</TableHead>
          <TableHead>Last run</TableHead>
          <TableHead className="hidden lg:table-cell">Next run</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>{children}</TableBody>
    </Table>
  )
}

function WorkflowsSkeleton() {
  return (
    <div role="status" aria-label="Loading workflows">
      <Toolbar>
        <Skeleton className="h-8 w-full rounded-md sm:w-64" />
        <Skeleton className="h-3 w-16 shrink-0" />
      </Toolbar>
      <WorkflowsTable>
        {Array.from({ length: 6 }, (_, index) => (
          <TableRow key={index} aria-hidden>
            <TableCell>
              <Skeleton className="h-4 w-48 max-w-full" />
            </TableCell>
            <TableCell className="hidden md:table-cell">
              <div className="flex min-w-0 items-center gap-2">
                <Skeleton className="size-4 rounded-full" />
                <Skeleton className="h-4 w-24" />
              </div>
            </TableCell>
            <TableCell>
              <div className="flex min-w-0 items-center gap-2">
                <Skeleton className="h-4 w-20" />
                <Skeleton className="hidden h-3 w-16 sm:block" />
              </div>
            </TableCell>
            <TableCell className="hidden lg:table-cell">
              <Skeleton className="h-4 w-16" />
            </TableCell>
          </TableRow>
        ))}
      </WorkflowsTable>
    </div>
  )
}
