"use client"

import { LoadingButton } from "@/components/interior/loading-button"
import * as React from "react"
import { toast } from "sonner"
import Bowser from "bowser"
import {
  Arc,
  BraveBrowser,
  Chrome,
  Chromium,
  DuckDuckGo,
  Edge,
  Firefox,
  Opera,
  Safari,
} from "@ridemountainpig/svgl-react"
import type { ColumnDef, SortingState } from "@tanstack/react-table"
import { useTable } from "@tanstack/react-table"
import { Globe, LogOut, Monitor, MoreHorizontal, CircleAlert } from "lucide-react"
import { deleteSessionFormAction } from "@/data/session.actions"
import type { DeleteSessionFormState } from "@/data/types"
import { AdministrationState } from "@/components/administration"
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
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { EmptyValue, RelativeDateTime } from "@/components/ui/table"
import type { SVGProps } from "react"
import type { schema } from "@/db"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { useServerSorting } from "@/lib/use-token-pagination"
import { cn } from "@/lib/utils"

type SessionRow = Pick<
  typeof schema.sessions.$inferSelect,
  "createdAt" | "token" | "updatedAt" | "userAgent"
>
type SessionSortBy = "created_at" | "updated_at"

export type SessionSorting = { sort_by: SessionSortBy; sort_order: "asc" | "desc" }

// Narrow tables fold Created under the device.
const layout = {
  device: { minWidth: 176 },
  updatedAt: { minWidth: 112, width: 160 },
  createdAt: { minWidth: 112, width: 160, hiddenBelow: "@lg", fold: true },
  actions: { minWidth: 64, width: 64, align: "end" },
} satisfies Record<string, AdminColumnLayout>

const browserIcons: Record<string, React.ComponentType<SVGProps<SVGSVGElement>>> = {
  Arc,
  "Brave Browser": BraveBrowser,
  Chrome,
  Chromium,
  "DuckDuckGo Browser": DuckDuckGo,
  Edge,
  Firefox,
  Opera,
  Safari,
}

/** Lists the user's active sessions, or their loading rows while `sessions` is pending. */
export function SessionsTable({
  sessions,
  sorting: { sort_by, sort_order },
}: {
  sessions?: { currentToken: string; rows: SessionRow[] }
  sorting: SessionSorting
}) {
  "use no memo"

  const sorting: SortingState = [
    { id: sort_by === "created_at" ? "createdAt" : "updatedAt", desc: sort_order === "desc" },
  ]
  const { onSortingChange } = useServerSorting({
    fields: { createdAt: "created_at", updatedAt: "updated_at" } satisfies Record<
      string,
      SessionSortBy
    >,
    sorting,
  })
  const currentToken = sessions?.currentToken
  const rows = sessions?.rows ?? []

  const columns = React.useMemo<ColumnDef<AdminTableFeatures, SessionRow>[]>(
    () => [
      {
        id: "device",
        header: "Device",
        cell: ({ row }) => <SessionDevice session={row.original} />,
      },
      {
        id: "updatedAt",
        accessorFn: (row) => row.updatedAt,
        enableSorting: true,
        header: "Last seen",
        cell: ({ row }) =>
          row.original.token === currentToken ? (
            <Badge variant="success">
              <Monitor data-icon="inline-start" />
              Current
            </Badge>
          ) : (
            <RelativeDateTime value={row.original.updatedAt} />
          ),
      },
      {
        id: "createdAt",
        accessorFn: (row) => row.createdAt,
        enableSorting: true,
        header: "Created",
        cell: ({ row }) => <RelativeDateTime value={row.original.createdAt} />,
      },
      {
        id: "actions",
        header: () => <span className="sr-only">Actions</span>,
        cell: ({ row }) =>
          row.original.token === currentToken ? null : (
            <RevokeSessionButton token={row.original.token} />
          ),
      },
    ],
    [currentToken]
  )

  const table = useTable({
    data: rows,
    columns,
    features: adminTableFeatures,
    manualSorting: true,
    onSortingChange,
    state: { sorting },
  })

  return (
    <AdminDataGrid
      ariaLabel="Account sessions"
      emptyState={<AdministrationState kind="empty" title="No active sessions" />}
      layout={layout}
      loading={!sessions}
      loadingRows={3}
      rows={rows}
      table={table}
    />
  )
}

function SessionDevice({ session }: { session: SessionRow }) {
  const { browser, os } = Bowser.parse(session.userAgent ?? "")
  const label = [browser.name, os.name].filter(Boolean).join(" on ")
  const Icon = (browser.name && browserIcons[browser.name]) || Globe

  return (
    <span className="flex min-w-0 items-center gap-3">
      <Icon aria-hidden="true" className="size-4 shrink-0" />
      <span className="flex min-w-0 flex-col">
        <span className="truncate font-medium" title={label || undefined}>
          {label || <EmptyValue />}
        </span>
        <span
          className={cn("truncate text-xs text-muted-foreground", whileHidden(layout.createdAt))}
        >
          Created <RelativeDateTime value={session.createdAt} />
        </span>
      </span>
    </span>
  )
}

function RevokeSessionButton({ token }: { token: string }) {
  const [open, setOpen] = React.useState(false)
  const [state, action, pending] = React.useActionState(
    async (state: DeleteSessionFormState, formData: FormData) => {
      const result = await deleteSessionFormAction(state, formData)
      if (result.success) {
        toast.success("Session revoked")
        setOpen(false)
      }
      return result
    },
    {}
  )

  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="icon" aria-label="Session actions">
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
            <LogOut />
            Revoke
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>Revoke session?</DialogTitle>
            <DialogDescription>
              We will sign out that device immediately. You cannot undo this action.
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
              <input type="hidden" name="token" value={token} />
              <LoadingButton pending={pending} type="submit" variant="destructive">
                <LogOut />
                Revoke
              </LoadingButton>
            </form>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
