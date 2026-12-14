import type { ExternalAgent, CopilotStudioEnvironment } from "@/data/external-agents"

export async function loadAgents(
  org: string,
  workspace: string,
  signal: AbortSignal,
  ids: string[] = []
): Promise<{ agents: ExternalAgent[]; integrations: CopilotStudioEnvironment[] }> {
  const params = new URLSearchParams({ org, workspace })
  for (const id of ids) params.append("clientId", id)
  const response = await fetch(`/api/external-agents?${params}`, { signal })
  if (!response.ok) throw new Error("External agents unavailable.")
  return response.json()
}
