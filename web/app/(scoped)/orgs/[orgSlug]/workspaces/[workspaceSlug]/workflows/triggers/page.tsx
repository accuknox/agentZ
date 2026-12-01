import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import { AdministrationLoadingState, AdministrationPageHeader } from "@/components/administration"
import * as z from "zod"
import { Skeleton } from "@/components/ui/skeleton"
import {
  createWorkflowScheduleFormAction,
  getWorkflowInputContractAction,
} from "@/data/workflow-schedule.actions"
import { resolvePageSelection, type ResolvedPageSelection } from "@/data/page-selection"
import { RememberPageSelection } from "@/components/page-selection"
import type { WorkflowActionScope } from "@/data/types"
import { getWorkspaceScope } from "@/data/workspaces"
import { NewScheduleButton } from "./new-schedule-button"
import { TriggersFilters } from "./triggers-filters"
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

type ResolvedSearchParams = z.output<typeof workflowTriggersSearchParamsSchema>

export default function TriggersPage(
  props: PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows/triggers">
) {
  return (
    <Suspense fallback={<AdministrationLoadingState />}>
      <WorkspaceTriggers {...props} />
    </Suspense>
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
  if (workspace.kind !== "ready" || workspace.workspace.type === "coding") {
    notFound()
  }
  const parsed = workflowTriggersSearchParamsSchema.parse(search)
  const selection = resolvePageSelection(workspace, "workflows/triggers", parsed)
  const actionScope: WorkflowActionScope = {
    basePath: `/orgs/${workspace.scope.organization.slug}/workspaces/${workspace.workspace.slug}`,
    workspaceId: workspace.workspace.id,
  }

  return (
    <main className="flex min-w-0 flex-1 flex-col gap-0 p-0">
      <AdministrationPageHeader
        actions={
          <Suspense fallback={<Skeleton className="h-9 w-44 rounded-md" />}>
            <HeaderAction actionScope={actionScope} selection={selection} />
          </Suspense>
        }
        title="Triggers"
      />
      <Suspense fallback={<FiltersSkeleton />}>
        <Filters selection={selection} />
      </Suspense>
      <Suspense fallback={<TableSkeleton />}>
        <Triggers actionScope={actionScope} searchParams={parsed} selection={selection} />
      </Suspense>
    </main>
  )
}

async function Filters({ selection }: { selection: Promise<ResolvedPageSelection> }) {
  const state = await selection
  if (state.error)
    return (
      <>
        <RememberPageSelection {...state} />
        <RequestError title="Could not load workflow triggers" error={state.error} />
      </>
    )
  return (
    <>
      <RememberRoute />
      <RememberPageSelection {...state} />
      <TriggersFilters
        agents={state.agents}
        selectedAgentName={state.selected.agent_name}
        selectedType={state.selected.type ?? "schedule"}
      />
    </>
  )
}

async function Triggers({
  actionScope,
  searchParams,
  selection,
}: {
  actionScope: WorkflowActionScope
  searchParams: ResolvedSearchParams
  selection: Promise<ResolvedPageSelection>
}) {
  const { selected, requested, error } = await selection
  if (error) return <RequestError title="Could not load workflow triggers" error={error} />
  if (!selected.agent_name) return <EmptyState message="No agents available" />
  return (
    <TriggerList
      actionScope={actionScope}
      agentName={selected.agent_name}
      type={selected.type === "webhook" ? "webhook" : "schedule"}
      pageToken={
        selected.agent_name === requested.agent_name && selected.type === requested.type
          ? searchParams.page_token
          : undefined
      }
      sortBy={searchParams.sort_by}
      sortOrder={searchParams.sort_order}
    />
  )
}

async function HeaderAction({
  actionScope,
  selection,
}: {
  actionScope: WorkflowActionScope
  selection: Promise<ResolvedPageSelection>
}) {
  const { selected, error } = await selection
  if (error || !selected.agent_name || selected.type === "webhook") return null

  return (
    <NewScheduleButton
      key={selected.agent_name}
      agentName={selected.agent_name}
      createWorkflowScheduleAction={createWorkflowScheduleFormAction.bind(null, actionScope)}
      getWorkflowInputContractAction={getWorkflowInputContractAction.bind(null, actionScope)}
      workflows={await scheduleWorkflows(selected.agent_name, undefined, actionScope.workspaceId)}
    />
  )
}

function FiltersSkeleton() {
  return (
    <div className="border-b bg-background px-4 py-2 sm:px-6">
      <div className="flex min-h-14 flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <div className="flex flex-col gap-2 sm:flex-row sm:items-center">
          <Skeleton className="h-8 w-full min-w-0 rounded-md sm:w-64 sm:min-w-52" />
          <Skeleton className="h-8 w-full min-w-0 rounded-md sm:w-44 sm:min-w-40" />
        </div>
      </div>
    </div>
  )
}

function TableSkeleton() {
  return (
    <div className="flex flex-1 flex-col gap-4 p-4">
      <Skeleton className="h-8 w-full rounded-md" />
      <Skeleton className="h-8 w-full rounded-md" />
      <Skeleton className="h-8 w-full rounded-md" />
      <Skeleton className="h-8 w-full rounded-md" />
      <Skeleton className="h-8 w-full rounded-md" />
    </div>
  )
}

function EmptyState({ message }: { message: string }) {
  return (
    <div className="flex h-48 items-center justify-center text-sm text-muted-foreground">
      {message}
    </div>
  )
}
