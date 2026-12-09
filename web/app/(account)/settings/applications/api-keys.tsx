"use client"

import { useMemo, useState, useTransition } from "react"
import { type ColumnDef, getCoreRowModel, useReactTable } from "@tanstack/react-table"
import { KeyRound, MoreHorizontal, RefreshCw, Trash2 } from "lucide-react"
import { toast } from "sonner"
import { AdminDataGrid, type AdminColumnLayout } from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { LoadingButton } from "@/components/interior/loading-button"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  Dialog,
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
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { APIKeyCreated } from "@/app/oauth/authorize/consent"
import type { APIKey } from "@/data/delegations"
import { revokeAPIKeyAction, rotateAPIKeyAction } from "./actions"

const layout = {
  application: { minWidth: 160, contentMaxWidth: 224 },
  owner: { minWidth: 160, contentMaxWidth: 224, hiddenBelow: "md" },
  key: { minWidth: 144, width: 144 },
  models: { minWidth: 208, contentMaxWidth: 288, hiddenBelow: "sm" },
  created: { minWidth: 112, width: 112, hiddenBelow: "lg" },
  expires: { minWidth: 112, width: 112, hiddenBelow: "md" },
  lastUsed: { minWidth: 112, width: 112 },
  actions: { minWidth: 64, width: 64, align: "end" },
} satisfies Record<string, AdminColumnLayout>

/** APIKeys lists keys for their owner, who can rotate them, or for a superadmin, who sees owners. */
export function APIKeys({
  keys,
  view,
  className,
}: {
  keys: APIKey[]
  view: "member" | "superadmin"
  className?: string
}) {
  "use no memo"

  const [revoking, setRevoking] = useState<APIKey>()
  const [rotating, setRotating] = useState<APIKey>()
  const [created, setCreated] = useState<{ key: string; baseURL: string; models: string[] }>()
  const [pending, startTransition] = useTransition()
  const columns = useMemo<ColumnDef<APIKey>[]>(
    () => [
      {
        id: "application",
        header: "Application",
        cell: ({ row }) => (
          <div className="flex min-w-0 items-center gap-2">
            <KeyRound aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
            <span className="truncate font-medium" title={row.original.application}>
              {row.original.application}
            </span>
          </div>
        ),
      },
      ...(view === "superadmin"
        ? [
            {
              id: "owner",
              header: "Owner",
              cell: ({ row }) => (
                <span className="block truncate" title={row.original.email}>
                  {row.original.owner}
                </span>
              ),
            } satisfies ColumnDef<APIKey>,
          ]
        : []),
      {
        id: "key",
        header: "Key",
        cell: ({ row }) => <code title={row.original.id}>{row.original.start}…</code>,
      },
      {
        id: "models",
        header: "Models",
        cell: ({ row }) => {
          const labels = row.original.models.map((model) => model.label)
          if (!labels.length) return <EmptyValue />
          return (
            <Tooltip>
              <TooltipTrigger asChild>
                <span tabIndex={0} className="flex min-w-0 items-center gap-2">
                  <span className="truncate text-muted-foreground">{labels[0]}</span>
                  {labels.length > 1 ? (
                    <Badge variant="secondary">+{labels.length - 1}</Badge>
                  ) : null}
                </span>
              </TooltipTrigger>
              <TooltipContent className="max-w-96 break-all whitespace-pre-line">
                {labels.join("\n")}
              </TooltipContent>
            </Tooltip>
          )
        },
      },
      {
        id: "created",
        header: "Created",
        cell: ({ row }) => <RelativeDateTime value={row.original.createdAt} />,
      },
      {
        id: "expires",
        header: "Expires",
        cell: ({ row }) =>
          row.original.expiresAt ? (
            <RelativeDateTime value={row.original.expiresAt} />
          ) : (
            <span className="text-muted-foreground">Never</span>
          ),
      },
      {
        id: "lastUsed",
        header: "Last used",
        cell: ({ row }) =>
          row.original.lastUsedAt ? (
            <RelativeDateTime value={row.original.lastUsedAt} />
          ) : (
            <span className="text-muted-foreground">Never</span>
          ),
      },
      {
        id: "actions",
        header: () => <span className="sr-only">Actions</span>,
        cell: ({ row: { original: key } }) => (
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                variant="ghost"
                size="icon"
                aria-label={`Actions for ${key.start}`}
                disabled={pending}
              >
                <MoreHorizontal aria-hidden="true" className="text-muted-foreground" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              <DropdownMenuGroup>
                {view === "member" && !key.expired ? (
                  <DropdownMenuItem onSelect={() => setRotating(key)}>
                    <RefreshCw aria-hidden="true" />
                    Rotate
                  </DropdownMenuItem>
                ) : null}
                <DropdownMenuItem variant="destructive" onSelect={() => setRevoking(key)}>
                  <Trash2 aria-hidden="true" />
                  Revoke
                </DropdownMenuItem>
              </DropdownMenuGroup>
            </DropdownMenuContent>
          </DropdownMenu>
        ),
      },
    ],
    [pending, view]
  )

  // eslint-disable-next-line react-hooks/incompatible-library -- TanStack Table is not React Compiler compatible yet.
  const table = useReactTable({
    data: keys,
    columns,
    getRowId: (key) => key.id,
    getCoreRowModel: getCoreRowModel(),
  })

  const confirming = rotating ?? revoking
  return (
    <>
      <AdminDataGrid
        ariaLabel="API keys"
        className={className}
        rows={keys}
        table={table}
        layout={layout}
        emptyState={<AdministrationState kind="empty" title="No API keys" />}
      />
      <Dialog
        open={confirming !== undefined}
        onOpenChange={(open) => {
          if (pending || open) return
          setRotating(undefined)
          setRevoking(undefined)
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>
              {rotating ? "Rotate" : "Revoke"} API key {confirming?.start}…?
            </DialogTitle>
            <DialogDescription>
              {rotating
                ? "A new key replaces this one with the same models and lifetime. The current key stops working immediately."
                : "The key stops working immediately. Work already dispatched may finish."}
            </DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button
              variant="outline"
              disabled={pending}
              onClick={() => {
                setRotating(undefined)
                setRevoking(undefined)
              }}
            >
              Cancel
            </Button>
            <LoadingButton
              pending={pending}
              pendingLabel={rotating ? "Rotating…" : "Revoking…"}
              variant={rotating ? "default" : "destructive"}
              onClick={() =>
                startTransition(async () => {
                  if (rotating) {
                    const result = await rotateAPIKeyAction(rotating.id, rotating.start)
                    if ("error" in result) {
                      toast.error(result.error)
                      return
                    }
                    setCreated({
                      key: result.key,
                      baseURL: `${window.location.origin}/api/inference/v1`,
                      models: rotating.models.map((model) => model.id),
                    })
                    setRotating(undefined)
                    return
                  }
                  if (!revoking) return
                  const result = await revokeAPIKeyAction(revoking.id)
                  if ("error" in result) {
                    toast.error(result.error)
                    return
                  }
                  setRevoking(undefined)
                  toast.success("API key revoked")
                })
              }
            >
              {rotating ? (
                <RefreshCw aria-hidden="true" data-icon="inline-start" />
              ) : (
                <Trash2 aria-hidden="true" data-icon="inline-start" />
              )}
              {rotating ? "Rotate" : "Revoke"}
            </LoadingButton>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <APIKeyCreated
        created={created}
        models={created?.models ?? []}
        onClose={() => setCreated(undefined)}
      />
    </>
  )
}
