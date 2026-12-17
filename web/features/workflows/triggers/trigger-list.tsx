import { RequestError } from "@/components/request-error"
import { listAllAgentsCachedQuery } from "@/data/agent.queries"
import { APIKeysSectionSkeleton } from "@/features/api-keys/api-keys-section"
import { WorkflowWebhookKeys } from "@/features/api-keys/webhook"
import { gatewayBaseURL } from "@/lib/gateway/base-url"
import { missingRoute } from "@/data/route-memory"
import {
  listWebhookAPIKeysCachedQuery,
  listWebhookAPIKeyDisplaysCachedQuery,
} from "@/data/api-key.queries"
import type { WorkflowActionScope } from "@/data/types"
import { triggerWorkflowRunAction } from "@/features/workflows/runs/actions"
import {
  deleteWorkflowScheduleFormAction,
  suspendWorkflowScheduleAction,
  updateWorkflowScheduleFormAction,
} from "@/features/workflows/triggers/actions"
import {
  listAgentWorkflowSchedulesCachedQuery,
  listWorkflowSchedulesCachedQuery,
} from "@/data/workflow-schedule.queries"
import { listWorkflowWebhookTriggersCachedQuery } from "@/data/workflow-trigger.queries"
import {
  getWorkflowCachedQuery,
  listWorkflowSummariesCachedQuery,
  listWorkspaceWorkflowsCachedQuery,
} from "@/data/workflow.queries"
import type {
  SortOrderQuery,
  WorkflowScheduleSortByQuery,
  WorkflowSummary,
} from "@/lib/gateway/client"
import { ScheduleTriggersTable, ScheduleTriggersTableSkeleton } from "./triggers-table"
import { WebhookTriggersTable, WebhookTriggersTableSkeleton } from "./webhook-triggers-table"

export const triggerTypes = ["schedule", "webhook"] as const

type TriggerType = (typeof triggerTypes)[number]

/** The schedules or webhooks of an agent, or of one of its workflows when workflowName is set. */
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
  workflowName?: string
  type: TriggerType
  pageToken?: string
  sortBy: WorkflowScheduleSortByQuery
  sortOrder: SortOrderQuery
}) {
  const { basePath, workspaceId } = actionScope

  if (type === "webhook" && workflowName) {
    const [agents, workflows, keys] = await Promise.all([
      listAllAgentsCachedQuery(workspaceId),
      listWorkspaceWorkflowsCachedQuery(workspaceId, {}),
      listWebhookAPIKeysCachedQuery(workspaceId, agentName, workflowName),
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
          workflows={targets}
          agents={agents.agents.map(({ name, appearance }) => ({ name, appearance }))}
          keys={keys}
          origin={gatewayBaseURL()}
        />
      </div>
    )
  }

  if (type === "webhook") {
    const [triggers, keys] = await Promise.all([
      listWorkflowWebhookTriggersCachedQuery(agentName, workspaceId, {
        limit: 50,
        page_token: pageToken,
      }),
      listWebhookAPIKeyDisplaysCachedQuery(workspaceId, agentName),
    ])
    if (triggers.error)
      return <RequestError title="Could not load webhook triggers" error={triggers.error} />
    return (
      <WebhookTriggersTable
        agentName={agentName}
        basePath={basePath}
        nextPageToken={triggers.nextPageToken}
        rows={triggers.webhookTriggers.map((trigger) => ({
          apiKeyID: trigger.api_key_id,
          apiKey: keys[trigger.api_key_id],
          lastTriggeredAt: trigger.last_triggered_at,
          workflowName: trigger.workflow_name,
        }))}
      />
    )
  }

  const query = { limit: 50, page_token: pageToken, sort_by: sortBy, sort_order: sortOrder }
  const [schedules, workflows] = await Promise.all([
    workflowName
      ? listWorkflowSchedulesCachedQuery(agentName, workflowName, workspaceId, query)
      : listAgentWorkflowSchedulesCachedQuery(agentName, workspaceId, query),
    scheduleWorkflows(agentName, workflowName, workspaceId),
  ])
  if (schedules.error)
    return <RequestError title="Could not load schedules" error={schedules.error} />
  return (
    <ScheduleTriggersTable
      key={agentName}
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
      scoped={workflowName !== undefined}
      sortBy={sortBy}
      sortOrder={sortOrder}
      workflowSchedules={schedules.workflowSchedules}
      workflows={workflows}
    />
  )
}

export function TriggerListSkeleton({ type, scoped }: { type: TriggerType; scoped: boolean }) {
  return (
    <div role="status" aria-label="Loading triggers">
      {type === "webhook" ? (
        scoped ? (
          <div className="pt-5">
            <APIKeysSectionSkeleton kind="webhook" />
          </div>
        ) : (
          <WebhookTriggersTableSkeleton />
        )
      ) : (
        <ScheduleTriggersTableSkeleton scoped={scoped} />
      )}
    </div>
  )
}

/** The workflows a new schedule may target: the agent's, or only the scoped one. */
export async function scheduleWorkflows(
  agentName: string,
  workflowName: string | undefined,
  workspaceId: string
): Promise<WorkflowSummary[]> {
  if (workflowName) {
    const { workflow } = await getWorkflowCachedQuery(agentName, workflowName, workspaceId)
    return workflow ? [workflow] : []
  }
  const { summaries } = await listWorkflowSummariesCachedQuery(agentName, workspaceId)
  return summaries ?? []
}
