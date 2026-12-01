import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import * as z from "zod"
import { AdministrationLoadingState } from "@/components/administration"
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
import { TriggersFilters } from "../../../triggers/triggers-filters"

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
    <Suspense fallback={<AdministrationLoadingState />}>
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
  const actionScope: WorkflowActionScope = {
    basePath: `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`,
    workspaceId: scope.workspace.id,
  }
  const { type, page_token, sort_by, sort_order } = searchSchema.parse(search)

  return (
    <div className="flex flex-col border-t">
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
      <TriggerList
        actionScope={actionScope}
        agentName={agentName}
        workflowName={workflowName}
        type={type}
        pageToken={page_token}
        sortBy={sort_by}
        sortOrder={sort_order}
      />
    </div>
  )
}
