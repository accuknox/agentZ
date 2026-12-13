"use server"

import "server-only"
import { gatewayAction } from "@/data/gateway"

import type { Route } from "next"
import { updateTag } from "next/cache"
import * as z from "zod"
import {
  cancelWorkflowRun,
  createWorkflowRun,
  deleteWorkflowRun,
  startWorkflowRun,
  type Error,
} from "@/lib/gateway/client"
import { workspaceWorkflowRunsTag } from "@/data/cache"
import { workflowScheduleArbitraryJSONSchema } from "@/lib/validation/workflow-schedule"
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
  const result = await gatewayAction(
    scope,
    deleteWorkflowRunFormSchema,
    formData,
    "Invalid workflow run name",
    [workspaceWorkflowRunsTag(scope.workspaceId)],
    (call, { run_name: runName }) =>
      deleteWorkflowRun({ ...call, path: { agentName, workflowName, runName } })
  )
  if (result.error) return { success: false, error: result.error }
  return { success: true }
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
  const result = await gatewayAction(
    scope,
    triggerWorkflowRunFormSchema.refine((data) => data.schedule_name === scheduleName),
    formData,
    "Invalid workflow schedule name",
    [workspaceWorkflowRunsTag(scope.workspaceId)],
    (call) => createWorkflowRun({ ...call, path: { agentName, workflowName, scheduleName } })
  )
  if (result.error) return { success: false, error: result.error }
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
  const result = await gatewayAction(
    scope,
    startWorkflowRunFormSchema,
    formData,
    "Workflow inputs must be valid JSON and the timeout a number",
    [workspaceWorkflowRunsTag(scope.workspaceId)],
    (call, { inputs, timeout_seconds, idempotency_key }) =>
      startWorkflowRun({
        ...call,
        headers: { ...call.headers, "Idempotency-Key": idempotency_key },
        path: { agentName, workflowName },
        body: { inputs, timeout_seconds },
      })
  )
  if (result.error) return { success: false, error: result.error }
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
  if (!error) updateTag(workspaceWorkflowRunsTag(scope.workspaceId))
  return error
}
