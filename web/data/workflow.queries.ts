import { cacheLife, cacheTag } from "next/cache"
import {
  getWorkflow,
  listWorkflowSummaries,
  listWorkspaceWorkflows,
  type Error,
  type GetWorkflowData,
  type ListWorkflowSummariesData,
  type ListWorkspaceWorkflowsData,
  type Workflow,
  type WorkflowSummary,
} from "@/lib/gateway/client"
import { agentWorkflowsTag, workflowRunsTag, workflowsTag, workflowTag } from "@/data/cache"
import { getGatewayServerClient } from "@/lib/gateway/server-client"

type WorkflowSummariesQueryResult =
  | {
      summaries: WorkflowSummary[]
      error: undefined
    }
  | {
      summaries: undefined
      error: Error
    }

type WorkflowQueryResult =
  | {
      workflow: Workflow
      error: undefined
    }
  | {
      workflow: undefined
      error: Error
    }

export async function listWorkflowSummariesCachedQuery(
  agentName: ListWorkflowSummariesData["path"]["agentName"],
  workspaceId: string
): Promise<WorkflowSummariesQueryResult> {
  "use cache: private"

  cacheLife("minutes")
  cacheTag(agentWorkflowsTag(agentName), `${agentWorkflowsTag(agentName)}:${workspaceId}`)

  const { data, error } = await listWorkflowSummaries({
    path: { agentName },
    client: getGatewayServerClient(workspaceId),
    headers: { "X-AgentZ-Workspace-ID": workspaceId },
  })
  if (error) {
    return {
      summaries: undefined,
      error,
    }
  }

  return {
    summaries: data,
    error: undefined,
  } satisfies WorkflowSummariesQueryResult
}

export async function listWorkspaceWorkflowsCachedQuery(
  workspaceId: string,
  query: ListWorkspaceWorkflowsData["query"]
) {
  "use cache: private"

  cacheLife("seconds")
  cacheTag(workflowsTag, workflowRunsTag)

  const { data, error } = await listWorkspaceWorkflows({
    client: getGatewayServerClient(workspaceId),
    headers: { "X-AgentZ-Workspace-ID": workspaceId },
    query,
  })
  return error ? { workflows: undefined, error } : { workflows: data, error: undefined }
}

export async function getWorkflowCachedQuery(
  agentName: GetWorkflowData["path"]["agentName"],
  workflowName: GetWorkflowData["path"]["workflowName"],
  workspaceId: string
): Promise<WorkflowQueryResult> {
  "use cache: private"

  cacheLife("minutes")
  cacheTag(`${agentWorkflowsTag(agentName)}:${workspaceId}`)
  cacheTag(workflowTag(agentName, workflowName))

  const { data, error } = await getWorkflow({
    client: getGatewayServerClient(workspaceId),
    headers: { "X-AgentZ-Workspace-ID": workspaceId },
    path: {
      agentName,
      workflowName,
    },
  })
  if (error) {
    return {
      workflow: undefined,
      error,
    }
  }

  return {
    workflow: data,
    error: undefined,
  } satisfies WorkflowQueryResult
}
