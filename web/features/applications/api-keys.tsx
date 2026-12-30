"use client"

import { useOnHide } from "@/hooks/use-on-hide"
import { useMemo, useState, useTransition } from "react"
import { type ColumnDef, useTable } from "@tanstack/react-table"
import { KeyRound, MoreHorizontal, RefreshCw, Trash2 } from "lucide-react"
import { toast } from "sonner"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { LoadingButton } from "@/components/interior/loading-button"
import { UserIdentity } from "@/components/ui/avatar"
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
import { CopyButton } from "@/components/interior/copy-button"
import { EmptyValue, RelativeDateTime } from "@/components/ui/table"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import type { APIKey } from "@/data/delegations"
import type { APIKeyModel } from "@/lib/validation/delegation"
import { ProviderIcon } from "@/features/inference/providers/provider-shared"
import { revokeAPIKeyAction, rotateAPIKeyAction } from "./actions"
import { ApplicationAccessSheet } from "./application-access-sheet"

const layout = {
  application: { minWidth: 160, contentMaxWidth: 224 },
  owner: { minWidth: 160, contentMaxWidth: 224, hiddenBelow: "@4xl", lines: 2 },
  key: { minWidth: 144, width: 144 },
  models: { minWidth: 208, contentMaxWidth: 288, hiddenBelow: "@lg" },
  created: { minWidth: 112, width: 112, hiddenBelow: "@5xl" },
  expires: { minWidth: 112, width: 112, hiddenBelow: "@4xl" },
  lastUsed: { minWidth: 112, width: 112 },
  actions: { minWidth: 64, width: 64, align: "end" },
} satisfies Record<string, AdminColumnLayout>

