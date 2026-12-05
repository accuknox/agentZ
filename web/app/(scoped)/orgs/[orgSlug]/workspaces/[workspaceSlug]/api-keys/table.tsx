"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import * as React from "react"
import { useRouter } from "next/navigation"
import { MoreHorizontal, Trash2, CircleAlert } from "lucide-react"
import { toast } from "sonner"
import type { ColumnDef } from "@tanstack/react-table"
import { useTable } from "@tanstack/react-table"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { AlertDescription, Alert } from "@/components/ui/alert"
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
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { EmptyValue, RelativeDateTime } from "@/components/ui/table"
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip"
import type { UserAPIKey } from "@/data/api-key.queries"
import type { DeleteAPIKeyFormState } from "@/data/types"
import { cn } from "@/lib/utils"

// Narrow tables fold the key under the name.
const columnLayout = {
  name: { minWidth: 144 },
  workspace: { minWidth: 128, contentMaxWidth: 160, hiddenBelow: "@4xl" },
  key: { minWidth: 128, width: 128, hiddenBelow: "@md", fold: true },
  targets: { contentMaxWidth: 288, minWidth: 208, hiddenBelow: "@2xl" },
  status: { minWidth: 96, width: 96 },
  expiresAt: { minWidth: 104, width: 104, hiddenBelow: "@3xl" },
  age: { minWidth: 128, width: 128, hiddenBelow: "@5xl" },
  actions: { align: "end", minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

type DeleteAPIKeyAction = (
  state: DeleteAPIKeyFormState,
  formData: FormData
) => Promise<DeleteAPIKeyFormState>

const keyHint = (key: UserAPIKey) => `${key.prefix || "key_"}...${key.id.slice(-6)}`

export function APIKeysTable({
  canDelete,
  deleteAPIKeyAction,
  keys,
  loading,
}: {
  canDelete: boolean
  deleteAPIKeyAction: DeleteAPIKeyAction
  keys: UserAPIKey[]
  loading?: boolean
}) {
  "use no memo"

  const columns = React.useMemo<ColumnDef<AdminTableFeatures, UserAPIKey>[]>(
    () => [
      {
        id: "name",
        header: "Name",
        cell: ({ row }) => (
          <span className="flex min-w-0 flex-col">
            <span className="truncate" title={row.original.name || undefined}>
              {row.original.name || <EmptyValue />}
            </span>
            <code
              className={cn(
                "truncate text-xs text-muted-foreground",
                whileHidden(columnLayout.key)
              )}
            >
              {keyHint(row.original)}
            </code>
          </span>
        ),
      },
      {
        id: "workspace",
        header: "Workspace",
        cell: ({ row }) => (
          <span className="block truncate" title={row.original.workspaceName}>
            {row.original.workspaceName}
          </span>
        ),
      },
      {
        id: "key",
        header: "Key",
        cell: ({ row }) => <code>{keyHint(row.original)}</code>,
      },
      {
        id: "targets",
        header: "Targets",
        cell: ({ row }) => <APIKeyTargets targets={row.original.targets} />,
      },
      {
        id: "status",
        header: "Status",
        cell: ({ row }) => <APIKeyStatus apiKey={row.original} />,
      },
      {
        id: "expiresAt",
        header: "Expires",
        cell: ({ row }) =>
          row.original.expiresAt ? (
            <RelativeDateTime value={row.original.expiresAt} />
          ) : (
            <EmptyValue />
          ),
      },
      {
        id: "age",
        header: "Age",
        cell: ({ row }) => <RelativeDateTime value={row.original.createdAt} />,
      },
      {
        id: "actions",
        cell: ({ row }) =>
          canDelete && !row.original.revokedAt ? (
            <DeleteAPIKeyButton deleteAPIKeyAction={deleteAPIKeyAction} keyID={row.original.id} />
          ) : null,
      },
    ],
    [canDelete, deleteAPIKeyAction]
  )

  const table = useTable({ data: keys, columns, features: adminTableFeatures })

  return (
    <AdminDataGrid
      ariaLabel="API keys"
      emptyState={<AdministrationState kind="empty" title="No API keys" />}
      layout={columnLayout}
      loading={loading}
      loadingRows={3}
      rows={keys}
      table={table}
    />
  )
}

function APIKeyTargets({ targets }: { targets: UserAPIKey["targets"] }) {
  const workflowsByAgent = new Map<string, string[]>()
  const agentNames: string[] = []
  for (const target of targets) {
    if (target.targetType === "agent") {
      agentNames.push(target.agentName)
      continue
    }
    const workflowNames = workflowsByAgent.get(target.agentName) ?? []
    workflowNames.push(target.workflowName)
    workflowsByAgent.set(target.agentName, workflowNames)
  }

  const details = [
    ...agentNames.toSorted(),
    ...[...workflowsByAgent]
      .toSorted(([left], [right]) => left.localeCompare(right))
      .map(([agentName, workflowNames]) => `${agentName}: ${workflowNames.toSorted().join(", ")}`),
  ]
  if (!details.length) return <EmptyValue />
  const summary =
    details.length <= 2
      ? details.join(", ")
      : `${details.slice(0, 2).join(", ")}, +${details.length - 2}`

  return (
    <TooltipProvider>
      <Tooltip>
        <TooltipTrigger asChild>
          <code className="block max-w-72 cursor-default truncate">{summary}</code>
        </TooltipTrigger>
        <TooltipContent sideOffset={6} className="max-w-96 whitespace-pre-line">
          {details.join("\n")}
        </TooltipContent>
      </Tooltip>
    </TooltipProvider>
  )
}

function APIKeyStatus({ apiKey }: { apiKey: UserAPIKey }) {
  if (apiKey.revokedAt) {
    return (
      <Status
        {...statuses.apiKey.revoked}
        message={apiKey.revokedReason ?? "Workspace access was revoked."}
      />
    )
  }
  if (!apiKey.enabled) return <Status {...statuses.apiKey.disabled} />
  if (apiKey.expired) return <Status {...statuses.apiKey.expired} />
  return <Status {...statuses.apiKey.active} />
}

function DeleteAPIKeyButton({
  deleteAPIKeyAction,
  keyID,
}: {
  deleteAPIKeyAction: DeleteAPIKeyAction
  keyID: string
}) {
  const router = useRouter()
  const [open, setOpen] = React.useState(false)
  const [state, action, pending] = React.useActionState(deleteAPIKeyAction, {})
  const shown = open && !state.success

  React.useEffect(() => {
    if (!state.success) {
      return
    }
    toast.success("API key revoked")
    React.startTransition(() => router.refresh())
  }, [router, state.success])

  return (
    <>
      <div className="flex justify-end">
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon" className="size-8">
              <span className="sr-only">Open API key menu</span>
              <MoreHorizontal />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuGroup>
              <DropdownMenuItem
                variant="destructive"
                onSelect={(event) => {
                  event.preventDefault()
                  setOpen(true)
                }}
              >
                <Trash2 />
                Revoke
              </DropdownMenuItem>
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
      <Dialog open={shown} onOpenChange={setOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Revoke API key?</DialogTitle>
            <DialogDescription>
              Revoking this key immediately denies every request that uses it.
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
              <input type="hidden" name="keyID" value={keyID} />
              <LoadingButton pending={pending} type="submit" variant="destructive">
                <Trash2 data-icon="inline-start" />
                Revoke
              </LoadingButton>
            </form>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
