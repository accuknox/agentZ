import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import * as z from "zod"
import { AdministrationLoadingState } from "@/components/administration"
import { listWebhookAPIKeyDisplaysCachedQuery } from "@/data/api-key.queries"
import type { WorkflowActionScope } from "@/data/types"
import { triggerWorkflowRunAction } from "@/data/workflow-run.actions"
import {
  createWorkflowScheduleFormAction,
  deleteWorkflowScheduleFormAction,
  getWorkflowInputContractAction,
  updateWorkflowScheduleFormAction,
} from "@/data/workflow-schedule.actions"
import { listWorkflowSchedulesCachedQuery } from "@/data/workflow-schedule.queries"
import { listWorkflowWebhookTriggersCachedQuery } from "@/data/workflow-trigger.queries"
import { getWorkflowCachedQuery } from "@/data/workflow.queries"
import { getWorkspaceScope } from "@/data/workspaces"
import { zSortOrderQuery, zWorkflowScheduleSortByQuery } from "@/lib/gateway/client/zod.gen"
import { searchParamStringSchema } from "@/lib/search-params"
import { NewScheduleButton } from "../../../triggers/new-schedule-button"
import { ScheduleTriggersTable } from "../../../triggers/triggers-table"
import { WebhookTriggersTable } from "../../../triggers/webhook-triggers-table"

export const metadata: Metadata = { title: "Triggers" }

const searchSchema = z.object({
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
  const { page_token, sort_by, sort_order } = searchSchema.parse(search)
  const [workflow, schedules, webhooks, keys] = await Promise.all([
    getWorkflowCachedQuery(agentName, workflowName, actionScope.workspaceId),
    listWorkflowSchedulesCachedQuery(agentName, workflowName, actionScope.workspaceId, {
      limit: 50,
      page_token,
      sort_by,
      sort_order,
    }),
    listWorkflowWebhookTriggersCachedQuery(agentName, actionScope.workspaceId, { limit: 200 }),
    listWebhookAPIKeyDisplaysCachedQuery(actionScope.workspaceId),
  ])
  if (workflow.error) return <RequestError title="Could not load workflow" error={workflow.error} />
  if (schedules.error)
    return <RequestError title="Could not load schedules" error={schedules.error} />
  if (webhooks.error)
    return <RequestError title="Could not load webhook triggers" error={webhooks.error} />

  return (
    <div className="flex flex-col gap-2 border-t pt-4">
      <RememberRoute />
      <section aria-labelledby="schedules" className="flex flex-col gap-2">
        <div className="flex items-center justify-between gap-4 px-4 md:px-6">
          <h2 id="schedules" className="text-sm font-medium">
            Schedules
          </h2>
          <NewScheduleButton
            agentName={agentName}
            createWorkflowScheduleAction={createWorkflowScheduleFormAction.bind(null, actionScope)}
            getWorkflowInputContractAction={getWorkflowInputContractAction.bind(null, actionScope)}
            workflows={[workflow.workflow]}
          />
        </div>
        <ScheduleTriggersTable
          agentName={agentName}
          basePath={actionScope.basePath}
          deleteWorkflowScheduleAction={deleteWorkflowScheduleFormAction.bind(null, actionScope)}
          getWorkflowInputContractAction={getWorkflowInputContractAction.bind(null, actionScope)}
          hasNextPage={schedules.hasNextPage}
          nextPageToken={schedules.nextPageToken}
          sortBy={sort_by}
          sortOrder={sort_order}
          triggerWorkflowRunAction={triggerWorkflowRunAction.bind(null, actionScope)}
          updateWorkflowScheduleAction={updateWorkflowScheduleFormAction.bind(null, actionScope)}
          workflowSchedules={schedules.workflowSchedules}
          workflows={[workflow.workflow]}
        />
      </section>
      <section aria-labelledby="webhooks" className="flex flex-col gap-2 pt-4">
        <h2 id="webhooks" className="px-4 text-sm font-medium md:px-6">
          Webhooks
        </h2>
        <WebhookTriggersTable
          agentName={agentName}
          basePath={actionScope.basePath}
          hasNextPage={false}
          nextPageToken=""
          rows={webhooks.webhookTriggers
            .filter((trigger) => trigger.workflow_name === workflowName)
            .map((trigger) => ({
              apiKeyID: trigger.api_key_id,
              apiKeyDisplay: keys[trigger.api_key_id]?.display || "Deleted key",
              apiKeyName: keys[trigger.api_key_id]?.name,
              deleted: !keys[trigger.api_key_id],
              lastTriggeredAt: trigger.last_triggered_at,
              workflowName: trigger.workflow_name,
            }))}
        />
      </section>
    </div>
  )
}
