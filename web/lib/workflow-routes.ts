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

const legacyPath =
  /^(\/orgs\/[^/]+\/workspaces\/[^/]+)\/workflows\/(graphs|evaluations|triggers\/runs|triggers\/runs\/graph)$/

/** Maps the retired query-string workflow pages onto the workflow page and its tabs. */
export function legacyWorkflowURL({
  pathname,
  searchParams,
}: Pick<URL, "pathname" | "searchParams">): string | undefined {
  const [, workspacePath, page] = legacyPath.exec(pathname) ?? []
  if (!workspacePath || !page) return
  const agent = searchParams.get("agent_name")
  const workflow = searchParams.get("workflow_name")
  const webhook = searchParams.get("type") === "webhook"
  if (!agent || !workflow) {
    if (page !== "triggers/runs") return `${workspacePath}/workflows${query({ agent_name: agent })}`
    return `${workspacePath}/workflows/triggers${query({ agent_name: agent, type: webhook ? "webhook" : null })}`
  }
  const root = workflowPath(workspacePath, agent, workflow)
  const run = searchParams.get("run_name")
  switch (page) {
    case "graphs":
      return root
    case "evaluations":
      return `${root}/evaluations`
    case "triggers/runs":
      return `${root}/runs${query(
        webhook
          ? { trigger_type: "Webhook", webhook_api_key_id: searchParams.get("webhook_api_key_id") }
          : { trigger_type: "Schedule", schedule_name: searchParams.get("schedule_name") }
      )}`
    default:
      return run ? workflowRunPath(workspacePath, agent, workflow, run) : `${root}/runs`
  }
}

function query(values: Record<string, string | null>) {
  const search = new URLSearchParams()
  for (const [key, value] of Object.entries(values)) if (value) search.set(key, value)
  return search.size ? `?${search}` : ""
}
