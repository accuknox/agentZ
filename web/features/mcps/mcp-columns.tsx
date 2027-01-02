"use client"

import { ConfirmDeleteDialog } from "@/components/confirm-delete-dialog"

import * as React from "react"
import { RelativeDateTime } from "@/components/ui/table"
import type { ColumnDef } from "@tanstack/react-table"
import {
  type AdminColumnLayout,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { cn } from "@/lib/utils"
import { CircleX, Eye, MoreHorizontal, Trash2 } from "lucide-react"
import type { McpConnectionSummary } from "@/lib/gateway/client"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { UserAvatar } from "@/components/ui/avatar"
import { Status, statuses } from "@/components/status"
import type { FormState } from "@/data/types"
import { CredentialProgress } from "@/features/credentials/credential-progress"
import { renderMcpServerIcon } from "./catalog"
import type { McpSealing } from "./sealing"

export const mcpColumnLayout = {
  name: { minWidth: 224 },
  auth_mode: { minWidth: 96, width: 96, hiddenBelow: "@3xl", fold: true },
  status: { minWidth: 152, width: 152, hiddenBelow: "@md", fold: true },
  endpoint: { contentMaxWidth: 320, minWidth: 200, hiddenBelow: "@4xl" },
  created_by: { minWidth: 96, width: 96, hiddenBelow: "@6xl" },
  last_modified_by: { minWidth: 104, width: 104, hiddenBelow: "@6xl" },
  age: { minWidth: 104, width: 104, hiddenBelow: "@2xl" },
  actions: { align: "end", minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

export function createMcpColumns(actions: {
  sealing?: McpSealing
  showOrganization: boolean
  onViewAction: (connection: McpConnectionSummary) => void
  deleteMcpAction: (name: string, state: FormState, formData: FormData) => Promise<FormState>
}): ColumnDef<AdminTableFeatures, McpConnectionSummary>[] {
  return [
    {
      accessorKey: "name",
      enableSorting: true,
      header: "Name",
      cell: ({ row }) => (
        <McpNameCell connection={row.original} showOrganization={actions.showOrganization} />
      ),
    },
    {
      id: "auth_mode",
      header: "Auth type",
      accessorFn: (row) => row.auth_mode,
      cell: ({ row }) => row.original.auth_mode,
    },
    {
      id: "status",
      header: "Status",
      accessorFn: (row) => row.status,
      cell: ({ row }) => (
        <div className="flex flex-col gap-1">
          <McpStatus connection={row.original} />
        </div>
      ),
    },
    {
      id: "endpoint",
      header: "Endpoint",
      accessorFn: (row) => row.endpoint_url,
      cell: ({ row }) => (
        <span
          className="block min-w-0 truncate text-muted-foreground"
          title={row.original.endpoint_url}
        >
          {row.original.endpoint_url}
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
      id: "age",
      accessorKey: "created_at",
      enableSorting: true,
      header: "Age",
      cell: ({ row }) => <RelativeDateTime value={row.original.created_at} />,
    },
    {
      id: "actions",
      cell: ({ row }) => (
        <McpActions
          connection={row.original}
          sealing={actions.sealing}
          deleteMcpAction={actions.deleteMcpAction}
          onViewAction={actions.onViewAction}
        />
      ),
    },
  ]
}

function McpStatus({ connection }: { connection: McpConnectionSummary }) {
  return (
    <>
      {connection.revision ? (
        <Status {...statuses.mcp[connection.status]} message={connection.message} />
      ) : null}
      <CredentialProgress credential={connection.credential} />
    </>
  )
}

function McpNameCell({
  connection,
  showOrganization,
}: {
  connection: McpConnectionSummary
  showOrganization: boolean
}) {
  return (
    <div className="flex min-w-0 flex-col">
      <div className="flex min-w-0 items-center gap-2">
        {renderMcpServerIcon(connection.endpoint_url, {
          "aria-hidden": true,
          className: "size-4 shrink-0",
        })}
        <span className="min-w-0 truncate font-medium">{connection.name}</span>
        {showOrganization && connection.scope === "Organisation" ? (
          <Badge variant="secondary">Organization</Badge>
        ) : null}
      </div>
      <div className={cn("flex items-center gap-2", whileHidden(mcpColumnLayout.auth_mode))}>
        <span className={cn("flex gap-2", whileHidden(mcpColumnLayout.status))}>
          <McpStatus connection={connection} />
        </span>
        <span className="text-xs text-muted-foreground">{connection.auth_mode}</span>
      </div>
    </div>
  )
}

function McpActions({
  connection,
  deleteMcpAction,
  onViewAction,
  sealing,
}: {
  connection: McpConnectionSummary
  sealing?: McpSealing
  deleteMcpAction: (name: string, state: FormState, formData: FormData) => Promise<FormState>
  onViewAction: (connection: McpConnectionSummary) => void
}) {
  const [open, setOpen] = React.useState<"cancel" | "delete">()
  const [operation, setOperation] = React.useState("")
  const { credential } = connection
  const canCancel = sealing && credential?.can_cancel
  if (!connection.revision && !canCancel) return null
  const close = () => setOpen(undefined)

  return (
    <div
      className="flex justify-end"
      onClick={(event) => {
        event.stopPropagation()
      }}
      onKeyDown={(event) => {
        event.stopPropagation()
      }}
    >
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="icon" className="size-8">
            <span className="sr-only">Open menu</span>
            <MoreHorizontal />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuGroup>
            {connection.revision ? (
              <DropdownMenuItem
                onSelect={() => {
                  onViewAction(connection)
                }}
              >
                <Eye />
                View
              </DropdownMenuItem>
            ) : null}
            {canCancel ? (
              <DropdownMenuItem onSelect={() => setOpen("cancel")}>
                <CircleX />
                Cancel saved token
              </DropdownMenuItem>
            ) : null}
            {connection.can_delete && connection.revision ? (
              <DropdownMenuItem
                variant="destructive"
                onSelect={() => {
                  setOperation(crypto.randomUUID())
                  setOpen("delete")
                }}
              >
                <Trash2 />
                Delete
              </DropdownMenuItem>
            ) : null}
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      <ConfirmDeleteDialog
        open={open === "delete"}
        onOpenChange={close}
        title={`Delete ${connection.name}?`}
        description={
          sealing
            ? `Deleting this MCP connection also removes its stored credentials. If ${sealing.clusterName} is disconnected, agents there can keep using it until it reconnects.`
            : "Deleting this MCP connection also removes its stored credentials."
        }
        action={deleteMcpAction.bind(null, connection.name)}
        fields={{ operation, revision: connection.revision }}
        success={sealing ? "MCP connection removal requested" : "MCP connection deleted"}
      />
      {canCancel && credential ? (
        <ConfirmDeleteDialog
          open={open === "cancel"}
          onOpenChange={close}
          title={`Cancel the saved token for ${connection.name}?`}
          description={
            credential.purpose === "replace"
              ? "The encrypted token is discarded unless the cluster is already using it. The current token stays in use."
              : "The encrypted token and its connection are discarded unless the cluster is already using them."
          }
          action={sealing.cancelAction}
          confirm="Discard token"
          fields={{ id: credential.id, name: connection.name, purpose: credential.purpose }}
          success="Cancellation requested"
        />
      ) : null}
    </div>
  )
}
