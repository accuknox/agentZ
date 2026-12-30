"use client"

import { useState, useTransition } from "react"
import { usePathname } from "next/navigation"
import { useRouter } from "@bprogress/next/app"
import { ChevronDown } from "lucide-react"
import { AgentAvatar } from "@/components/interior/agent-presence"
import type { Agent } from "@/lib/gateway/client"
import { Button } from "@/components/ui/button"
import {
  Command,
  CommandEmpty,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"

const all = "all"

export function AgentFilter({ agents, selected }: { agents: Agent[]; selected?: string }) {
  const pathname = usePathname()
  const router = useRouter()
  const [open, setOpen] = useState(false)
  const [pending, startTransition] = useTransition()
  const current = selected ? agents.find((agent) => agent.name === selected) : undefined

  function choose(value: string) {
    setOpen(false)
    if (value === (selected ?? all)) return
    startTransition(() =>
      router.push(value === all ? pathname : `${pathname}?agent_name=${encodeURIComponent(value)}`)
    )
  }

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button
          type="button"
          variant="outline"
          role="combobox"
          aria-expanded={open}
          aria-label="Agent"
          disabled={pending}
          className="h-8 w-full justify-between gap-2 rounded-md px-2.5 font-normal sm:w-64"
        >
          <span className="flex min-w-0 items-center gap-2 truncate">
            {current ? (
              <>
                <AgentAvatar appearance={current.appearance} />
                <span className="truncate">{current.name}</span>
              </>
            ) : (
              "All agents"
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
            <CommandItem value="All agents" data-checked={!selected} onSelect={() => choose(all)}>
              All agents
            </CommandItem>
            {agents.map((agent) => (
              <CommandItem
                key={agent.name}
                value={agent.name}
                data-checked={selected === agent.name}
                onSelect={() => choose(agent.name)}
              >
                <AgentAvatar appearance={agent.appearance} />
                <span className="truncate">{agent.name}</span>
              </CommandItem>
            ))}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}
