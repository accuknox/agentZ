import "server-only"

import { privateCall } from "./gateway"
import { cacheLife, cacheTag } from "next/cache"
import {
  getWorkflow,
  listWorkspaceWorkflows,
  type GetWorkflowData,
  type ListWorkspaceWorkflowsData,
} from "@/lib/gateway/client"
import {
  workspaceWorkflowsTag,
  workspaceWorkflowRunsTag,
  agentWorkflowsTag,
  workflowRunsTag,
  workflowsTag,
  workflowTag,
} from "@/data/cache"

export async function listWorkspaceWorkflowsCachedQuery(
  workspaceId: string,
  query: ListWorkspaceWorkflowsData["query"]
) {
  "use cache: private"

  // Next run times move as slots pass, so the client keeps them only briefly.
  cacheLife("seconds")
  cacheTag(
    workflowsTag,
    workflowRunsTag,
    workspaceWorkflowsTag(workspaceId),
    workspaceWorkflowRunsTag(workspaceId)
  )

  const { data, error } = await listWorkspaceWorkflows({
    ...privateCall(workspaceId),
    query,
  })
  return error ? { workflows: undefined, error } : { workflows: data, error: undefined }
}

export async function getWorkflowCachedQuery(
  agentName: GetWorkflowData["path"]["agentName"],
  workflowName: GetWorkflowData["path"]["workflowName"],
  workspaceId: string
) {
  "use cache: private"

  cacheTag(
    `${agentWorkflowsTag(agentName)}:${workspaceId}`,
    workflowTag(agentName, workflowName),
    `${workflowTag(agentName, workflowName)}:${workspaceId}`
  )

  const { data, error } = await getWorkflow({
    ...privateCall(workspaceId),
    path: { agentName, workflowName },
  })
  // A cluster settles a pending change on its own.
  if (data?.publication?.change?.state === "pending") cacheLife("seconds")
  else cacheLife("minutes")
  return error ? { error, workflow: undefined } : { workflow: data, error: undefined }
}
