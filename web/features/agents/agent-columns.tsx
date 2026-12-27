"use client"

import { ConfirmDeleteDialog } from "@/components/confirm-delete-dialog"
import { AgentAvatar } from "@/components/interior/agent-presence"

import * as React from "react"
import type { CellContext, ColumnDef } from "@tanstack/react-table"
import {
  type AdminColumnLayout,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import Link from "next/link"
import { MessageCircle, MoreHorizontal, Pencil, Settings, Trash2 } from "lucide-react"
import type { Agent, Sandbox, Skill } from "@/lib/gateway/client"
import { AgentDialog } from "./agent-dialog"
import { Status, statuses } from "@/components/status"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { UserAvatar } from "@/components/ui/avatar"
import { RelativeDateTime } from "@/components/ui/table"
import { cn } from "@/lib/utils"
import type { AgentActionScope } from "@/features/agents/actions"
import type { FormState } from "@/data/types"

export type DeleteAgentAction = (
  agentName: string,
  createdAt: string,
  state: FormState,
  formData: FormData
) => Promise<FormState>

export const AgentTableContext = React.createContext<{
  deleteAgentAction: DeleteAgentAction
  immutableSkills: Skill[]
  sandboxes: Sandbox[]
  initialNextSandboxPageToken: string
  actionScope: AgentActionScope
} | null>(null)

// Narrow tables fold the creation time into the name cell.
export const agentLayout = {
  name: { minWidth: 192, contentMaxWidth: 320 },
  status: { minWidth: 144, width: 144 },
  created_by: { minWidth: 112, width: 112, hiddenBelow: "@3xl" },
  last_modified_by: { minWidth: 112, width: 112, hiddenBelow: "@3xl" },
  created_at: { minWidth: 128, width: 128, hiddenBelow: "@lg", fold: true },
  actions: { minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

// Stable cell components preserve open dialogs when server data refreshes.
export const agentColumns: ColumnDef<AdminTableFeatures, Agent>[] = [
  {
    accessorKey: "name",
    enableSorting: true,
    header: "Name",
    cell: ({ row }) => {
      const agent = row.original

      return (
        <span className="flex min-w-0 items-center gap-2">
          <AgentAvatar appearance={agent.appearance} size={28} />
          <span className="flex min-w-0 flex-col">
            <span className="truncate font-medium">{agent.name}</span>
            <RelativeDateTime
              value={agent.created_at}
              className={cn("text-xs text-muted-foreground", whileHidden(agentLayout.created_at))}
            />
          </span>
        </span>
      )
    },
  },
  {
    accessorKey: "status",
    header: "Status",
    cell: ({ row: { original: agent } }) => (
      <span className="flex flex-col">
        <Status {...statuses.agent[agent.status]} message={agent.status_message} />
        {agent.observed_at ? (
          <span className="text-xs text-muted-foreground">
            Offline, seen <RelativeDateTime value={agent.observed_at} />
          </span>
        ) : null}
      </span>
    ),
  },
  {
    accessorKey: "created_by",
    header: "Created by",
    cell: ({ row }) => <UserAvatar {...row.original.created_by} />,
  },
  {
    accessorKey: "last_modified_by",
    header: "Modified by",
    cell: ({ row }) => <UserAvatar {...row.original.last_modified_by} />,
  },
  {
    accessorKey: "created_at",
    enableSorting: true,
    header: "Created at",
    cell: ({ row }) => <RelativeDateTime value={row.getValue("created_at")} />,
  },
  { id: "actions", cell: AgentActions },
]

function AgentActions({ row }: CellContext<AdminTableFeatures, Agent, unknown>) {
  const context = React.useContext(AgentTableContext)
  if (!context) throw new Error("AgentTableContext is missing")
  const {
    deleteAgentAction,
    immutableSkills,
    sandboxes,
    initialNextSandboxPageToken,
    actionScope,
  } = context
  const agent = row.original
  const [deleteOpen, setDeleteOpen] = React.useState(false)
  const [editOpen, setEditOpen] = React.useState(false)

  return (
    <div className="flex justify-end">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="icon" className="size-8">
            <span className="sr-only">Open menu</span>
            <MoreHorizontal />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          {agent.capabilities.use && (
            <DropdownMenuItem asChild>
              <Link
                prefetch={false}
                href={`${actionScope.workspacePath}/sessions/new?agent=${encodeURIComponent(agent.name)}`}
              >
                <MessageCircle />
                New chat
              </Link>
            </DropdownMenuItem>
          )}
          <DropdownMenuItem asChild>
            <Link href={`${actionScope.workspacePath}/agents/${encodeURIComponent(agent.name)}`}>
              <Settings />
              Settings
            </Link>
          </DropdownMenuItem>
          {agent.capabilities.modify ? (
            <DropdownMenuItem
              disabled={agent.observed_at !== undefined}
              onSelect={() => setEditOpen(true)}
            >
              <Pencil />
              Edit
            </DropdownMenuItem>
          ) : null}
          {agent.capabilities.delete ? (
            <DropdownMenuItem variant="destructive" onSelect={() => setDeleteOpen(true)}>
              <Trash2 />
              Delete
            </DropdownMenuItem>
          ) : null}
        </DropdownMenuContent>
      </DropdownMenu>
      {agent.capabilities.modify ? (
        <AgentDialog
          actionScope={actionScope}
          agent={agent}
          immutableSkills={immutableSkills}
          sandboxes={sandboxes}
          initialNextSandboxPageToken={initialNextSandboxPageToken}
          open={editOpen}
          onOpenChangeAction={setEditOpen}
        />
      ) : null}
      {agent.capabilities.delete ? (
        <ConfirmDeleteDialog
          open={deleteOpen}
          onOpenChange={setDeleteOpen}
          title={`Delete ${agent.name}?`}
          description="Deleting this Agent permanently removes it with its chats, workflows, schedules and their run history, secrets and shares. You cannot undo this action."
          action={deleteAgentAction.bind(null, agent.name, agent.created_at)}
          success="Agent deletion queued"
        />
      ) : null}
    </div>
  )
}
