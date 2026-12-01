"use client"

import { AgentAvatar } from "@/components/interior/agent-presence"
import { CalendarSync, Webhook } from "lucide-react"
import type { ReactNode } from "react"
import type { Agent } from "@/lib/gateway/client"
import { useSelectResource } from "@/components/page-selection"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

/** Trigger filters; without agents the list is already scoped to one workflow. */
export function TriggersFilters({
  actions,
  agents,
  selectedAgentName,
  selectedType,
}: {
  actions?: ReactNode
  agents?: Agent[]
  selectedAgentName?: string
  selectedType: string
}) {
  const { pending, select } = useSelectResource()
  const disabled = agents?.length === 0 || pending

  return (
    <div className="flex min-h-14 flex-col gap-3 border-b bg-background px-4 py-2 sm:flex-row sm:items-center sm:justify-between sm:px-6">
      <div className="flex w-full flex-col gap-2 sm:w-auto sm:flex-row sm:items-center">
        {agents ? (
          <Select
            value={selectedAgentName ?? ""}
            onValueChange={(agent_name) => select({ agent_name })}
            disabled={disabled}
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
        ) : null}
        <Select
          value={selectedType}
          onValueChange={(type) => select({ agent_name: selectedAgentName, type })}
          disabled={disabled}
        >
          <SelectTrigger
            aria-label="Type"
            className="h-8 w-full min-w-0 rounded-md sm:w-44 sm:min-w-52"
          >
            <SelectValue placeholder="Type" />
          </SelectTrigger>
          <SelectContent>
            <SelectGroup>
              <SelectItem value="schedule">
                <CalendarSync />
                Schedule
              </SelectItem>
              <SelectItem value="webhook">
                <Webhook />
                Webhook
              </SelectItem>
            </SelectGroup>
          </SelectContent>
        </Select>
      </div>
      {actions}
    </div>
  )
}
