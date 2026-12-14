"use client"

import { AgentAvatar } from "@/components/interior/agent-presence"
import { CalendarSync, Webhook } from "lucide-react"
import type { ReactNode } from "react"
import type { Agent } from "@/lib/gateway/client"
import { Skeleton } from "@/components/ui/skeleton"
import { useSelectResource } from "@/components/page-selection"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"

const toolbar =
  "flex flex-col gap-2 border-y px-4 py-2 sm:flex-row sm:items-center sm:justify-between md:px-6"
const fields = "flex w-full flex-col gap-2 sm:w-auto sm:flex-row sm:items-center"
const agentField = "h-8 w-full min-w-0 rounded-md sm:w-64"
const typeField = "h-8 w-full min-w-0 rounded-md sm:w-52"

/** Trigger filters. Without agents, the list is already scoped to one workflow. */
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
    <div className={toolbar}>
      <div className={fields}>
        {agents ? (
          <Select
            value={selectedAgentName ?? ""}
            onValueChange={(agent_name) => select({ agent_name })}
            disabled={disabled}
          >
            <SelectTrigger aria-label="Agent" className={agentField}>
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
          <SelectTrigger aria-label="Type" className={typeField}>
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

/** A workflow's trigger toolbar has no agent field. */
export function TriggersFiltersSkeleton({ scoped }: { scoped: boolean }) {
  return (
    <div aria-hidden className={toolbar}>
      <div className={fields}>
        {scoped ? null : <Skeleton className={agentField} />}
        <Skeleton className={typeField} />
      </div>
      {scoped ? <Skeleton className="h-8 w-full rounded-lg sm:w-32" /> : null}
    </div>
  )
}
