import type { Route } from "next"

export function workflowPath(workspacePath: string, agentName: string, workflowName: string) {
  return `${workspacePath}/workflows/${encodeURIComponent(agentName)}/${encodeURIComponent(workflowName)}` as Route
}

export function workflowRunPath(
  workspacePath: string,
  agentName: string,
  workflowName: string,
  runName: string
) {
  return `${workflowPath(workspacePath, agentName, workflowName)}/runs/${encodeURIComponent(runName)}` as Route
}
