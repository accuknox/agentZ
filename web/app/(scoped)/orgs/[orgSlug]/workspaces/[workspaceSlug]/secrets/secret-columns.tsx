"use client"

import { HoldToConfirm } from "@/components/interior/hold-to-confirm"

import * as React from "react"
import type { ColumnDef } from "@tanstack/react-table"
import {
  type AdminColumnLayout,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { cn } from "@/lib/utils"
import { MoreHorizontal, Trash2, CircleAlert } from "lucide-react"
import type { SecretListItem } from "@/lib/gateway/client"
import { AlertDescription, Alert } from "@/components/ui/alert"
import { RelativeDateTime } from "@/components/ui/table"
import { Status, statuses } from "@/components/status"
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
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { UserAvatar } from "@/components/ui/avatar"
import { toast } from "sonner"
import type { DeleteSecretFormAction } from "@/data/types"

export const secretColumnLayout = {
  key: { minWidth: 224, contentMaxWidth: 288 },
  type: { minWidth: 96, width: 96, hiddenBelow: "@3xl", fold: true },
  status: { minWidth: 112, width: 112, hiddenBelow: "@md", fold: true },
  hosts: { minWidth: 192, contentMaxWidth: 320, hiddenBelow: "@4xl" },
  created_by: { minWidth: 112, width: 112, hiddenBelow: "@5xl" },
  last_modified_by: { minWidth: 112, width: 112, hiddenBelow: "@5xl" },
  age: { minWidth: 112, width: 112, hiddenBelow: "@2xl" },
  actions: { align: "end", minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

export function createSecretColumns(
  agentName: string,
  deleteSecretAction: DeleteSecretFormAction,
  canDelete: boolean
): ColumnDef<AdminTableFeatures, SecretListItem>[] {
  const columns: ColumnDef<AdminTableFeatures, SecretListItem>[] = [
    {
      accessorKey: "key",
      enableSorting: true,
      header: "Key",
      cell: ({ row }) => (
        <div className="flex min-w-0 flex-col">
          <span className="block min-w-0 truncate font-mono text-sm" title={row.original.key}>
            {row.original.key}
          </span>
          <div className={cn("flex items-center gap-2", whileHidden(secretColumnLayout.type))}>
            <span className={whileHidden(secretColumnLayout.status)}>
              <Status {...statuses.secret[row.original.status]} message={row.original.message} />
            </span>
            <span className="text-xs text-muted-foreground capitalize">{row.original.type}</span>
          </div>
        </div>
      ),
    },
    {
      accessorKey: "type",
      header: "Type",
      cell: ({ row }) => (
        <span className="text-sm whitespace-nowrap capitalize">{row.original.type}</span>
      ),
    },
    {
      accessorKey: "status",
      header: "Status",
      cell: ({ row }) => (
        <Status {...statuses.secret[row.original.status]} message={row.original.message} />
      ),
    },
    {
      accessorKey: "hosts",
      header: "Hosts",
      cell: ({ row }) => {
        const hosts = row.original.hosts.join(" / ")

        return (
          <span
            className="block min-w-0 truncate font-mono text-xs text-muted-foreground"
            title={hosts}
          >
            {hosts}
          </span>
        )
      },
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
        <SecretActions
          agentName={agentName}
          item={row.original}
          deleteSecretAction={deleteSecretAction}
        />
      ),
    },
  ]
  if (!canDelete) columns.pop()
  return columns
}

function SecretActions({
  agentName,
  item,
  deleteSecretAction,
}: {
  agentName: string
  item: SecretListItem
  deleteSecretAction: DeleteSecretFormAction
}) {
  const [open, setOpen] = React.useState(false)

  return (
    <div className="flex justify-end">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="icon" className="size-8">
            <span className="sr-only">Open secret menu</span>
            <MoreHorizontal />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuItem
            variant="destructive"
            onSelect={(event) => {
              event.preventDefault()
              setOpen(true)
            }}
          >
            <Trash2 />
            Delete
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <DeleteSecretDialog
        agentName={agentName}
        item={item}
        deleteSecretAction={deleteSecretAction}
        open={open}
        setOpen={setOpen}
      />
    </div>
  )
}

function DeleteSecretDialog({
  agentName,
  item,
  deleteSecretAction,
  open,
  setOpen,
}: {
  agentName: string
  item: SecretListItem
  deleteSecretAction: DeleteSecretFormAction
  open: boolean
  setOpen: (open: boolean) => void
}) {
  const [state, action, pending] = React.useActionState(
    deleteSecretAction.bind(null, agentName),
    {}
  )

  React.useEffect(() => {
    if (state.success) {
      toast.success("Secret deleted")
      setOpen(false)
    }
  }, [setOpen, state.success])

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete {item.key}?</DialogTitle>
          <DialogDescription>Deleting this secret removes it permanently.</DialogDescription>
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
            <input type="hidden" name="key" value={item.key} readOnly />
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
