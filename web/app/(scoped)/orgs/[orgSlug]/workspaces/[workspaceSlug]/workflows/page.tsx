import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import { Lock } from "lucide-react"
import * as z from "zod"
import {
  AdministrationLoadingState,
  AdministrationPageHeader,
  AdministrationState,
} from "@/components/administration"
import { AgentAvatar } from "@/components/interior/agent-presence"
import { RoutedTableRow } from "@/components/routed-table-row"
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
import { listWorkflowSummariesCachedQuery } from "@/data/workflow.queries"
import { getWorkspaceScope } from "@/data/workspaces"
import { searchParamStringSchema } from "@/lib/search-params"
import { workflowPath } from "@/lib/workflow-routes"
import { AgentFilter } from "./agent-filter"

export const metadata: Metadata = { title: "Workflows" }

const searchSchema = z.object({ agent_name: searchParamStringSchema })

type Props = PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows">

export default function WorkflowsPage(props: Props) {
  return (
    <main className="flex min-w-0 flex-1 flex-col">
      <AdministrationPageHeader title="Workflows" />
      <Suspense fallback={<AdministrationLoadingState />}>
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
  const agents = await listAllAgentsCachedQuery(workspaceId)
  if (agents.error) return <RequestError title="Could not load agents" error={agents.error} />
  const selected = agents.agents.filter((agent) => !agent_name || agent.name === agent_name)
  const lists = await Promise.all(
    selected.map((agent) => listWorkflowSummariesCachedQuery(agent.name, workspaceId))
  )
  // Agents the user may see but not use have no readable workflows.
  const failed = lists.find((list) => list.error && list.error.code !== "forbidden")?.error
  if (failed) return <RequestError title="Could not load workflows" error={failed} />
  const rows = selected.flatMap((agent, index) =>
    (lists[index]?.summaries ?? []).map((workflow) => ({ agent, workflow }))
  )

  return (
    <>
      <RememberRoute />
      <div className="mt-4 border-y px-4 py-2 md:px-6">
        <AgentFilter agents={agents.agents} selected={agent_name} />
      </div>
      {rows.length ? (
        <Table aria-label="Workflows">
          <TableHeader>
            <TableRow>
              <TableHead>Workflow</TableHead>
              <TableHead>Agent</TableHead>
              <TableHead className="hidden md:table-cell">Updated</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map(({ agent, workflow }) => (
              <RoutedTableRow
                key={`${agent.name}/${workflow.workflow_name}`}
                aria-label={`Open workflow ${workflow.workflow_name}`}
                href={workflowPath(workspacePath, agent.name, workflow.workflow_name)}
              >
                <TableCell className="max-w-xl">
                  <div className="flex min-w-0 items-center gap-1.5 font-medium">
                    <span className="truncate">{workflow.title || workflow.workflow_name}</span>
                    {workflow.lock.locked ? (
                      <Lock
                        aria-label="Locked"
                        className="size-3.5 shrink-0 text-muted-foreground"
                      />
                    ) : null}
                  </div>
                  {workflow.summary ? (
                    <p className="truncate text-xs text-muted-foreground">{workflow.summary}</p>
                  ) : null}
                </TableCell>
                <TableCell>
                  <span className="flex items-center gap-2">
                    <AgentAvatar appearance={agent.appearance} />
                    {agent.name}
                  </span>
                </TableCell>
                <TableCell className="hidden md:table-cell">
                  <RelativeDateTime value={workflow.updated_at} />
                </TableCell>
              </RoutedTableRow>
            ))}
          </TableBody>
        </Table>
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
