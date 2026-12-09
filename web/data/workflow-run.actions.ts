"use server"

import type { Route } from "next"
import { updateTag } from "next/cache"
import * as z from "zod"
import {
  cancelStepBatch,
  cancelWorkflowRun,
  createWorkflowRun,
  deleteWorkflowRun,
  startWorkflowRun,
  type Error,
} from "@/lib/gateway/client"
import { workflowRunsTag } from "@/data/cache"
import { workflowScheduleArbitraryJSONSchema } from "@/data/workflow-schedule.schema"
import { workflowRunPath } from "@/lib/workflow-routes"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import type { WorkflowActionScope } from "@/data/types"

export type DeleteWorkflowRunActionState = {
  success: boolean
  error?: Error
}

export type TriggerWorkflowRunActionState = {
  success: boolean
  error?: Error
  href?: Route
}

const startWorkflowRunFormSchema = z.object({
  inputs: workflowScheduleArbitraryJSONSchema,
  idempotency_key: z.uuid(),
  timeout_seconds: z.coerce.number(),
})

const deleteWorkflowRunFormSchema = z.object({
  run_name: z
    .string({ error: "Workflow run name is required" })
    .min(1, "Workflow run name is required"),
})

const triggerWorkflowRunFormSchema = z.object({
  schedule_name: z
    .string({ error: "Workflow schedule name is required" })
    .min(1, "Workflow schedule name is required"),
})

/**
 * deleteWorkflowRunAction deletes one workflow run for one workflow.
 */
export async function deleteWorkflowRunAction(
  scope: WorkflowActionScope,
  agentName: string,
  workflowName: string,
  _: DeleteWorkflowRunActionState,
  formData: FormData
): Promise<DeleteWorkflowRunActionState> {
  const parsed = deleteWorkflowRunFormSchema.safeParse(Object.fromEntries(formData))
  if (!parsed.success) {
    return {
      success: false,
      error: {
        code: "INVALID_FORM",
        message: "Invalid workflow run name",
      },
    }
  }

  const result = await deleteWorkflowRun({
    client: getGatewayServerClient(scope.workspaceId),
    headers: { "X-AgentZ-Workspace-ID": scope.workspaceId },
    path: {
      agentName,
      workflowName,
      runName: parsed.data.run_name,
    },
  })
  if (result.error) {
    return {
      success: false,
      error: result.error,
    }
  }

  updateTag(workflowRunsTag)

  return {
    success: true,
    error: undefined,
  }
}

/**
 * triggerWorkflowRunAction triggers one immediate run for one workflow schedule.
 */
export async function triggerWorkflowRunAction(
  scope: WorkflowActionScope,
  agentName: string,
  workflowName: string,
  scheduleName: string,
  _: TriggerWorkflowRunActionState,
  formData: FormData
): Promise<TriggerWorkflowRunActionState> {
  const parsed = triggerWorkflowRunFormSchema.safeParse(Object.fromEntries(formData))
  if (!parsed.success || parsed.data.schedule_name !== scheduleName) {
    return {
      success: false,
      error: {
        code: "INVALID_FORM",
        message: "Invalid workflow schedule name",
      },
    }
  }

  const result = await createWorkflowRun({
    client: getGatewayServerClient(scope.workspaceId),
    headers: { "X-AgentZ-Workspace-ID": scope.workspaceId },
    path: {
      agentName,
      workflowName,
      scheduleName,
    },
  })
  if (result.error) {
    return {
      success: false,
      error: result.error,
    }
  }

  updateTag(workflowRunsTag)
  return {
    success: true,
    href: workflowRunPath(scope.basePath, agentName, workflowName, result.data.name),
  }
}

/**
 * startWorkflowRunAction starts one manual run of a workflow with the submitted JSON inputs.
 */
export async function startWorkflowRunAction(
  scope: WorkflowActionScope,
  agentName: string,
  workflowName: string,
  _: TriggerWorkflowRunActionState,
  formData: FormData
): Promise<TriggerWorkflowRunActionState> {
  const parsed = startWorkflowRunFormSchema.safeParse(Object.fromEntries(formData))
  if (!parsed.success) {
    return {
      success: false,
      error: {
        code: "INVALID_FORM",
        message: "Workflow inputs must be valid JSON and the timeout a number",
      },
    }
  }

  const result = await startWorkflowRun({
    client: getGatewayServerClient(scope.workspaceId),
    headers: {
      "X-AgentZ-Workspace-ID": scope.workspaceId,
      "Idempotency-Key": parsed.data.idempotency_key,
    },
    path: { agentName, workflowName },
    body: { inputs: parsed.data.inputs, timeout_seconds: parsed.data.timeout_seconds },
  })
  if (result.error) {
    return {
      success: false,
      error: result.error,
    }
  }

  updateTag(workflowRunsTag)
  return {
    success: true,
    href: workflowRunPath(scope.basePath, agentName, workflowName, result.data.name),
  }
}

/**
 * cancelWorkflowRunAction cancels one active workflow run. The run page's live
 * stream shows the final state, so only failures are returned.
 */
export async function cancelWorkflowRunAction(
  scope: WorkflowActionScope,
  agentName: string,
  workflowName: string,
  runName: string
): Promise<Error | undefined> {
  const { error } = await cancelWorkflowRun({
    client: getGatewayServerClient(scope.workspaceId),
    headers: { "X-AgentZ-Workspace-ID": scope.workspaceId },
    path: { agentName, workflowName, runName },
  })
  if (!error) updateTag(workflowRunsTag)
  return error
}

/**
 * cancelStepBatchAction stops a batch's queued and running steps. The run
 * page's live stream shows them Canceled, so only failures are returned.
 */
export async function cancelStepBatchAction(
  scope: WorkflowActionScope,
  agentName: string,
  workflowName: string,
  runName: string,
  batchId: string
): Promise<Error | undefined> {
  const { error } = await cancelStepBatch({
    client: getGatewayServerClient(scope.workspaceId),
    headers: { "X-AgentZ-Workspace-ID": scope.workspaceId },
    path: { agentName, workflowName, runName, batchId },
  })
  if (!error) updateTag(workflowRunsTag)
  return error
}