const confirmations = {
  rotate: {
    label: "Rotate",
    pendingLabel: "Rotating...",
    description:
      "A new key replaces this one with the same models and lifetime. The current key stops working immediately.",
    icon: RefreshCw,
    variant: "default",
  },
  revoke: {
    label: "Revoke",
    pendingLabel: "Revoking...",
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

  const [details, setDetails] = useState<APIKey>()
  const [confirming, setConfirming] = useState<{ key: APIKey; action: "rotate" | "revoke" }>()
  const [created, setCreated] = useState<CreatedAPIKey>()
  const [pending, startTransition] = useTransition()

  useOnHide(() => {
    setCreated(undefined)
    setConfirming(undefined)
    setDetails(undefined)
  })

  const columns = useMemo<ColumnDef<AdminTableFeatures, APIKey>[]>(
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
                <UserIdentity
                  name={row.original.owner}
                  email={row.original.email}
                  image={row.original.image}
                />
              ),
            } satisfies ColumnDef<AdminTableFeatures, APIKey>,
          ]
        : []),
      {
        id: "key",
        header: "Key",
        cell: ({ row }) => <code title={row.original.id}>{row.original.start}...</code>,
      },
      {
        id: "models",
        header: "Models",
        cell: ({ row }) => {
          const [first] = row.original.models
          if (!first) return <EmptyValue />
          const labels = row.original.models.map(
            (model) => `${model.workspace} / ${model.provider} / ${model.name}`
          )
          return (
            <Tooltip>
              <TooltipTrigger asChild>
                <span tabIndex={0} className="flex min-w-0 items-center gap-2">
                  <ProviderIcon
                    provider={first.brand}
                    kind={first.kind}
                    className="size-4 shrink-0"
                  />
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
          <div
            onClick={(event) => event.stopPropagation()}
            onKeyDown={(event) => event.stopPropagation()}
          >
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
          </div>
        ),
      },
    ],
    [pending, view]
  )

  const table = useTable({
    data: keys,
    columns,
    getRowId: (key) => key.id,
    features: adminTableFeatures,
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
        onRowActivate={setDetails}
        rowAriaLabel={(key) => `View access for ${key.application} key ${key.start}`}
        emptyState={<AdministrationState kind="empty" title="No API keys" />}
      />
      {details ? (
        <ApplicationAccessSheet
          application={{
            clientId: details.clientId,
            name: `${details.application} · ${details.start}...`,
            owner: details.organization,
            scopes: details.scopes,
            createdAt: details.createdAt.toISOString(),
            access:
              details.selection.models.length || details.selection.mcp.length
                ? [
                    {
                      organizationId: details.organizationId,
                      organization: details.organization,
                      selection: details.selection,
                    },
                  ]
                : [],
          }}
          workspaces={details.workspaces}
          identity={
            view === "superadmin" ? (
              <UserIdentity name={details.owner} email={details.email} image={details.image} />
            ) : undefined
          }
          onClose={() => setDetails(undefined)}
        />
      ) : null}
      <Dialog
        open={confirming !== undefined}
        onOpenChange={(open) => {
          if (!pending && !open) setConfirming(undefined)
        }}
      >
        <DialogContent>
          <DialogHeader>
            <DialogTitle>
              {confirmation?.label} API key {confirming?.key.start}...?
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
                      setCreated({ key: result.key, models: key.models })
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

export type CreatedAPIKey = { key: string; models: APIKeyModel[] }

/** APIKeyCreated shows a new key once, with the base URL and model IDs a tool needs. */
export function APIKeyCreated({
  created,
  onClose,
}: {
  created?: CreatedAPIKey
  onClose: () => void
}) {
  // created is set only in the browser, after a key is issued.
  const baseURL = created ? `${window.location.origin}/api/inference/v1` : ""
  return (
    <Dialog open={created !== undefined} onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-5 sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>API key created</DialogTitle>
          <DialogDescription>
            Copy the key now. We store only its hash and cannot show it again.
          </DialogDescription>
        </DialogHeader>
        <CopyField label="API key" value={created?.key ?? ""} />
        <CopyField label="Base URL" value={baseURL} />
        {created?.models.length ? (
          <section aria-labelledby="api-key-models" className="flex min-w-0 flex-col gap-1.5">
            <h3 id="api-key-models" className="flex items-center gap-1.5 text-sm font-medium">
              Models
              <Badge variant="secondary">{created.models.length}</Badge>
            </h3>
            <ul className="max-h-72 divide-y overflow-y-auto overscroll-contain rounded-lg border">
              {created.models.map((model) => (
                <li key={model.id} className="flex min-w-0 items-center gap-3 py-2.5 pr-2 pl-3">
                  <ProviderIcon
                    provider={model.brand}
                    kind={model.kind}
                    className="size-5 shrink-0"
                  />
                  <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                    <span className="flex min-w-0 items-baseline gap-2">
                      <span className="truncate font-medium">{model.name}</span>
                      <span className="truncate text-xs text-muted-foreground">
                        {model.provider} · {model.workspace}
                      </span>
                    </span>
                    <code
                      className="flex min-w-0 font-mono text-xs text-muted-foreground"
                      title={model.id}
                    >
                      <span className="truncate">
                        {model.id.slice(0, model.id.lastIndexOf("/") + 1)}
                      </span>
                      <span className="shrink-0">
                        {model.id.slice(model.id.lastIndexOf("/") + 1)}
                      </span>
                    </code>
                  </span>
                  <CopyButton content={model.id} label={`Copy ${model.name} model ID`} />
                </li>
              ))}
            </ul>
          </section>
        ) : null}
        <DialogFooter>
          <Button onClick={onClose}>Done</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function CopyField({ label, value }: { label: string; value: string }) {
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <span className="text-sm font-medium">{label}</span>
      <div className="flex min-w-0 items-center gap-2 rounded-lg border bg-muted/40 py-1.5 pr-1.5 pl-3">
        <code className="min-w-0 flex-1 font-mono text-[13px] leading-5 break-all">{value}</code>
        <CopyButton content={value} label={`Copy ${label}`} />
      </div>
    </div>
  )
}
