"use server"

import type { Route } from "next"
import { redirect } from "next/navigation"
import { updateTag } from "next/cache"
import * as z from "zod"
import {
  createWorkflowSchedule,
  deleteWorkflowSchedule,
  getWorkflow,
  type JsonValue,
  updateWorkflowSchedule,
  type WorkflowSchedule,
} from "@/lib/gateway/client"
import { agentWorkflowsTag, workflowsTag } from "@/data/cache"
import {
  buildWorkflowScheduleFormSchema,
  type CreateWorkflowScheduleFormValues,
  type WorkflowInputContract,
  workflowScheduleArbitraryJSONSchema,
  workflowScheduleInputTextSchema,
  workflowScheduleNameSchema,
} from "@/data/workflow-schedule.schema"
import type {
  CreateWorkflowScheduleFormState,
  DeleteWorkflowScheduleFormState,
  UpdateWorkflowScheduleFormState,
  WorkflowInputContractResult,
} from "@/data/types"
import { getGatewayServerClient } from "@/lib/gateway/server-client"
import type { WorkflowActionScope } from "@/data/types"

type ParsedScheduleForm = {
  data: CreateWorkflowScheduleFormValues
  inputs?: JsonValue
}

type WorkflowScheduleInputsJSON = Record<string, string | number | boolean>

const scheduleFormDataSchema = z.object({
  name: workflowScheduleNameSchema,
  workflow_name: z.string({ error: "Workflow is required" }).min(1, "Workflow is required"),
  schedule: z.string({ error: "Schedule is required" }),
  time_zone: z.string({ error: "Timezone is required" }),
  timeout_seconds: z.coerce.number({ error: "Timeout must be a number" }),
  successful_runs_history_limit: z.coerce.number({
    error: "Successful runs history limit must be a number",
  }),
  failed_runs_history_limit: z.coerce.number({
    error: "Failed runs history limit must be a number",
  }),
})

export async function createWorkflowScheduleFormAction(
  scope: WorkflowActionScope,
  agentName: string,
  _: CreateWorkflowScheduleFormState,
  formData: FormData
): Promise<CreateWorkflowScheduleFormState> {
  const parsed = await parseScheduleForm(scope, agentName, formData)
  if ("error" in parsed) {
    return parsed
  }

  const result = await createWorkflowSchedule({
    client: getGatewayServerClient(scope.workspaceId),
    headers: { "X-AgentZ-Workspace-ID": scope.workspaceId },
    path: {
      agentName,
      workflowName: parsed.data.workflow_name,
    },
    body: {
      name: parsed.data.name,
      ...workflowScheduleBody(parsed),
    },
  })
  if (result.error) {
    return { error: result.error }
  }

  finishWorkflowScheduleMutation(scope, agentName)
  return { success: true }
}

export async function getWorkflowInputContractAction(
  scope: WorkflowActionScope,
  agentName: string,
  workflowName: string
): Promise<WorkflowInputContractResult> {
  const result = await getWorkflow({
    client: getGatewayServerClient(scope.workspaceId),
    headers: { "X-AgentZ-Workspace-ID": scope.workspaceId },
    path: {
      agentName,
      workflowName,
    },
  })
  if (result.error) {
    return {
      ok: false,
      error: result.error,
    }
  }

  return {
    ok: true,
    inputs: result.data.inputs ?? {},
    arbitrary_json: result.data.arbitrary_json,
  }
}

export async function updateWorkflowScheduleFormAction(
  scope: WorkflowActionScope,
  agentName: string,
  _: UpdateWorkflowScheduleFormState,
  formData: FormData
): Promise<UpdateWorkflowScheduleFormState> {
  const nameResult = scheduleFormDataSchema
    .pick({ name: true })
    .safeParse(Object.fromEntries(formData))
  if (!nameResult.success) {
    return invalidFormState("Schedule configuration is invalid", nameResult.error.issues)
  }

  const parsed = await parseScheduleForm(scope, agentName, formData)
  if ("error" in parsed) {
    return parsed
  }

  const result = await updateWorkflowSchedule({
    client: getGatewayServerClient(scope.workspaceId),
    headers: { "X-AgentZ-Workspace-ID": scope.workspaceId },
    path: {
      agentName,
      workflowName: parsed.data.workflow_name,
      scheduleName: nameResult.data.name,
    },
    // A schedule update replaces the whole spec, so an edit keeps the schedule paused or running.
    body: { ...workflowScheduleBody(parsed), suspend: formData.get("suspend") === "true" },
  })
  if (result.error) {
    return { error: result.error }
  }

  finishWorkflowScheduleMutation(scope, agentName)
  return { success: true }
}

/** Pauses or resumes a schedule, saving the rest of its spec as listed. */
export async function suspendWorkflowScheduleAction(
  scope: WorkflowActionScope,
  agentName: string,
  {
    name,
    workflow_name,
    schedule,
    time_zone,
    inputs,
    timeout_seconds,
    successful_runs_history_limit,
    failed_runs_history_limit,
  }: WorkflowSchedule,
  suspend: boolean
) {
  const result = await updateWorkflowSchedule({
    client: getGatewayServerClient(scope.workspaceId),
    headers: { "X-AgentZ-Workspace-ID": scope.workspaceId },
    path: { agentName, workflowName: workflow_name, scheduleName: name },
    body: {
      schedule,
      time_zone,
      inputs,
      timeout_seconds,
      suspend,
      successful_runs_history_limit,
      failed_runs_history_limit,
    },
  })
  if (!result.error) updateTag(`${agentWorkflowsTag(agentName)}:${scope.workspaceId}`)
  return { error: result.error }
}

