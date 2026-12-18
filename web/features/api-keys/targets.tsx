import { AgentAvatar } from "@/components/interior/agent-presence"
import type { APIKeyRow } from "@/data/api-key.queries"
import type { AgentAppearance } from "@/lib/gateway/client"
import { targetKey } from "@/lib/validation/api-key"

export type AgentAppearances = ReadonlyMap<string, AgentAppearance | undefined>

type Target = APIKeyRow["targets"][number]

export function targetLabel({ agentName, workflowName }: Target) {
  return workflowName ? `${agentName} / ${workflowName}` : agentName
}

export function targetOption(target: Target, appearances: AgentAppearances) {
  return {
    iconElement: <AgentAvatar appearance={appearances.get(target.agentName)} />,
    group: target.workflowName ? target.agentName : undefined,
    label: targetLabel(target),
    value: targetKey(target),
  }
}
