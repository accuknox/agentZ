"use client"

import { ConfirmDeleteDialog } from "@/components/confirm-delete-dialog"

import * as React from "react"
import { type ColumnDef, type OnChangeFn, type SortingState, useTable } from "@tanstack/react-table"
import {
  type AdminColumnLayout,
  type AdminTableFeatures,
  AdminDataGrid,
  adminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { cn } from "@/lib/utils"
import { MoreHorizontal, Trash2 } from "lucide-react"
import type { SecretListItem } from "@/lib/gateway/client"
import { RelativeDateTime } from "@/components/ui/table"
import { Status, statuses } from "@/components/status"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { UserAvatar } from "@/components/ui/avatar"
import type { FormState } from "@/data/types"

const secretColumnLayout = {
  key: { minWidth: 224, contentMaxWidth: 288 },
  type: { minWidth: 96, width: 96, hiddenBelow: "@3xl", fold: true },
  status: { minWidth: 112, width: 112, hiddenBelow: "@md", fold: true },
  hosts: { minWidth: 192, contentMaxWidth: 320, hiddenBelow: "@4xl" },
  created_by: { minWidth: 112, width: 112, hiddenBelow: "@5xl" },
  last_modified_by: { minWidth: 112, width: 112, hiddenBelow: "@5xl" },
  age: { minWidth: 112, width: 112, hiddenBelow: "@2xl" },
  actions: { align: "end", minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

export const secretRowId = (secret: SecretListItem) => secret.key

type DeleteAction = (state: FormState, form: FormData) => Promise<FormState>
const DeleteSecret = React.createContext<DeleteAction | undefined>(undefined)

export function SecretGrid({
  deleteAction,
  emptyState,
  onSortingChange,
  pagination,
  rows,
  sorting,
}: {
  deleteAction?: DeleteAction
  emptyState: React.ReactNode
  onSortingChange: OnChangeFn<SortingState>
  pagination?: React.ReactNode
  rows?: SecretListItem[]
  sorting: SortingState
}) {
  "use no memo"

  const data = rows ?? []
  const table = useTable({
    data,
    columns,
    features: adminTableFeatures,
    getRowId: secretRowId,
    manualSorting: true,
    onSortingChange,
    state: { sorting, columnVisibility: { actions: Boolean(deleteAction) } },
  })
  return (
    <DeleteSecret value={deleteAction}>
      <AdminDataGrid
        ariaLabel="Secrets"
        emptyState={emptyState}
        layout={secretColumnLayout}
        loading={!rows}
        pagination={pagination}
        rows={data}
        table={table}
      />
    </DeleteSecret>
  )
}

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
          <span className={cn("flex", whileHidden(secretColumnLayout.status))}>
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
    cell: ({ row }) => <SecretActions item={row.original} />,
  },
]

function SecretActions({ item }: { item: SecretListItem }) {
  const deleteSecret = React.use(DeleteSecret)
  const [open, setOpen] = React.useState(false)
  if (!deleteSecret) return null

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
          <DropdownMenuItem variant="destructive" onSelect={() => setOpen(true)}>
            <Trash2 />
            Delete
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <ConfirmDeleteDialog
        open={open}
        onOpenChange={setOpen}
        title={`Delete ${item.key}?`}
        description="Deleting this secret removes it permanently."
        action={deleteSecret}
        success="Secret deleted"
        fields={{ key: item.key }}
      />
    </div>
  )
}
