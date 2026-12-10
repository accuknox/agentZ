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
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import { CopyButton } from "@/components/interior/copy-button"
import { EmptyValue, RelativeDateTime } from "@/components/ui/table"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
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

const confirmations = {
  rotate: {
    label: "Rotate",
    pendingLabel: "Rotating…",
    description:
      "A new key replaces this one with the same models and lifetime. The current key stops working immediately.",
    icon: RefreshCw,
    variant: "default",
  },
  revoke: {
    label: "Revoke",
    pendingLabel: "Revoking…",
    description: "The key stops working immediately. Work already dispatched may finish.",
    icon: Trash2,
    variant: "destructive",
  },
} as const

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

  const [confirming, setConfirming] = useState<{ key: APIKey; action: "rotate" | "revoke" }>()
  const [created, setCreated] = useState<{ key: string; models: string[] }>()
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
                  <DropdownMenuItem onSelect={() => setConfirming({ key, action: "rotate" })}>
                    <RefreshCw aria-hidden="true" />
                    Rotate
                  </DropdownMenuItem>
                ) : null}
                <DropdownMenuItem
                  variant="destructive"
                  onSelect={() => setConfirming({ key, action: "revoke" })}
                >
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

  const confirmation = confirming && confirmations[confirming.action]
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
          if (!pending && !open) setConfirming(undefined)
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>
              {confirmation?.label} API key {confirming?.key.start}…?
            </DialogTitle>
            <DialogDescription>{confirmation?.description}</DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button variant="outline" disabled={pending} onClick={() => setConfirming(undefined)}>
              Cancel
            </Button>
            {confirming && confirmation ? (
              <LoadingButton
                pending={pending}
                pendingLabel={confirmation.pendingLabel}
                variant={confirmation.variant}
                onClick={() =>
                  startTransition(async () => {
                    const { key, action } = confirming
                    if (action === "rotate") {
                      const result = await rotateAPIKeyAction(key.id, key.start)
                      if ("error" in result) {
                        toast.error(result.error)
                        return
                      }
                      setCreated({ key: result.key, models: key.models.map((model) => model.id) })
                      setConfirming(undefined)
                      return
                    }
                    const result = await revokeAPIKeyAction(key.id)
                    if ("error" in result) {
                      toast.error(result.error)
                      return
                    }
                    setConfirming(undefined)
                    toast.success("API key revoked")
                  })
                }
              >
                <confirmation.icon aria-hidden="true" data-icon="inline-start" />
                {confirmation.label}
              </LoadingButton>
            ) : null}
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <APIKeyCreated created={created} onClose={() => setCreated(undefined)} />
    </>
  )
}

/** APIKeyCreated shows a new key once, with the base URL and model IDs a tool needs. */
export function APIKeyCreated({
  created,
  onClose,
}: {
  created?: { key: string; models: string[] }
  onClose: () => void
}) {
  // created is set only in the browser, after a key is issued.
  const baseURL = created ? `${window.location.origin}/api/inference/v1` : ""
  const models = created?.models.join("\n") ?? ""
  return (
    <Dialog open={created !== undefined} onOpenChange={(open) => !open && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>API key created</DialogTitle>
          <DialogDescription>
            Copy the key now. We store only its hash and cannot show it again.
          </DialogDescription>
        </DialogHeader>
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="api-key">API key</FieldLabel>
            <div className="flex items-center gap-2">
              <Input
                id="api-key"
                readOnly
                type="password"
                value={created?.key ?? ""}
                autoComplete="off"
              />
              <CopyButton content={created?.key ?? ""} label="Copy API key" />
            </div>
          </Field>
          <Field>
            <FieldLabel htmlFor="api-key-base-url">Base URL</FieldLabel>
            <div className="flex items-center gap-2">
              <Input id="api-key-base-url" readOnly value={baseURL} />
              <CopyButton content={baseURL} label="Copy base URL" />
            </div>
          </Field>
          <Field>
            <FieldLabel htmlFor="api-key-models">Model IDs</FieldLabel>
            <div className="flex items-start gap-2">
              <Textarea
                id="api-key-models"
                readOnly
                rows={Math.min(created?.models.length ?? 0, 6)}
                value={models}
                className="font-mono text-xs"
              />
              <CopyButton content={models} label="Copy model IDs" />
            </div>
          </Field>
        </FieldGroup>
        <DialogFooter>
          <Button onClick={onClose}>Done</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
