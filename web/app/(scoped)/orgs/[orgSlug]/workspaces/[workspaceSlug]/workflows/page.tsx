import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import Link from "next/link"
import { notFound } from "next/navigation"
import { Suspense, type ReactNode } from "react"
import { Lock } from "lucide-react"
import * as z from "zod"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import { AgentAvatar } from "@/components/interior/agent-presence"
import { RoutedTableRow } from "@/components/routed-table-row"
import { Status, statuses } from "@/components/status"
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
import { listAllAgentsCachedQuery } from "@/data/agent.queries"
import { listWorkspaceWorkflowsCachedQuery } from "@/data/workflow.queries"
import { getWorkspaceScope } from "@/data/workspaces"
import { searchParamStringSchema } from "@/lib/search-params"
import { workflowPath, workflowRunPath } from "@/lib/workflow-routes"
import { AgentFilter } from "./agent-filter"

export const metadata: Metadata = { title: "Workflows" }

const searchSchema = z.object({ agent_name: searchParamStringSchema })

type Props = PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows">

export default function WorkflowsPage(props: Props) {
  return (
    <main className="flex min-w-0 flex-1 flex-col">
      <AdministrationPageHeader title="Workflows" />
      <Suspense fallback={<WorkflowsSkeleton />}>
        <Workflows {...props} />
      </Suspense>
    </main>
  )
}

async function Workflows({ params, searchParams }: Props) {
  const [{ orgSlug, workspaceSlug }, search] = await Promise.all([params, searchParams])
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
  if (scope.kind === "error")
    return <RequestError title="Could not load this workspace" error={scope.error} />
  if (scope.kind !== "ready" || scope.workspace.type === "coding") notFound()
  const workspaceId = scope.workspace.id
  const workspacePath = `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`
  const { agent_name } = searchSchema.parse(search)
  const [agents, result] = await Promise.all([
    listAllAgentsCachedQuery(workspaceId),
    listWorkspaceWorkflowsCachedQuery(workspaceId),
  ])
  if (agents.error) return <RequestError title="Could not load agents" error={agents.error} />
  if (result.error) return <RequestError title="Could not load workflows" error={result.error} />
  const appearances = new Map(agents.agents.map((agent) => [agent.name, agent.appearance]))
  const rows = result.workflows.filter((row) => !agent_name || row.agent_name === agent_name)

  return (
    <>
      <RememberRoute />
      <Toolbar>
        <AgentFilter agents={agents.agents} selected={agent_name} />
        <span className="text-xs whitespace-nowrap text-muted-foreground tabular-nums">
          {rows.length === 1 ? "1 workflow" : `${rows.length} workflows`}
        </span>
      </Toolbar>
      {rows.length ? (
        <WorkflowsTable>
          {rows.map(({ agent_name: agentName, workflow, last_run: lastRun }) => {
            const title = workflow.title || workflow.workflow_name
            return (
              <RoutedTableRow
                key={`${agentName}/${workflow.workflow_name}`}
                aria-label={`Open workflow ${title}`}
                href={workflowPath(workspacePath, agentName, workflow.workflow_name)}
              >
                <TableCell>
                  <div className="flex min-w-0 items-center gap-3">
                    <span className="flex max-w-full min-w-0 shrink-0 items-center gap-1.5 md:max-w-[60%]">
                      <span className="truncate font-medium" title={title}>
                        {title}
                      </span>
                      {workflow.lock.locked ? (
                        <Lock
                          aria-label="Locked"
                          className="size-3.5 shrink-0 text-muted-foreground"
                        />
                      ) : null}
                    </span>
                    {workflow.summary ? (
                      <span
                        className="hidden min-w-0 flex-1 truncate text-muted-foreground md:block"
                        title={workflow.summary}
                      >
                        {workflow.summary}
                      </span>
                    ) : null}
                  </div>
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
                        className="inline-flex rounded-sm outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring"
                      >
                        <Status {...statuses.run[lastRun.status]} />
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
                <TableCell className="hidden text-right lg:table-cell">
                  <RelativeDateTime value={workflow.updated_at} className="text-xs" />
                </TableCell>
              </RoutedTableRow>
            )
          })}
        </WorkflowsTable>
      ) : agent_name ? (
        <AdministrationState
          kind="empty"
          title={`${agent_name} has no workflows`}
          description="Ask this agent in chat to create one, or show all agents."
        />
      ) : (
        <AdministrationState
          kind="empty"
          title="No workflows yet"
          description="Ask an agent in chat to create a workflow."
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
        <col className="hidden w-32 lg:table-column" />
      </colgroup>
      <TableHeader>
        <TableRow>
          <TableHead>Workflow</TableHead>
          <TableHead className="hidden md:table-cell">Agent</TableHead>
          <TableHead>Last run</TableHead>
          <TableHead className="hidden text-right lg:table-cell">Updated</TableHead>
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
        <Skeleton className="hidden h-3 w-16 sm:block" />
      </Toolbar>
      <WorkflowsTable>
        {Array.from({ length: 6 }, (_, index) => (
          <TableRow key={index} aria-hidden>
            <TableCell>
              <div className="flex items-center gap-3">
                <Skeleton className="h-4 w-48" />
                <Skeleton className="hidden h-4 w-80 md:block" />
              </div>
            </TableCell>
            <TableCell className="hidden md:table-cell">
              <Skeleton className="h-4 w-24" />
            </TableCell>
            <TableCell>
              <Skeleton className="h-4 w-20" />
            </TableCell>
            <TableCell className="hidden lg:table-cell">
              <Skeleton className="ml-auto h-4 w-16" />
            </TableCell>
          </TableRow>
        ))}
      </WorkflowsTable>
    </div>
  )
}