function workflowScheduleBody(parsed: ParsedScheduleForm) {
  return {
    failed_runs_history_limit: parsed.data.failed_runs_history_limit,
    inputs: parsed.inputs,
    schedule: parsed.data.schedule,
    successful_runs_history_limit: parsed.data.successful_runs_history_limit,
    time_zone: parsed.data.time_zone,
    timeout_seconds: parsed.data.timeout_seconds,
  }
}

export async function deleteWorkflowScheduleFormAction(
  scope: WorkflowActionScope,
  agentName: string,
  _: DeleteWorkflowScheduleFormState,
  formData: FormData
): Promise<DeleteWorkflowScheduleFormState> {
  const parsed = scheduleFormDataSchema
    .pick({ name: true, workflow_name: true })
    .safeParse(Object.fromEntries(formData))
  if (!parsed.success) {
    return invalidFormState("Invalid schedule", parsed.error.issues)
  }

  const result = await deleteWorkflowSchedule({
    client: getGatewayServerClient(scope.workspaceId),
    headers: { "X-AgentZ-Workspace-ID": scope.workspaceId },
    path: {
      agentName,
      workflowName: parsed.data.workflow_name,
      scheduleName: parsed.data.name,
    },
  })
  if (result.error) {
    return { error: result.error }
  }

  finishWorkflowScheduleMutation(scope, agentName)
  return { success: true }
}

async function parseScheduleForm(
  scope: WorkflowActionScope,
  agentName: string,
  formData: FormData
) {
  const scalarValues = scheduleFormDataSchema.safeParse(Object.fromEntries(formData))
  if (!scalarValues.success) {
    return invalidFormState("Schedule configuration is invalid", scalarValues.error.issues)
  }

  const values: CreateWorkflowScheduleFormValues = {
    ...scalarValues.data,
    inputs: {},
    arbitrary_json: z
      .string({ error: "Arbitrary JSON must be text" })
      .parse(formData.get("arbitrary_json") ?? ""),
  }

  const workflowResult = await getWorkflow({
    client: getGatewayServerClient(scope.workspaceId),
    headers: { "X-AgentZ-Workspace-ID": scope.workspaceId },
    path: {
      agentName,
      workflowName: values.workflow_name,
    },
  })
  if (workflowResult.error) {
    return { error: workflowResult.error }
  }

  const contract: WorkflowInputContract = {
    inputs: workflowResult.data.inputs ?? {},
    arbitrary_json: workflowResult.data.arbitrary_json,
  }

  if (!contract.arbitrary_json) {
    const inputs = workflowScheduleFormInputs(formData)
    if ("error" in inputs) {
      return inputs
    }
    values.inputs = inputs.value
  }

  const parsed = buildWorkflowScheduleFormSchema(contract).safeParse(values)
  if (!parsed.success) {
    return invalidFormState("Schedule configuration is invalid", parsed.error.issues)
  }

  if (contract.arbitrary_json) {
    const inputs = workflowScheduleArbitraryJSONSchema.safeDecode(parsed.data.arbitrary_json)
    if (!inputs.success) {
      return invalidFormState("Schedule configuration is invalid", [
        {
          code: "custom",
          message: "Input must be valid JSON",
          path: ["arbitrary_json"],
        },
      ])
    }

    return {
      data: parsed.data,
      inputs: inputs.data,
    } satisfies ParsedScheduleForm
  }

  return {
    data: parsed.data,
    inputs: workflowScheduleInputsToJSON(parsed.data.inputs),
  } satisfies ParsedScheduleForm
}

function finishWorkflowScheduleMutation(scope: WorkflowActionScope, agentName: string): never {
  updateTag(workflowsTag)
  updateTag(agentWorkflowsTag(agentName))
  redirect(
    `${scope.basePath}/workflows/triggers?agent_name=${encodeURIComponent(agentName)}&type=schedule` as Route
  )
}

function invalidFormState(message: string, issues: z.ZodIssue[]) {
  return {
    error: {
      code: "INVALID_FORM",
      message,
      errors: issues.map((issue) => ({
        field: issue.path.join("."),
        message: issue.message,
      })),
    },
  }
}

function workflowScheduleInputsToJSON(
  inputs: CreateWorkflowScheduleFormValues["inputs"]
): WorkflowScheduleInputsJSON {
  const jsonInputs: WorkflowScheduleInputsJSON = {}

  for (const [name, value] of Object.entries(inputs)) {
    if (value === undefined) {
      continue
    }

    jsonInputs[name] = value
  }

  return jsonInputs
}

function workflowScheduleFormInputs(formData: FormData) {
  const inputs: CreateWorkflowScheduleFormValues["inputs"] = {}

  for (const [key, value] of formData.entries()) {
    if (!key.startsWith("input:")) {
      continue
    }

    const name = key.slice("input:".length)
    const inputValue = z.string({ error: "Input value must be text" }).safeParse(value)
    if (!inputValue.success) {
      return invalidFormState("Schedule configuration is invalid", inputValue.error.issues)
    }

    const parsedInput = workflowScheduleInputTextSchema.safeDecode(inputValue.data)
    if (!parsedInput.success) {
      return invalidFormState("Schedule configuration is invalid", [
        {
          code: "custom",
          message: "Input value is invalid",
          path: [name],
        },
      ])
    }

    inputs[name] = parsedInput.data
  }

  return { value: inputs }
}
