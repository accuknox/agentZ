"use client"

import { ConfirmDeleteDialog } from "@/components/confirm-delete-dialog"

import * as React from "react"
import dynamic from "next/dynamic"
import { type ColumnDef, type OnChangeFn, type SortingState, useTable } from "@tanstack/react-table"
import {
  type AdminColumnLayout,
  type AdminTableFeatures,
  AdminDataGrid,
  adminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { cn } from "@/lib/utils"
import { CircleX, KeyRound, MoreHorizontal, Trash2 } from "lucide-react"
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
import type { FormState, PutSecretFormState } from "@/data/types"
import { CredentialProgress } from "@/features/credentials/credential-progress"
import type { SaveLoginInput } from "./actions"
import { ReplaceSecretSheet } from "./replace-secret-sheet"
import type { SecretSealing } from "./sealing"

const LoginSheet = dynamic(() => import("./login-sheet").then((m) => m.LoginSheet))

const secretColumnLayout = {
  key: { minWidth: 224, contentMaxWidth: 288 },
  type: { minWidth: 96, width: 96, hiddenBelow: "@3xl", fold: true },
  status: { minWidth: 152, width: 152, hiddenBelow: "@md", fold: true },
  hosts: { minWidth: 192, contentMaxWidth: 320, hiddenBelow: "@4xl" },
  created_by: { minWidth: 112, width: 112, hiddenBelow: "@5xl" },
  last_modified_by: { minWidth: 112, width: 112, hiddenBelow: "@5xl" },
  age: { minWidth: 112, width: 112, hiddenBelow: "@2xl" },
  actions: { align: "end", minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

export const secretRowId = (secret: SecretListItem) => secret.key

type DeleteAction = (state: FormState, form: FormData) => Promise<FormState>
type Actions = {
  agentName: string
  deleteAction?: DeleteAction
  saveLoginAction?: (input: SaveLoginInput) => Promise<PutSecretFormState>
  sealing?: SecretSealing
}
const SecretActionsContext = React.createContext<Actions>({ agentName: "" })

export function SecretGrid({
  agentName,
  deleteAction,
  emptyState,
  onSortingChange,
  pagination,
  rows,
  saveLoginAction,
  sealing,
  sorting,
}: Actions & {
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
    state: {
      sorting,
      columnVisibility: { actions: Boolean(deleteAction || saveLoginAction || sealing) },
    },
  })
  return (
    <SecretActionsContext value={{ agentName, deleteAction, saveLoginAction, sealing }}>
      <AdminDataGrid
        ariaLabel="Secrets"
        emptyState={emptyState}
        layout={secretColumnLayout}
        loading={!rows}
        pagination={pagination}
        rows={data}
        table={table}
      />
    </SecretActionsContext>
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
          <span className={cn("flex gap-2", whileHidden(secretColumnLayout.status))}>
            <SecretStatus item={row.original} />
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
      <div className="flex flex-col gap-1">
        <SecretStatus item={row.original} />
      </div>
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

function SecretStatus({ item }: { item: SecretListItem }) {
  return (
    <>
      <Status {...statuses.secret[item.status]} message={item.message} />
      <CredentialProgress credential={item.credential} />
    </>
  )
}

function SecretActions({ item }: { item: SecretListItem }) {
  const { agentName, deleteAction, saveLoginAction, sealing } = React.use(SecretActionsContext)
  const [open, setOpen] = React.useState<"cancel" | "delete" | "replace">()
  const { credential } = item
  const isLogin = item.type === "login"
  const canReplace =
    (isLogin ? saveLoginAction : sealing && item.type === "static") &&
    (!sealing || credential?.state === "active")
  const canCancel = sealing && credential?.can_cancel
  const canDelete = deleteAction && credential?.state !== "removing"
  if (!canReplace && !canCancel && !canDelete) return null
  const close = () => setOpen(undefined)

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
          {canReplace ? (
            <DropdownMenuItem onSelect={() => setOpen("replace")}>
              <KeyRound />
              {isLogin ? "Replace login" : "Replace value"}
            </DropdownMenuItem>
          ) : null}
          {canCancel ? (
            <DropdownMenuItem onSelect={() => setOpen("cancel")}>
              <CircleX />
              Cancel saved value
            </DropdownMenuItem>
          ) : null}
          {canDelete ? (
            <DropdownMenuItem variant="destructive" onSelect={() => setOpen("delete")}>
              <Trash2 />
              Delete
            </DropdownMenuItem>
          ) : null}
        </DropdownMenuContent>
      </DropdownMenu>
      {deleteAction ? (
        <ConfirmDeleteDialog
          open={open === "delete"}
          onOpenChange={close}
          title={`Delete ${item.key}?`}
          description={[
            sealing
              ? `The control plane revokes access to this secret immediately. If ${sealing.clusterName} is disconnected, agents there can keep using it until it reconnects.`
              : "Deleting this secret removes it permanently.",
            isLogin && "The agent stays signed in to websites until their sessions end.",
          ]
            .filter(Boolean)
            .join(" ")}
          action={deleteAction}
          success={sealing ? "Secret removal requested" : "Secret deleted"}
          fields={{ key: item.key }}
        />
      ) : null}
      {sealing && credential ? (
        <ConfirmDeleteDialog
          open={open === "cancel"}
          onOpenChange={close}
          title={`Cancel the saved value for ${item.key}?`}
          description={
            credential.purpose === "replace"
              ? "The encrypted value is discarded unless the cluster is already using it. The current value stays in use."
              : "The encrypted value and its secret are discarded unless the cluster is already using them."
          }
          action={sealing.cancelAction.bind(null, agentName)}
          confirm="Discard value"
          success="Cancellation requested"
          fields={{ id: credential.id }}
        />
      ) : null}
      {saveLoginAction && isLogin && open === "replace" ? (
        <LoginSheet
          agentName={agentName}
          item={item}
          onClose={close}
          saveAction={saveLoginAction}
          sealing={sealing}
        />
      ) : null}
      {sealing && !isLogin && open === "replace" ? (
        <ReplaceSecretSheet agentName={agentName} item={item} onClose={close} sealing={sealing} />
      ) : null}
    </div>
  )
}
