import { Workflow } from "lucide-react"
import { AgentAvatar } from "@/components/interior/agent-presence"
import { Badge } from "@/components/ui/badge"
import { TruncatedText } from "@/components/ui/tooltip"
import type { APIKeyRow } from "@/data/api-key.queries"
import type { AgentAppearance } from "@/lib/gateway/client"
import { targetKey } from "@/lib/validation/api-key"

export type AgentAppearances = ReadonlyMap<string, AgentAppearance | undefined>

type Target = APIKeyRow["targets"][number]

export function targetLabel({ agentName, workflowName }: Target) {
  return workflowName ? `${workflowName} on ${agentName}` : agentName
}

export function WorkflowLabel({
  target,
  appearances,
}: {
  target: Target
  appearances: AgentAppearances
}) {
  return (
    <span className="flex min-w-0 items-center gap-1.5">
      <Workflow aria-hidden className="size-4 shrink-0 text-muted-foreground" />
      <TruncatedText value={target.workflowName} />
      <Badge variant="secondary" className="max-w-[45%] min-w-0 shrink pl-1.5">
        <AgentAvatar appearance={appearances.get(target.agentName)} />
        <span className="sr-only">Agent</span>
        <TruncatedText value={target.agentName} />
      </Badge>
    </span>
  )
}

export function targetOption(target: Target, appearances: AgentAppearances) {
  return {
    iconElement: <AgentAvatar appearance={appearances.get(target.agentName)} />,
    group: target.workflowName ? target.agentName : undefined,
    label: target.workflowName || target.agentName,
    selectedLabel: target.workflowName ? (
      <WorkflowLabel target={target} appearances={appearances} />
    ) : undefined,
    value: targetKey(target),
  }
}
