import { readFileSync } from "node:fs"

import { client } from "./client/client.gen"
import { zError } from "./client/zod.gen"

const gatewayUrl = process.env.AGENTZ_GATEWAY_URL?.trim()
const gatewayBaseUrl = gatewayUrl ? gatewayUrl.replace(/\/+$/, "") : "http://localhost:8090"
const gatewayTokenPath = process.env.AGENTZ_GATEWAY_TOKEN_PATH?.trim()

client.setConfig({
  auth: () => {
    if (!gatewayTokenPath) {
      return undefined
    }

    const token = readFileSync(gatewayTokenPath, "utf8").trim()
    return token || undefined
  },
  baseUrl: gatewayBaseUrl,
})

/** The Error a tool throws when the gateway rejects its call. */
export function gatewayError(action: string, response: unknown) {
  const error = zError.safeParse(response)
  if (!error.success) {
    return new Error(`${action} failed because the gateway returned an invalid error response.`)
  }
  const { code, message, errors, details } = error.data
  const lines = [`${action} failed.`, `${code}: ${message}`]
  for (const field of errors ?? []) {
    lines.push(`${field.field}: ${field.message}`)
  }
  if (details !== undefined) {
    lines.push(`details: ${JSON.stringify(details)}`)
  }
  return new Error(lines.join("\n"))
}

export {
  cancelStepBatch,
  createArtifactDownload,
  createArtifactUpload,
  createDashboard,
  createWorkflow,
  createWorkflowSchedule,
  deleteDashboard,
  deleteWorkflows,
  deleteWorkflowSchedule,
  getDashboard,
  getSteps,
  getWorkflow,
  listAgentDashboards,
  listAgentWorkflowSchedules,
  listWorkflowSummaries,
  patchWorkflowRunNodeStatus,
  patchWorkflowRunStatus,
  publishDashboardData,
  receiveSteps,
  submitSteps,
  updateWorkflowSchedule,
  type CreateWorkflowScheduleRequest,
  type CreateWorkflowRequest,
  type DashboardSummary,
  type DeleteWorkflowsRequest,
  type Error as GatewayError,
  type PatchWorkflowRunNodeStatusRequest,
  type PatchWorkflowRunStatusRequest,
  type UpdateWorkflowScheduleRequest,
  type Workflow,
  type WorkflowEdge,
  type WorkflowNode,
  type WorkflowSchedule,
  type WorkflowSummary,
} from "./client"
export {
  zArtifactRef,
  zCreateDashboardRequest,
  zCreateWorkflowRequest,
  zDashboardName,
  zDashboardWidgetName,
  zError,
  zMessageActor,
  zPublishDashboardDataRequest,
  zStepBatchId,
  zStepFileName,
  zStepId,
  zSubmitStepsRequest,
  zWorkflowName,
  zWorkflowNodeName,
  zWorkflowRunName,
  zWorkflowRunNodePatchPhase,
} from "./client/zod.gen"
