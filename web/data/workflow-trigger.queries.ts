import "server-only"

import { privateCall, gatewayPage } from "./gateway"
import type { Page } from "@/data/types"
import { cacheLife, cacheTag } from "next/cache"
import {
  agentWorkflowsTag,
  workflowsTag,
  workspaceWorkflowRunsTag,
  workflowRunsTag,
} from "@/data/cache"
import {
  listWorkflowWebhookTriggers,
  type ListWorkflowWebhookTriggersData,
  type WorkflowWebhookTrigger,
} from "@/lib/gateway/client"

export type ListWorkflowWebhookTriggersQueryResult = Page<"webhookTriggers", WorkflowWebhookTrigger>

export async function listWorkflowWebhookTriggersCachedQuery(
  agentName: ListWorkflowWebhookTriggersData["path"]["agentName"],
  workspaceId: string,
  query?: ListWorkflowWebhookTriggersData["query"]
): Promise<ListWorkflowWebhookTriggersQueryResult> {
  "use cache: private"

  cacheLife("minutes")
  cacheTag(
    workflowRunsTag,
    workspaceWorkflowRunsTag(workspaceId),
    workflowsTag,
    `${agentWorkflowsTag(agentName)}:${workspaceId}`
  )

  return gatewayPage(
    "webhookTriggers",
    listWorkflowWebhookTriggers({
      ...privateCall(workspaceId),
      path: { agentName },
      query,
    }),
    (data) => data.webhook_triggers
  )
}
