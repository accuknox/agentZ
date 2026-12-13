import "server-only"

export const organizationSessionTag = "organization-session"
export const userPreferencesTag = "user-preferences"
export const agentsTag = "agents"
export const apiKeysTag = "api-keys"
export const sandboxesTag = "sandboxes"
export const skillsTag = "skills"
export const mcpsTag = "mcps"
export const secretsTag = "secrets"
export const workflowsTag = "workflows"
export const dashboardsTag = "dashboards"
export const workflowRunsTag = "workflow-runs"
export const inferenceProvidersTag = "inference-providers"
export const inferencePoolsTag = "inference-pools"

export function workspaceAgentSecretsTag(workspaceId: string, agentName: string) {
  return `${secretsTag}:${agentName}:${workspaceId}`
}

export function agentWorkflowsTag(agentName: string) {
  return `${workflowsTag}:${agentName}`
}

export function workflowTag(agentName: string, workflowName: string) {
  return `${workflowsTag}:${agentName}:${workflowName}`
}

export function dashboardTag(agentName: string, dashboardName: string) {
  return `${dashboardsTag}:${agentName}:${dashboardName}`
}

export function workspaceWorkflowsTag(workspaceId: string) {
  return `${workflowsTag}:${workspaceId}`
}

export function workspaceWorkflowRunsTag(workspaceId: string) {
  return `${workflowRunsTag}:${workspaceId}`
}

export function workspaceDashboardsTag(workspaceId: string) {
  return `${dashboardsTag}:${workspaceId}`
}
