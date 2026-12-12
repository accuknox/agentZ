import { RequestError } from "@/components/request-error"
import { RememberRoute } from "@/data/route-memory"
import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { Suspense } from "react"
import * as z from "zod"
import { listWebhookAPIKeyDisplaysCachedQuery } from "@/data/api-key.queries"
import { deleteWorkflowRunAction } from "@/features/workflows/runs/actions"
import { listWorkflowRunsCachedQuery } from "@/data/workflow-run.queries"
import { listWorkflowSchedulesCachedQuery } from "@/data/workflow-schedule.queries"
import { listWorkflowWebhookTriggersCachedQuery } from "@/data/workflow-trigger.queries"
import { resolveWorkspace } from "@/data/workspaces"
import { zWorkflowRunStatus, zWorkflowRunTriggerType } from "@/lib/gateway/client/zod.gen"
import { searchParamStringSchema } from "@/lib/search-params"
import { RunsFilters, RunsFiltersSkeleton } from "@/features/workflows/runs/runs-filters"
import { RunsTable, RunsTableSkeleton } from "@/features/workflows/runs/runs-table"

export const metadata: Metadata = { title: "Runs" }

const pageSize = 25

const searchSchema = z.object({
  status: searchParamStringSchema.pipe(zWorkflowRunStatus.optional()),
  trigger_type: searchParamStringSchema.pipe(zWorkflowRunTriggerType.optional()),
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
  const scope = await resolveWorkspace(orgSlug, workspaceSlug)
  if (scope.kind !== "ready") notFound()
  const workspaceId = scope.workspace.id
  const workspacePath = `/orgs/${scope.scope.organization.slug}/workspaces/${scope.workspace.slug}`
  const parsed = searchSchema.safeParse(search)
  if (!parsed.success)
    return (
      <RequestError
        resetFilters
        title="Invalid run filters"
        description="Choose a supported status and trigger."
      />
    )
  const { status, trigger_type, schedule_name, webhook_api_key_id, page_token } = parsed.data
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
        nextPageToken={runs.nextPageToken}
        workflowRuns={runs.workflowRuns}
        pageSize={pageSize}
      />
    </>
  )
}

function RunsSkeleton() {
  return (
    <div role="status" aria-label="Loading runs">
      <RunsFiltersSkeleton />
      <RunsTableSkeleton />
    </div>
  )
}
