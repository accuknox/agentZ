import "server-only"

import { privateCall, gatewayPage } from "./gateway"
import { cacheLife, cacheTag } from "next/cache"
import {
  listWorkflowSchedules,
  type ListWorkflowSchedulesData,
  type WorkflowSchedule,
} from "@/lib/gateway/client"
import { agentWorkflowsTag, workflowsTag } from "@/data/cache"
import type { Page } from "@/data/types"

type ListWorkflowSchedulesQueryResult = Page<"workflowSchedules", WorkflowSchedule>

// Next run times move as slots pass and as agents edit schedules, which no
// action here invalidates, so the client keeps them only briefly.

export async function listWorkflowSchedulesCachedQuery(
  agentName: ListWorkflowSchedulesData["path"]["agentName"],
  workflowName: ListWorkflowSchedulesData["path"]["workflowName"],
  workspaceId: string,
  query?: ListWorkflowSchedulesData["query"]
): Promise<ListWorkflowSchedulesQueryResult> {
  "use cache: private"

  cacheLife("seconds")
  cacheTag(workflowsTag, `${agentWorkflowsTag(agentName)}:${workspaceId}`)

  return gatewayPage(
    "workflowSchedules",
    listWorkflowSchedules({
      ...privateCall(workspaceId),
      path: { agentName, workflowName },
      query,
    }),
    (data) => data.workflow_schedules
  )
}
