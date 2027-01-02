"use client"

import * as React from "react"
import { ChevronDown } from "lucide-react"
import { AgentAvatar } from "@/components/interior/agent-presence"
import type { Agent } from "@/lib/gateway/client"
import { useSelectResource } from "@/components/page-selection"
import { Button } from "@/components/ui/button"
import {
  Command,
  CommandEmpty,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Skeleton } from "@/components/ui/skeleton"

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
  const { pending, select } = useSelectResource()
  const [open, setOpen] = React.useState(false)
  const selectedAgent = agents.find((agent) => agent.name === selectedAgentName)

  return (
    <div
      data-pending={pending}
      className="flex min-h-14 flex-col gap-3 bg-background px-4 py-2 data-[pending=true]:opacity-70 sm:flex-row sm:items-center sm:justify-between sm:px-6"
    >
      <div className="flex w-full flex-col gap-2 sm:w-auto sm:flex-row sm:items-center">
        <Popover open={open} onOpenChange={setOpen}>
          <PopoverTrigger asChild>
            <Button
              type="button"
              variant="outline"
              role="combobox"
              aria-expanded={open}
              aria-label="Agent"
              disabled={agents.length === 0 || pending}
              className="h-8 w-full min-w-0 justify-between gap-2 rounded-md px-2.5 font-normal sm:w-64 sm:min-w-52"
            >
              <span className="flex min-w-0 items-center gap-2 truncate">
                {selectedAgent ? (
                  <>
                    <AgentAvatar appearance={selectedAgent.appearance} />
                    <span className="truncate">{selectedAgent.name}</span>
                  </>
                ) : (
                  <span className="text-muted-foreground">Agent</span>
                )}
              </span>
              <ChevronDown aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
            </Button>
          </PopoverTrigger>
          <PopoverContent align="start" className="w-(--radix-popover-trigger-width) min-w-56 p-0">
            <Command label="Filter by agent">
              <CommandInput placeholder="Search agents…" />
              <CommandList>
                <CommandEmpty>No matching agents</CommandEmpty>
                {agents.map((agent) => (
                  <CommandItem
                    key={agent.name}
                    value={agent.name}
                    data-checked={selectedAgentName === agent.name}
                    onSelect={() => {
                      setOpen(false)
                      if (agent.name !== selectedAgentName) select({ agent_name: agent.name })
                    }}
                  >
                    <AgentAvatar appearance={agent.appearance} />
                    <span className="truncate">{agent.name}</span>
                  </CommandItem>
                ))}
              </CommandList>
            </Command>
          </PopoverContent>
        </Popover>
      </div>
    </div>
  )
}
