import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import * as z from "zod"
import { Skeleton } from "@/components/ui/skeleton"
import type { WorkflowActionScope } from "@/data/types"
import { createWorkflowScheduleFormAction } from "@/features/workflows/triggers/actions"
import { resolveWorkspace } from "@/data/workspaces"
import { zSortOrderQuery, zWorkflowScheduleSortByQuery } from "@/lib/gateway/client/zod.gen"
import { searchParamStringSchema } from "@/lib/search-params"
import { NewScheduleButton } from "@/features/workflows/triggers/new-schedule-button"
import {
  scheduleWorkflows,
  TriggerList,
  TriggerListSkeleton,
  triggerTypes,
} from "@/features/workflows/triggers/trigger-list"
import {
  TriggersFilters,
  TriggersFiltersSkeleton,
} from "@/features/workflows/triggers/triggers-filters"

export const metadata: Metadata = { title: "Triggers" }

const searchSchema = z.object({
  type: searchParamStringSchema.pipe(z.enum(triggerTypes).catch("schedule")),
  page_token: searchParamStringSchema,
  sort_by: searchParamStringSchema.pipe(
    zWorkflowScheduleSortByQuery.exclude(["workflow_name"]).default("created_at")
  ),
  sort_order: searchParamStringSchema.pipe(zSortOrderQuery.unwrap().default("desc")),
})

type Props =
  PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows/[agentName]/[workflowName]/triggers">

export default function WorkflowTriggersPage(props: Props) {
  return (
    <Suspense
      fallback={
        <div className="flex flex-col">
          <TriggersFiltersSkeleton scoped />
          <TriggerListSkeleton type="schedule" scoped />
        </div>
      }
    >
      <Triggers {...props} />
    </Suspense>
  )
}

async function Triggers({ params, searchParams }: Props) {
  const [{ orgSlug, workspaceSlug, agentName, workflowName }, search] = await Promise.all([
    params,
    searchParams,
  ])
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind !== "ready") notFound()
  const parsed = searchSchema.safeParse(search)
  if (!parsed.success)
    return (
      <RequestError
        resetFilters
        title="Invalid trigger sorting"
        description="Choose a supported sort field and order."
      />
    )
  const { type, page_token, sort_by, sort_order } = parsed.data
  const actionScope: WorkflowActionScope = {
    basePath: `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`,
    workspaceId: scope.workspace.id,
  }

  return (
    <div className="flex flex-col">
      <RememberRoute />
      <TriggersFilters
        selectedType={type}
        actions={
          type === "schedule" ? (
            <Suspense fallback={<Skeleton className="h-8 w-32 rounded-lg" />}>
              <NewSchedule
                actionScope={actionScope}
                agentName={agentName}
                workflowName={workflowName}
              />
            </Suspense>
          ) : null
        }
      />
      <Suspense fallback={<TriggerListSkeleton type={type} scoped />}>
        <TriggerList
          actionScope={actionScope}
          agentName={agentName}
          workflowName={workflowName}
          type={type}
          pageToken={page_token}
          sortBy={sort_by}
          sortOrder={sort_order}
        />
      </Suspense>
    </div>
  )
}

async function NewSchedule({
  actionScope,
  agentName,
  workflowName,
}: {
  actionScope: WorkflowActionScope
  agentName: string
  workflowName: string
}) {
  return (
    <NewScheduleButton
      agentName={agentName}
      createWorkflowScheduleAction={createWorkflowScheduleFormAction.bind(null, actionScope)}
      workspaceId={actionScope.workspaceId}
      workflows={await scheduleWorkflows(agentName, workflowName, actionScope.workspaceId)}
    />
  )
}
