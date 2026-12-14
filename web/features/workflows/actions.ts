"use server"

import "server-only"

import { updateTag } from "next/cache"
import { agentWorkflowsTag, workspaceWorkflowsTag, workflowTag } from "@/data/cache"
import { setWorkflowLock, type SetWorkflowLockData } from "@/lib/gateway/client"
import { serverCall } from "@/data/gateway"

export async function setWorkflowLockAction(
  workspaceId: string,
  path: SetWorkflowLockData["path"],
  body: SetWorkflowLockData["body"]
) {
  const result = await setWorkflowLock({
    ...serverCall(workspaceId),
    path,
    body,
  })
  if (result.error) return { error: result.error }

  updateTag(`${agentWorkflowsTag(path.agentName)}:${workspaceId}`)
  updateTag(workspaceWorkflowsTag(workspaceId))
  updateTag(`${workflowTag(path.agentName, path.workflowName)}:${workspaceId}`)
  return { lock: result.data }
}
