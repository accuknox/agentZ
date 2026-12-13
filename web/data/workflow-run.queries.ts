import "server-only"

import { privateCall, gatewayPage } from "./gateway"
import { cacheLife, cacheTag } from "next/cache"
import {
  getSteps,
  getWorkflowRun,
  getWorkflowRunDefinition,
  listWorkflowRuns,
  type GetStepsData,
  type GetWorkflowRunData,
  type GetWorkflowRunDefinitionData,
  type ListWorkflowRunsData,
  type WorkflowRunSummary,
} from "@/lib/gateway/client"

import { workspaceWorkflowRunsTag, workflowRunsTag, workflowTag } from "@/data/cache"
import type { Page } from "@/data/types"

type ListWorkflowRunsQueryResult = Page<"workflowRuns", WorkflowRunSummary>

export async function listWorkflowRunsCachedQuery(
  agentName: ListWorkflowRunsData["path"]["agentName"],
  workflowName: ListWorkflowRunsData["path"]["workflowName"],
  workspaceId: string,
  query?: ListWorkflowRunsData["query"]
): Promise<ListWorkflowRunsQueryResult> {
  "use cache: private"
  cacheLife("minutes")
  cacheTag(workflowRunsTag, workspaceWorkflowRunsTag(workspaceId))

  return gatewayPage(
    "workflowRuns",
    listWorkflowRuns({
      ...privateCall(workspaceId),
      path: { agentName, workflowName },
      query,
    }),
    (data) => data.workflow_runs
  )
}

export async function getWorkflowRunCachedQuery(
  agentName: GetWorkflowRunData["path"]["agentName"],
  workflowName: GetWorkflowRunData["path"]["workflowName"],
  runName: GetWorkflowRunData["path"]["runName"],
  workspaceId: string
) {
  "use cache: private"

  cacheLife("seconds")
  cacheTag(workflowRunsTag, workspaceWorkflowRunsTag(workspaceId))

  const { data, error } = await getWorkflowRun({
    ...privateCall(workspaceId),
    path: {
      agentName,
      workflowName,
      runName,
    },
  })
  return error ? { error } : { workflowRun: data, error: undefined }
}
export async function getStepsCachedQuery(
  agentName: GetStepsData["path"]["agentName"],
  workflowName: GetStepsData["path"]["workflowName"],
  runName: GetStepsData["path"]["runName"],
  workspaceId: string
) {
  "use cache: private"

  cacheLife("seconds")
  cacheTag(workflowRunsTag, workspaceWorkflowRunsTag(workspaceId))

  const { data, error } = await getSteps({
    ...privateCall(workspaceId),
    path: { agentName, workflowName, runName },
  })
  return error ? { error } : { steps: data, error: undefined }
}

/** The workflow a run executes, which is its frozen copy or else the saved one. */
export async function getWorkflowRunDefinitionCachedQuery(
  agentName: GetWorkflowRunDefinitionData["path"]["agentName"],
  workflowName: GetWorkflowRunDefinitionData["path"]["workflowName"],
  runName: GetWorkflowRunDefinitionData["path"]["runName"],
  workspaceId: string
) {
  "use cache: private"

  cacheLife("minutes")
  cacheTag(
    workflowTag(agentName, workflowName),
    workspaceWorkflowRunsTag(workspaceId),
    `${workflowTag(agentName, workflowName)}:${workspaceId}`
  )

  const { data, error } = await getWorkflowRunDefinition({
    ...privateCall(workspaceId),
    path: { agentName, workflowName, runName },
  })
  return error ? { error } : { workflow: data, error: undefined }
}
