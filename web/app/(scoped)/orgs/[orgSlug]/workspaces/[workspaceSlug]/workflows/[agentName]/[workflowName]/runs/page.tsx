import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import * as z from "zod"
import { Skeleton } from "@/components/ui/skeleton"
import { listWebhookAPIKeyDisplaysCachedQuery } from "@/data/api-key.queries"
import { deleteWorkflowRunAction } from "@/data/workflow-run.actions"
import { listWorkflowRunsCachedQuery } from "@/data/workflow-run.queries"
import { listWorkflowSchedulesCachedQuery } from "@/data/workflow-schedule.queries"
import { listWorkflowWebhookTriggersCachedQuery } from "@/data/workflow-trigger.queries"
import { getWorkspaceScope } from "@/data/workspaces"
import { zWorkflowRunStatus, zWorkflowRunTriggerType } from "@/lib/gateway/client/zod.gen"
import { searchParamStringSchema } from "@/lib/search-params"
import { RunsFilters } from "./runs-filters"
import { RunsTable } from "./runs-table"

export const metadata: Metadata = { title: "Runs" }

const pageSize = 25

const searchSchema = z.object({
  status: searchParamStringSchema.pipe(zWorkflowRunStatus.optional()).catch(undefined),
  trigger_type: searchParamStringSchema.pipe(zWorkflowRunTriggerType.optional()).catch(undefined),
  schedule_name: searchParamStringSchema,
  webhook_api_key_id: searchParamStringSchema,
  page_token: searchParamStringSchema,
})

type Props =
  PageProps<"/orgs/[orgSlug]/workspaces/[workspaceSlug]/workflows/[agentName]/[workflowName]/runs">

export default function WorkflowRunsPage(props: Props) {
  return (
    <Suspense fallback={<RunsSkeleton />}>
      <Runs {...props} />
    </Suspense>
  )
}

async function Runs({ params, searchParams }: Props) {
  const [{ orgSlug, workspaceSlug, agentName, workflowName }, search] = await Promise.all([
    params,
    searchParams,
  ])
  const scope = await getWorkspaceScope(orgSlug, workspaceSlug)
  if (scope.kind !== "ready") notFound()
  const workspaceId = scope.workspace.id
  const workspacePath = `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`
  const { status, trigger_type, schedule_name, webhook_api_key_id, page_token } =
    searchSchema.parse(search)
  const filters = {
    status,
    trigger_type,
    schedule_name: trigger_type === "Schedule" ? schedule_name : undefined,
    webhook_api_key_id: trigger_type === "Webhook" ? webhook_api_key_id : undefined,
  }
  const [runs, schedules, webhooks, keys] = await Promise.all([
    listWorkflowRunsCachedQuery(agentName, workflowName, workspaceId, {
      ...filters,
      limit: pageSize,
      page_token,
    }),
    listWorkflowSchedulesCachedQuery(agentName, workflowName, workspaceId, { limit: 200 }),
    listWorkflowWebhookTriggersCachedQuery(agentName, workspaceId, { limit: 200 }),
    listWebhookAPIKeyDisplaysCachedQuery(workspaceId, agentName),
  ])
  if (runs.error) return <RequestError title="Could not load workflow runs" error={runs.error} />
  if (schedules.error)
    return <RequestError title="Could not load workflow schedules" error={schedules.error} />
  if (webhooks.error)
    return <RequestError title="Could not load webhook triggers" error={webhooks.error} />
  const webhookKeys = Object.fromEntries(
    webhooks.webhookTriggers
      .filter((trigger) => trigger.workflow_name === workflowName)
      .map(({ api_key_id }) => [
        api_key_id,
        keys[api_key_id]?.name || keys[api_key_id]?.display || "Deleted key",
      ])
  )

  return (
    <>
      <RememberRoute />
      <RunsFilters
        filters={filters}
        schedules={schedules.workflowSchedules.map((schedule) => schedule.name)}
        webhookKeys={webhookKeys}
      />
      <RunsTable
        key={JSON.stringify([filters, page_token])}
        workspacePath={workspacePath}
        agentName={agentName}
        workflowName={workflowName}
        workspaceId={workspaceId}
        filters={filters}
        live={!page_token}
        webhookKeys={webhookKeys}
        deleteWorkflowRunAction={deleteWorkflowRunAction.bind(null, {
          basePath: workspacePath,
          workspaceId,
        })}
        hasNextPage={runs.hasNextPage}
        nextPageToken={runs.nextPageToken}
        workflowRuns={runs.workflowRuns}
        pageSize={pageSize}
      />
    </>
  )
}

function RunsSkeleton() {
  return (
    <div className="flex flex-col gap-3 border-t px-4 py-3 md:px-6">
      <div className="flex gap-2">
        <Skeleton className="h-8 w-40" />
        <Skeleton className="h-8 w-52" />
      </div>
      {Array.from({ length: 6 }, (_, index) => (
        <Skeleton key={index} className="h-9 w-full" />
      ))}
    </div>
  )
}
