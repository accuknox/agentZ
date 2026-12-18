import "server-only"

import { privateCall } from "./gateway"
import { allPages } from "@/lib/gateway/call"
import { cacheLife, cacheTag } from "next/cache"
import {
  agentWorkflowsTag,
  workflowsTag,
  workspaceWorkflowRunsTag,
  workflowRunsTag,
} from "@/data/cache"
import { listWorkflowWebhookTriggers } from "@/lib/gateway/client"

export async function listWorkflowWebhookTriggersCachedQuery(
  agentName: string,
  workflowName: string,
  workspaceId: string
) {
  "use cache: private"

  cacheLife("minutes")
  cacheTag(
    workflowRunsTag,
    workspaceWorkflowRunsTag(workspaceId),
    workflowsTag,
    `${agentWorkflowsTag(agentName)}:${workspaceId}`
  )

  const call = privateCall(workspaceId)
  return allPages(
    (query) =>
      listWorkflowWebhookTriggers({
        ...call,
        path: { agentName },
        query: { ...query, workflow_name: workflowName },
      }),
    (page) => page.webhook_triggers
  )
}
