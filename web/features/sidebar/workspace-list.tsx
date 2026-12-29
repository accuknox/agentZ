"use client"

import { workspacePlacement } from "@/features/workspaces/placement"
import type { OrganizationSummary } from "@/data/organizations"
import { OrganizationAvatar } from "@/components/ui/avatar"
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
  organizations,
  organizationId,
  onOrganization,
  workspaces,
  activeId,
  disabled,
  selected,
  onSelectedChange,
  onOpen,
}: {
  organizations: OrganizationSummary[]
  organizationId?: string
  onOrganization: (id: string) => void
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
      <CommandInput
        placeholder={
          organizations.length
            ? workspaces.length
              ? "Search workspaces or organizations..."
              : "Search organizations..."
            : "Search workspaces..."
        }
      />
      <CommandList className="max-h-72">
        <CommandEmpty>No matches.</CommandEmpty>
        {workspaces.length > 0 ? (
          <CommandGroup heading="Workspaces">
            {workspaces.map((workspace) => (
              <CommandItem
                className="h-auto cursor-pointer gap-2.5 rounded-lg px-2 py-2 data-[checked=true]:bg-muted/70 data-[disabled=true]:opacity-100"
                key={workspace.id}
                data-checked={workspace.id === activeId}
                disabled={disabled || workspace.id === activeId}
                keywords={[workspace.name, workspace.slug, workspacePlacement(workspace)]}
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
                  <span className="block truncate text-xs text-muted-foreground">
                    <span className="capitalize">{workspace.state}</span> ·{" "}
                    {workspacePlacement(workspace)}
                  </span>
                </span>
              </CommandItem>
            ))}
          </CommandGroup>
        ) : null}
        {organizations.length > 0 ? (
          <CommandGroup heading="Organizations">
            {organizations.map((org) => (
              <CommandItem
                key={org.id}
                value={`organization:${org.id}`}
                keywords={[org.name, org.slug]}
                data-organization-id={org.id}
                data-checked={org.id === organizationId}
                disabled={disabled || org.id === organizationId}
                onSelect={() => onOrganization(org.id)}
                className="h-auto cursor-pointer gap-2.5 rounded-lg px-2 py-2 data-[checked=true]:bg-muted/70 data-[disabled=true]:opacity-100"
              >
                <OrganizationAvatar className="size-7" logo={org.logo} name={org.name} />
                <span className="grid min-w-0 flex-1">
                  <span className="truncate font-medium">{org.name}</span>
                  <span className="truncate text-xs text-muted-foreground">{org.slug}</span>
                </span>
              </CommandItem>
            ))}
          </CommandGroup>
        ) : null}
      </CommandList>
    </Command>
  )
}
