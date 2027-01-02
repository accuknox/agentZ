"use server"

import "server-only"

import { serverCall, gatewayAction, invalidForm } from "@/data/gateway"

import { updateTag } from "next/cache"
import {
  createWorkflowSchedule,
  deleteWorkflowSchedule,
  getWorkflow,
  updateWorkflowSchedule,
  type WorkflowSchedule,
} from "@/lib/gateway/client"
import { agentWorkflowsTag, workspaceWorkflowsTag } from "@/data/cache"
import {
  buildWorkflowScheduleFormSchema,
  type CreateWorkflowScheduleFormValues,
  workflowScheduleArbitraryJSONSchema,
  workflowScheduleFormSchema,
  workflowInputValues,
} from "@/lib/validation/workflow-schedule"
import { type FormState, type WorkflowActionScope } from "@/data/types"

const scheduleIdentity = workflowScheduleFormSchema.pick({ name: true, workflow_name: true })
type ScheduleInput = CreateWorkflowScheduleFormValues & { run_at?: string }

export async function createWorkflowScheduleFormAction(
  scope: WorkflowActionScope,
  agentName: string,
  input: ScheduleInput,
  operation: string
) {
  return saveSchedule(scope, agentName, input, false, operation)
}
export async function updateWorkflowScheduleFormAction(
  scope: WorkflowActionScope,
  agentName: string,
  input: ScheduleInput,
  operation: string,
  revision?: string
) {
  return saveSchedule(scope, agentName, input, true, operation, revision)
}
async function saveSchedule(
  scope: WorkflowActionScope,
  agentName: string,
  input: ScheduleInput,
  editing: boolean,
  operation: string,
  revision?: string
): Promise<FormState> {
  const identity = scheduleIdentity.safeParse(input)
  const message = "Schedule configuration is invalid"
  if (!identity.success) return { error: invalidForm(message, identity.error.issues) }
  const path = { agentName, workflowName: identity.data.workflow_name }
  const { data: workflow, error } = await getWorkflow({ ...serverCall(scope.workspaceId), path })
  if (error) return { error }
  const schema = buildWorkflowScheduleFormSchema(
    { inputs: workflow.inputs ?? {}, arbitrary_json: workflow.arbitrary_json },
    editing && input.run_at !== undefined
  )
  const result = await gatewayAction(
    scope,
    schema,
    input,
    message,
    [
      workspaceWorkflowsTag(scope.workspaceId),
      `${agentWorkflowsTag(agentName)}:${scope.workspaceId}`,
    ],
    (call, values) => {
      const { name, workflow_name, inputs, arbitrary_json, schedule, ...fields } = values
      const schedulePath = { agentName, workflowName: workflow_name }
      const body = {
        ...fields,
        schedule: schedule || undefined,
        inputs: workflow.arbitrary_json
          ? workflowScheduleArbitraryJSONSchema.decode(arbitrary_json)
          : Object.fromEntries(
              Object.entries(workflowInputValues(inputs)).filter(
                (entry): entry is [string, string | number | boolean] => entry[1] !== undefined
              )
            ),
      }
      const headers = { ...call.headers, "Idempotency-Key": operation }
      return editing
        ? updateWorkflowSchedule({
            ...call,
            headers: { ...headers, ...(revision && { "If-Match": revision }) },
            path: { ...schedulePath, scheduleName: name },
            body,
          })
        : createWorkflowSchedule({
            ...call,
            headers,
            path: schedulePath,
            body: { name, ...body },
          })
    }
  )
  return result.error ? { error: result.error } : { success: true }
}
/** Pauses or resumes a schedule. A pause can still be waiting for the schedule's cluster. */
export async function suspendWorkflowScheduleAction(
  scope: WorkflowActionScope,
  agentName: string,
  { name, workflow_name }: Pick<WorkflowSchedule, "name" | "workflow_name">,
  suspend: boolean
) {
  const result = await updateWorkflowSchedule({
    ...serverCall(scope.workspaceId),
    path: { agentName, workflowName: workflow_name, scheduleName: name },
    body: { suspend },
  })
  if (!result.error) {
    updateTag(workspaceWorkflowsTag(scope.workspaceId))
    updateTag(`${agentWorkflowsTag(agentName)}:${scope.workspaceId}`)
  }
  return { error: result.error, pending: result.data?.pending_change !== undefined }
}

export async function deleteWorkflowScheduleFormAction(
  scope: WorkflowActionScope,
  agentName: string,
  _: FormState,
  formData: FormData
): Promise<FormState> {
  const { error } = await gatewayAction(
    scope,
    scheduleIdentity,
    formData,
    "Invalid schedule",
    [
      workspaceWorkflowsTag(scope.workspaceId),
      `${agentWorkflowsTag(agentName)}:${scope.workspaceId}`,
    ],
    (call, data) =>
      deleteWorkflowSchedule({
        ...call,
        path: { agentName, workflowName: data.workflow_name, scheduleName: data.name },
      })
  )
  return error ? { error } : { success: true }
}
