import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import * as z from "zod"
import type { WorkflowActionScope } from "@/data/types"
import {
  createWorkflowScheduleFormAction,
  getWorkflowInputContractAction,
} from "@/data/workflow-schedule.actions"
import { getWorkspaceScope } from "@/data/workspaces"
import { zSortOrderQuery, zWorkflowScheduleSortByQuery } from "@/lib/gateway/client/zod.gen"
import { searchParamStringSchema } from "@/lib/search-params"
import { NewScheduleButton } from "../../../triggers/new-schedule-button"
import { scheduleWorkflows, TriggerList, triggerTypes } from "../../../triggers/trigger-list"
import { TriggersFilters, TriggersFiltersSkeleton } from "../../../triggers/triggers-filters"
import { ScheduleTriggersTableSkeleton } from "../../../triggers/triggers-table"
import { WebhookTriggersTableSkeleton } from "../../../triggers/webhook-triggers-table"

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
        <div role="status" aria-label="Loading triggers">
          <TriggersFiltersSkeleton scoped />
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
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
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
            <NewScheduleButton
              agentName={agentName}
              createWorkflowScheduleAction={createWorkflowScheduleFormAction.bind(
                null,
                actionScope
              )}
              getWorkflowInputContractAction={getWorkflowInputContractAction.bind(
                null,
                actionScope
              )}
              workflows={await scheduleWorkflows(agentName, workflowName, actionScope.workspaceId)}
            />
          ) : null
        }
      />
      <Suspense
        fallback={
          <div role="status" aria-label="Loading triggers">
            {type === "webhook" ? (
              <WebhookTriggersTableSkeleton scoped />
            ) : (
              <ScheduleTriggersTableSkeleton scoped />
            )}
          </div>
        }
      >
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
