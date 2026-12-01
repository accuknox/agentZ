import { cacheLife, cacheTag } from "next/cache"
import {
  getSteps,
  getWorkflowRun,
  getWorkflowRunDefinition,
  listWorkflowRuns,
} from "@/lib/gateway/client"
import type {
  Error,
  GetStepsData,
  GetWorkflowRunData,
  GetWorkflowRunDefinitionData,
  ListWorkflowRunsData,
  WorkflowRunDetail,
  WorkflowRunSummary,
} from "@/lib/gateway/client"
import { workflowRunsTag, workflowTag } from "@/data/cache"
import { getGatewayServerClient } from "@/lib/gateway/server-client"

export type ListWorkflowRunsQueryResult =
  | {
      workflowRuns: WorkflowRunSummary[]
      nextPageToken: string
      hasNextPage: boolean
      error: undefined
    }
  | {
      workflowRuns: undefined
      nextPageToken?: undefined
      hasNextPage?: undefined
      error: Error
    }

export async function listWorkflowRunsCachedQuery(
  agentName: ListWorkflowRunsData["path"]["agentName"],
  workflowName: ListWorkflowRunsData["path"]["workflowName"],
  workspaceId: string,
  query?: ListWorkflowRunsData["query"]
): Promise<ListWorkflowRunsQueryResult> {
  "use cache: private"

  cacheLife("minutes")
  cacheTag(workflowRunsTag)

  const { data, error } = await listWorkflowRuns({
    client: getGatewayServerClient(workspaceId),
    headers: { "X-AgentZ-Workspace-ID": workspaceId },
    path: {
      agentName,
      workflowName,
    },
    query,
  })
  if (error) {
    return {
      workflowRuns: undefined,
      error,
    }
  }

  const workflowRuns = data.workflow_runs
  const nextPageToken = data.next_page_token

  return {
    workflowRuns,
    nextPageToken,
    hasNextPage: nextPageToken.length > 0,
    error: undefined,
  }
}

export type GetWorkflowRunQueryResult =
  | {
      workflowRun: WorkflowRunDetail
      error: undefined
    }
  | {
      workflowRun?: undefined
      error: Error
    }

export async function getWorkflowRunCachedQuery(
  agentName: GetWorkflowRunData["path"]["agentName"],
  workflowName: GetWorkflowRunData["path"]["workflowName"],
  runName: GetWorkflowRunData["path"]["runName"],
  workspaceId: string
): Promise<GetWorkflowRunQueryResult> {
  "use cache: private"

  cacheLife("seconds")
  cacheTag(workflowRunsTag)

  const { data, error } = await getWorkflowRun({
    client: getGatewayServerClient(workspaceId),
    headers: { "X-AgentZ-Workspace-ID": workspaceId },
    path: {
      agentName,
      workflowName,
      runName,
    },
  })
  if (error) {
    return {
      error,
    }
  }

  return {
    workflowRun: data,
    error: undefined,
  }
}

export async function getStepsCachedQuery(
  agentName: GetStepsData["path"]["agentName"],
  workflowName: GetStepsData["path"]["workflowName"],
  runName: GetStepsData["path"]["runName"],
  workspaceId: string
) {
  "use cache: private"

  cacheLife("seconds")
  cacheTag(workflowRunsTag)

  const { data, error } = await getSteps({
    client: getGatewayServerClient(workspaceId),
    headers: { "X-AgentZ-Workspace-ID": workspaceId },
    path: { agentName, workflowName, runName },
  })
  return error ? { error } : { steps: data, error: undefined }
}

/** The workflow a run executes: its frozen copy, else the saved one. */
export async function getWorkflowRunDefinitionCachedQuery(
  agentName: GetWorkflowRunDefinitionData["path"]["agentName"],
  workflowName: GetWorkflowRunDefinitionData["path"]["workflowName"],
  runName: GetWorkflowRunDefinitionData["path"]["runName"],
  workspaceId: string
) {
  "use cache: private"

  cacheLife("minutes")
  cacheTag(workflowTag(agentName, workflowName))

  const { data, error } = await getWorkflowRunDefinition({
    client: getGatewayServerClient(workspaceId),
    headers: { "X-AgentZ-Workspace-ID": workspaceId },
    path: { agentName, workflowName, runName },
  })
  return error ? { error } : { workflow: data, error: undefined }
}
