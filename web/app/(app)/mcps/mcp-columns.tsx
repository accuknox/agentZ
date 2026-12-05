"use client"

import { HoldToConfirm } from "@/components/interior/hold-to-confirm"

import * as React from "react"
import { RelativeDateTime } from "@/components/ui/table"
import type { ColumnDef } from "@tanstack/react-table"
import {
  type AdminColumnLayout,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { cn } from "@/lib/utils"
import { Eye, MoreHorizontal, Trash2, CircleAlert } from "lucide-react"
import type { McpConnectionSummary } from "@/lib/gateway/client"
import { AlertDescription, Alert } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { UserAvatar } from "@/components/ui/avatar"
import { toast } from "sonner"
import { Status, statuses } from "@/components/status"
import type { DeleteMcpFormState } from "@/data/mcp.actions"
import { renderMcpServerIcon } from "./catalog"

export const mcpColumnLayout = {
  name: { minWidth: 224 },
  auth_mode: { minWidth: 96, width: 96, hiddenBelow: "@3xl", fold: true },
  status: { minWidth: 112, width: 112, hiddenBelow: "@md", fold: true },
  endpoint: { contentMaxWidth: 320, minWidth: 200, hiddenBelow: "@4xl" },
  created_by: { minWidth: 96, width: 96, hiddenBelow: "@6xl" },
  last_modified_by: { minWidth: 104, width: 104, hiddenBelow: "@6xl" },
  age: { minWidth: 104, width: 104, hiddenBelow: "@2xl" },
  actions: { align: "end", minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

export function createMcpColumns(actions: {
  showOrganization: boolean
  onViewAction: (connection: McpConnectionSummary) => void
  deleteMcpAction: (
    name: string,
    state: DeleteMcpFormState,
    formData: FormData
  ) => Promise<DeleteMcpFormState>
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
      accessorFn: (row) => row.auth_mode.toLowerCase(),
      cell: ({ row }) => <span className="capitalize">{row.original.auth_mode.toLowerCase()}</span>,
    },
    {
      id: "status",
      header: "Status",
      accessorFn: (row) => row.status,
      cell: ({ row }) => (
        <Status {...statuses.mcp[row.original.status]} message={row.original.message} />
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
          deleteMcpAction={actions.deleteMcpAction}
          onViewAction={actions.onViewAction}
        />
      ),
    },
  ]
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
          "aria-hidden": "true",
          className: "size-4 shrink-0",
        })}
        <span className="min-w-0 truncate font-medium">{connection.name}</span>
        {showOrganization && connection.scope === "Organisation" ? (
          <Badge variant="secondary">Organization</Badge>
        ) : null}
      </div>
      <div className={cn("flex items-center gap-2", whileHidden(mcpColumnLayout.auth_mode))}>
        <span className={whileHidden(mcpColumnLayout.status)}>
          <Status {...statuses.mcp[connection.status]} message={connection.message} />
        </span>
        <span className="text-xs text-muted-foreground capitalize">
          {connection.auth_mode.toLowerCase()}
        </span>
      </div>
    </div>
  )
}

function McpActions({
  connection,
  deleteMcpAction,
  onViewAction,
}: {
  connection: McpConnectionSummary
  deleteMcpAction: (
    name: string,
    state: DeleteMcpFormState,
    formData: FormData
  ) => Promise<DeleteMcpFormState>
  onViewAction: (connection: McpConnectionSummary) => void
}) {
  const [deleteOpen, setDeleteOpen] = React.useState(false)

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
            <DropdownMenuItem
              onSelect={() => {
                onViewAction(connection)
              }}
            >
              <Eye />
              View
            </DropdownMenuItem>
            {connection.can_delete ? (
              <DropdownMenuItem
                variant="destructive"
                onSelect={(event) => {
                  event.preventDefault()
                  setDeleteOpen(true)
                }}
              >
                <Trash2 />
                Delete
              </DropdownMenuItem>
            ) : null}
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      <DeleteMcpDialog
        connection={connection}
        deleteMcpAction={deleteMcpAction}
        open={deleteOpen}
        setOpen={setDeleteOpen}
      />
    </div>
  )
}

function DeleteMcpDialog({
  connection,
  deleteMcpAction,
  open,
  setOpen,
}: {
  connection: McpConnectionSummary
  deleteMcpAction: (
    name: string,
    state: DeleteMcpFormState,
    formData: FormData
  ) => Promise<DeleteMcpFormState>
  open: boolean
  setOpen: React.Dispatch<React.SetStateAction<boolean>>
}) {
  const [state, action, pending] = React.useActionState(
    deleteMcpAction.bind(null, connection.name),
    {}
  )

  React.useEffect(() => {
    if (state.success) {
      toast.success("MCP connection deleted")
      setOpen(false)
    }
  }, [setOpen, state.success])

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete {connection.name}?</DialogTitle>
          <DialogDescription>
            Deleting this MCP connection also removes its stored credentials.
          </DialogDescription>
        </DialogHeader>
        {state.error ? (
          <Alert variant="destructive">
            <CircleAlert aria-hidden="true" />
            <AlertDescription>{state.error.message}</AlertDescription>
          </Alert>
        ) : null}
        <DialogFooter>
          <DialogClose asChild>
            <Button type="button" variant="outline" disabled={pending}>
              Cancel
            </Button>
          </DialogClose>
          <form action={action}>
            <HoldToConfirm pending={pending} type="submit" variant="destructive">
              <Trash2 />
              Hold to delete
            </HoldToConfirm>
          </form>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
