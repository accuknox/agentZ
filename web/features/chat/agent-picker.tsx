import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { ChevronDown } from "lucide-react"
import {
  agentReadiness,
  AgentStatusGlyph,
  agentStatusLabels,
  watchAgentsQueryOptions,
} from "@/components/agent-readiness"
import { AgentAvatar } from "@/components/interior/agent-presence"
import {
  Command,
  CommandEmpty,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import type { Agent } from "@/lib/gateway/client"
import { useChatContext } from "./chat-context"

function AgentOptions({ names, onSelect }: { names: string[]; onSelect: (name: string) => void }) {
  const { agentName, workspaceId } = useChatContext()
  const { data: agents } = useQuery({
    ...watchAgentsQueryOptions(workspaceId),
    enabled: false,
    select: (items) => new Map(items.map((agent) => [agent.name, agent])),
  })
  return names.map((name) => {
    const agent = agents?.get(name)
    const readiness = agentReadiness(agent)
    return (
      <CommandItem
        key={name}
        className="gap-3 px-3 py-2.5 [contain-intrinsic-block-size:auto_2.75rem] [content-visibility:auto]"
        value={name}
        data-checked={name === agentName}
        onSelect={onSelect}
      >
        <AgentAvatar appearance={agent?.appearance} size={24} />
        <span className="min-w-0 flex-1 truncate font-medium">{name}</span>
        {readiness.kind !== "idle" && (
          <span className="flex shrink-0 items-center gap-1 text-xs text-muted-foreground">
            <AgentStatusGlyph readiness={readiness} />
            {agentStatusLabels[readiness.kind]}
          </span>
        )}
      </CommandItem>
    )
  })
}

export function AgentPicker({
  agent,
  agentNames,
  disabled,
  onAgentChange,
}: {
  agent?: Agent
  agentNames: string[]
  disabled: boolean
  onAgentChange: (agent: string) => void
}) {
  const { agentName } = useChatContext()
  const [open, setOpen] = useState(false)
  const canChoose = agentNames.length > 1
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          type="button"
          disabled={disabled || !canChoose}
          aria-label={canChoose ? "Choose agent" : agentName}
          className="inline-flex h-8 min-w-0 items-center gap-1.5 rounded-md px-2 text-sm font-medium focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none enabled:hover:bg-foreground/5"
        >
          <AgentAvatar appearance={agent?.appearance} size={20} />
          <span className="truncate">{agentName}</span>
          <AgentStatusGlyph readiness={agentReadiness(agent)} />
          {canChoose && <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" />}
        </button>
      </PopoverTrigger>
      <PopoverContent
        align="start"
        collisionPadding={12}
        aria-label="Choose agent"
        className="w-88 max-w-[calc(100vw-1.5rem)] p-0"
      >
        <Command label="Choose agent" className="max-h-(--radix-popover-content-available-height)">
          <CommandInput placeholder="Find an agent" className="text-base sm:text-sm" />
          <CommandList className="mt-1">
            <CommandEmpty>No matching agents</CommandEmpty>
            <AgentOptions
              names={agentNames}
              onSelect={(name) => {
                setOpen(false)
                if (!disabled && name !== agentName) onAgentChange(name)
              }}
            />
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}
