"use client"

import dynamic from "next/dynamic"
import type { Route } from "next"
import Link from "next/link"
import { ChevronDown, KeyRound, PanelsTopLeft } from "lucide-react"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"

export const CreateAPIKeyDialog = dynamic(
  () => import("@/features/api-keys/dialog").then((m) => m.CreateAPIKeyDialog),
  { loading: () => null }
)

export function APIKeyWorkspaceMenu({
  workspaces,
}: {
  workspaces: { id: string; name: string }[]
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button disabled={!workspaces.length}>
          <KeyRound data-icon="inline-start" />
          New API key
          <ChevronDown data-icon="inline-end" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-64">
        <DropdownMenuLabel>Choose a workspace</DropdownMenuLabel>
        <DropdownMenuGroup>
          {workspaces.map((workspace) => (
            <DropdownMenuItem asChild key={workspace.id}>
              <Link href={`/settings/api-keys?create=${encodeURIComponent(workspace.id)}` as Route}>
                <PanelsTopLeft />
                <span className="truncate" title={workspace.name}>
                  {workspace.name}
                </span>
              </Link>
            </DropdownMenuItem>
          ))}
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
