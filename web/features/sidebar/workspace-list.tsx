"use client"

import { PanelsTopLeft } from "lucide-react"
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import type { Workspace } from "@/lib/gateway/client"

export function WorkspaceList({
  workspaces,
  activeId,
  disabled,
  selected,
  onSelectedChange,
  onOpen,
}: {
  workspaces: Workspace[]
  activeId?: string
  disabled: boolean
  selected: string
  onSelectedChange: (value: string) => void
  onOpen: (workspace: Workspace) => void
}) {
  return (
    <Command
      className="rounded-none! border-t border-border/60 [&_[data-slot=command-input-wrapper]]:pt-0"
      onValueChange={onSelectedChange}
      value={selected}
    >
      <CommandInput placeholder="Search Workspaces..." />
      <CommandList className="max-h-72">
        <CommandEmpty>No matching Workspaces.</CommandEmpty>
        <CommandGroup heading="Workspaces">
          {workspaces.map((workspace) => (
            <CommandItem
              className="h-auto cursor-pointer gap-2.5 rounded-lg px-2 py-2 data-[checked=true]:bg-muted/70"
              key={workspace.id}
              data-checked={workspace.id === activeId}
              disabled={disabled || workspace.id === activeId}
              keywords={[workspace.name, workspace.slug]}
              value={workspace.id}
              onSelect={() => onOpen(workspace)}
            >
              <span className="flex size-7 shrink-0 items-center justify-center rounded-md bg-muted text-muted-foreground">
                <PanelsTopLeft aria-hidden="true" className="size-3.5" />
              </span>
              <span className="min-w-0 flex-1">
                <span className="block truncate font-medium" title={workspace.name}>
                  {workspace.name}
                </span>
                <span className="block text-xs text-muted-foreground capitalize">
                  {workspace.state}
                </span>
              </span>
            </CommandItem>
          ))}
        </CommandGroup>
      </CommandList>
    </Command>
  )
}
