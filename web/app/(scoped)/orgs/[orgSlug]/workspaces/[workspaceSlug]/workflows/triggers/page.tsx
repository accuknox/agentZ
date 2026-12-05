import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import { AdministrationPageHeader, AdministrationState } from "@/components/administration"
import * as z from "zod"
import { Skeleton } from "@/components/ui/skeleton"
import {
  createWorkflowScheduleFormAction,
  getWorkflowInputContractAction,
} from "@/data/workflow-schedule.actions"
import { resolvePageSelection } from "@/data/page-selection"
import { RememberPageSelection } from "@/components/page-selection"
import type { WorkflowActionScope } from "@/data/types"
import { getWorkspaceScope } from "@/data/workspaces"
import { NewScheduleButton } from "./new-schedule-button"
import { TriggersFilters, TriggersFiltersSkeleton } from "./triggers-filters"
import { ScheduleTriggersTableSkeleton } from "./triggers-table"
import { WebhookTriggersTableSkeleton } from "./webhook-triggers-table"
import { scheduleWorkflows, TriggerList } from "./trigger-list"
import { zSortOrderQuery, zWorkflowScheduleSortByQuery } from "@/lib/gateway/client/zod.gen"
import { searchParamStringSchema } from "@/lib/search-params"

export const metadata: Metadata = {
  title: "Workflow Triggers",
}

const workflowTriggersSearchParamsSchema = z.object({
  agent_name: searchParamStringSchema,
  type: searchParamStringSchema,
  page_token: searchParamStringSchema,
  sort_by: searchParamStringSchema.pipe(zWorkflowScheduleSortByQuery.default("created_at")),
  sort_order: searchParamStringSchema.pipe(zSortOrderQuery.unwrap().default("desc")),
})

export default function TriggersPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows/triggers">
) {
  return (
    <div className="flex min-w-0 flex-1 flex-col">
      <Suspense
        fallback={
          <>
            <AdministrationPageHeader title="Triggers" />
            <div className="mt-4" role="status" aria-label="Loading triggers">
              <TriggersFiltersSkeleton scoped={false} />
            </div>
          </>
        }
      >
        <WorkspaceTriggers {...props} />
      </Suspense>
    </div>
  )
}

async function WorkspaceTriggers({
  params,
  searchParams,
}: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows/triggers">) {
  const [route, search] = await Promise.all([params, searchParams])
  const workspace = await getWorkspaceScope(route.orgSlug, route.workspaceSlug)
  if (workspace.kind === "error")
    return <RequestError title="Could not load this workspace" error={workspace.error} />
  if (workspace.kind !== "ready" || workspace.workspace.type === "coding") notFound()
  const parsed = workflowTriggersSearchParamsSchema.safeParse(search)
  if (!parsed.success)
    return (
      <>
        <AdministrationPageHeader title="Triggers" />
        <RequestError
          resetFilters
          title="Invalid trigger sorting"
          description="Choose a supported sort field and order."
        />
      </>
    )
  const selection = await resolvePageSelection(workspace, "workflows/triggers", parsed.data)
  const { selected, requested, error } = selection
  const agentName = error ? undefined : selected.agent_name
  const type = selected.type === "webhook" ? "webhook" : "schedule"
  const actionScope: WorkflowActionScope = {
    basePath: `/orgs/${workspace.scope.organization.slug}/workspaces/${workspace.workspace.slug}`,
    workspaceId: workspace.workspace.id,
  }

  let body = (
    <AdministrationState
      kind="empty"
      title="No agents available"
      description="Triggers start an agent's workflows. Create an agent and a workflow first."
    />
  )
  if (error) {
    body = <RequestError title="Could not load workflow triggers" error={error} />
  } else if (agentName) {
    body = (
      <Suspense
        fallback={
          <div role="status" aria-label="Loading triggers">
            {type === "webhook" ? (
              <WebhookTriggersTableSkeleton scoped={false} />
            ) : (
              <ScheduleTriggersTableSkeleton scoped={false} />
            )}
          </div>
        }
      >
        <TriggerList
          actionScope={actionScope}
          agentName={agentName}
          type={type}
          pageToken={
            selected.agent_name === requested.agent_name && selected.type === requested.type
              ? parsed.data.page_token
              : undefined
          }
          sortBy={parsed.data.sort_by}
          sortOrder={parsed.data.sort_order}
        />
      </Suspense>
    )
  }

  return (
    <>
      <AdministrationPageHeader
        actions={
          agentName && type === "schedule" ? (
            <Suspense fallback={<Skeleton className="h-8 w-32 rounded-md" />}>
              <NewSchedule actionScope={actionScope} agentName={agentName} />
            </Suspense>
          ) : undefined
        }
        title="Triggers"
      />
      <div className="mt-4 flex flex-col">
        {error ? null : <RememberRoute />}
        <RememberPageSelection {...selection} />
        <TriggersFilters
          agents={error ? [] : selection.agents}
          selectedAgentName={selected.agent_name}
          selectedType={type}
        />
        {body}
      </div>
    </>
  )
}

async function NewSchedule({
  actionScope,
  agentName,
}: {
  actionScope: WorkflowActionScope
  agentName: string
}) {
  return (
    <NewScheduleButton
      key={agentName}
      agentName={agentName}
      createWorkflowScheduleAction={createWorkflowScheduleFormAction.bind(null, actionScope)}
      getWorkflowInputContractAction={getWorkflowInputContractAction.bind(null, actionScope)}
      workflows={await scheduleWorkflows(agentName, undefined, actionScope.workspaceId)}
    />
  )
}
