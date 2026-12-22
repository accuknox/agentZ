import { useState } from "react"
import { ChevronDown } from "lucide-react"
import { agentReadiness, AgentStatusGlyph, agentStatusLabels } from "@/components/agent-readiness"
import { AgentAvatar } from "@/components/interior/agent-presence"
import {
  Command,
  CommandEmpty,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Skeleton } from "@/components/ui/skeleton"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import type { Agent } from "@/lib/gateway/client"
import { useChatContext } from "./chat-context"

export type ChatAgent = Pick<Agent, "name" | "appearance" | "status">

export function AgentPicker({
  agents,
  disabled,
  onAgentChange,
}: {
  agents: ChatAgent[]
  disabled: boolean
  onAgentChange: (agent: string) => void
}) {
  const { agentName } = useChatContext()
  const [open, setOpen] = useState(false)
  const agent = agents.find((item) => item.name === agentName)
  const canChoose = agents.length > 1
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <button
          type="button"
          disabled={disabled || !canChoose}
          aria-label={canChoose ? "Choose agent" : agentName}
          className="inline-flex h-8 min-w-0 items-center gap-1.5 rounded-md px-2 text-sm font-medium focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none enabled:hover:bg-foreground/5"
        >
          {agent ? (
            <AgentAvatar appearance={agent.appearance} size={20} />
          ) : (
            <Skeleton className="size-5 shrink-0 rounded-full" />
          )}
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
            {agents.map((item) => {
              const readiness = agentReadiness(item)
              return (
                <CommandItem
                  key={item.name}
                  className="gap-3 px-3 py-2.5 [contain-intrinsic-block-size:auto_2.75rem] [content-visibility:auto]"
                  value={item.name}
                  data-checked={item.name === agentName}
                  onSelect={() => {
                    setOpen(false)
                    if (!disabled && item.name !== agentName) onAgentChange(item.name)
                  }}
                >
                  <AgentAvatar appearance={item.appearance} size={24} />
                  <span className="min-w-0 flex-1 truncate font-medium">{item.name}</span>
                  {readiness.kind !== "idle" && (
                    <span className="flex shrink-0 items-center gap-1 text-xs text-muted-foreground">
                      <AgentStatusGlyph readiness={readiness} />
                      {agentStatusLabels[readiness.kind]}
                    </span>
                  )}
                </CommandItem>
              )
            })}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  )
}
