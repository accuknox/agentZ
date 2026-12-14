"use client"

import { AgentAvatar } from "@/components/interior/agent-presence"
import type { Agent } from "@/lib/gateway/client"
import { useSelectResource } from "@/components/page-selection"
import { Skeleton } from "@/components/ui/skeleton"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

export function SecretsFiltersSkeleton() {
  return (
    <div className="flex min-h-14 flex-col gap-3 bg-background px-4 py-2 sm:flex-row sm:items-center sm:justify-between sm:px-6">
      <div className="flex w-full flex-col gap-2 sm:w-auto sm:flex-row sm:items-center">
        <Skeleton className="h-8 w-full min-w-0 rounded-md sm:w-64 sm:min-w-52" />
      </div>
    </div>
  )
}

export function SecretsFilters({
  agents,
  selectedAgentName,
}: {
  agents: Agent[]
  selectedAgentName?: string
}) {
  const { pending, select } = useSelectResource(true)

  return (
    <div
      data-pending={pending}
      className="flex min-h-14 flex-col gap-3 bg-background px-4 py-2 data-[pending=true]:opacity-70 sm:flex-row sm:items-center sm:justify-between sm:px-6"
    >
      <div className="flex w-full flex-col gap-2 sm:w-auto sm:flex-row sm:items-center">
        <Select
          value={selectedAgentName ?? ""}
          onValueChange={(agent_name) => select({ agent_name })}
          disabled={agents.length === 0 || pending}
        >
          <SelectTrigger
            aria-label="Agent"
            className="h-8 w-full min-w-0 rounded-md sm:w-64 sm:min-w-52"
          >
            <SelectValue placeholder="Agent" />
          </SelectTrigger>
          <SelectContent>
            <SelectGroup>
              {agents.map((agent) => (
                <SelectItem key={agent.name} value={agent.name}>
                  <AgentAvatar appearance={agent.appearance} />
                  {agent.name}
                </SelectItem>
              ))}
            </SelectGroup>
          </SelectContent>
        </Select>
      </div>
    </div>
  )
}
