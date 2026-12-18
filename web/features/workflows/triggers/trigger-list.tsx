import { RequestError } from "@/components/request-error"
import { listAllAgentsCachedQuery } from "@/data/agent.queries"
import { APIKeysSectionSkeleton } from "@/features/api-keys/api-keys-section"
import { WorkflowWebhookKeys } from "@/features/api-keys/webhook"
import { webhookExample } from "@/features/api-keys/webhook-example"
import { gatewayBaseURL } from "@/lib/gateway/base-url"
import { missingRoute } from "@/data/route-memory"
import { listWebhookAPIKeysCachedQuery } from "@/data/api-key.queries"
import type { WorkflowActionScope } from "@/data/types"
import { triggerWorkflowRunAction } from "@/features/workflows/runs/actions"
import {
  deleteWorkflowScheduleFormAction,
  suspendWorkflowScheduleAction,
  updateWorkflowScheduleFormAction,
} from "@/features/workflows/triggers/actions"
import { listWorkflowSchedulesCachedQuery } from "@/data/workflow-schedule.queries"
import { getWorkflowCachedQuery, listWorkspaceWorkflowsCachedQuery } from "@/data/workflow.queries"
import type { SortOrderQuery, WorkflowScheduleSortByQuery } from "@/lib/gateway/client"
import { ScheduleTriggersTable, ScheduleTriggersTableSkeleton } from "./triggers-table"

export const triggerTypes = ["schedule", "webhook"] as const

type TriggerType = (typeof triggerTypes)[number]

export async function TriggerList({
  actionScope,
  agentName,
  workflowName,
  type,
  pageToken,
  sortBy,
  sortOrder,
}: {
  actionScope: WorkflowActionScope
  agentName: string
  workflowName: string
  type: TriggerType
  pageToken?: string
  sortBy: WorkflowScheduleSortByQuery
  sortOrder: SortOrderQuery
}) {
  const { basePath, workspaceId } = actionScope

  if (type === "webhook") {
    const [agents, workflows, keys, { workflow }] = await Promise.all([
      listAllAgentsCachedQuery(workspaceId),
      listWorkspaceWorkflowsCachedQuery(workspaceId, {}),
      listWebhookAPIKeysCachedQuery(workspaceId, agentName, workflowName),
      getWorkflowCachedQuery(agentName, workflowName, workspaceId),
    ])
    if (agents.error) return <RequestError title="Could not load agents" error={agents.error} />
    if (workflows.error)
      return <RequestError title="Could not load workflows" error={workflows.error} />

    const targets = workflows.workflows.map(({ agent_name, workflow }) => ({
      agentName: agent_name,
      workflowName: workflow.workflow_name,
    }))
    const current = targets.find(
      (item) => item.agentName === agentName && item.workflowName === workflowName
    )
    if (!current) return missingRoute()
    targets.sort((a, b) => {
      if (a.agentName === b.agentName) return 0
      if (a.agentName === agentName) return -1
      if (b.agentName === agentName) return 1
      return a.agentName.localeCompare(b.agentName)
    })
    return (
      <div className="pt-5">
        <WorkflowWebhookKeys
          workspaceId={workspaceId}
          current={current}
          example={workflow && webhookExample(workflow)}
          workflows={targets}
          agents={agents.agents.map(({ name, appearance }) => ({ name, appearance }))}
          keys={keys}
          origin={gatewayBaseURL()}
        />
      </div>
    )
  }

  const query = { limit: 50, page_token: pageToken, sort_by: sortBy, sort_order: sortOrder }
  const schedules = await listWorkflowSchedulesCachedQuery(
    agentName,
    workflowName,
    workspaceId,
    query
  )
  if (schedules.error)
    return <RequestError title="Could not load schedules" error={schedules.error} />
  return (
    <ScheduleTriggersTable
      actions={{
        deleteWorkflowScheduleAction: deleteWorkflowScheduleFormAction.bind(null, actionScope),
        workspaceId,
        suspendWorkflowScheduleAction: suspendWorkflowScheduleAction.bind(null, actionScope),
        triggerWorkflowRunAction: triggerWorkflowRunAction.bind(null, actionScope),
        updateWorkflowScheduleAction: updateWorkflowScheduleFormAction.bind(null, actionScope),
      }}
      agentName={agentName}
      basePath={basePath}
      nextPageToken={schedules.nextPageToken}
      sortBy={sortBy}
      sortOrder={sortOrder}
      workflowSchedules={schedules.workflowSchedules}
    />
  )
}

export function TriggerListSkeleton({ type }: { type: TriggerType }) {
  return (
    <div role="status" aria-label="Loading triggers">
      {type === "webhook" ? (
        <div className="pt-5">
          <APIKeysSectionSkeleton kind="webhook" />
        </div>
      ) : (
        <ScheduleTriggersTableSkeleton />
      )}
    </div>
  )
}
