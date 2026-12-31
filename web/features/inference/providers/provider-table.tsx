"use client"

import { InferenceSheetSkeleton } from "../inference-sheet-skeleton"
import dynamic from "next/dynamic"

import { HoldToConfirm } from "@/components/interior/hold-to-confirm"

import { useAttempt } from "@/hooks/use-attempt"
import * as React from "react"
import { type ColumnDef, useTable } from "@tanstack/react-table"
import { Brain, CircleAlert, CircleX, MoreHorizontal, Pencil, Trash2 } from "lucide-react"
import { toast } from "sonner"
import { AlertDescription, AlertTitle, Alert } from "@/components/ui/alert"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { ConfirmDeleteDialog } from "@/components/confirm-delete-dialog"
import { CredentialProgress } from "@/features/credentials/credential-progress"
import { cn } from "@/lib/utils"
import { AdministrationState } from "@/components/administration"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { UserAvatar } from "@/components/ui/avatar"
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
import { RelativeDateTime } from "@/components/ui/table"
import { Status, statuses } from "@/components/status"
import { TokenTablePagination } from "@/components/table-pagination"
import { deleteInferenceProviderAction } from "@/features/inference/providers/actions"

import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { browserCall, type GatewayScope } from "@/lib/gateway/call"
import { useStreamedRows } from "@/lib/use-streamed-rows"
import {
  watchInferenceProviders,
  type InferenceProvider,
  type WatchInferenceProvidersEvent,
} from "@/lib/gateway/client"
import { ProviderIcon, providerKindLabels } from "./provider-shared"
import { cancelProviderCredential } from "./use-provider-credential"
const ProviderSheet = dynamic(() => import("./provider-sheet").then((m) => m.ProviderSheet))

const layout = {
  display_name: { minWidth: 208, contentMaxWidth: 304 },
  kind: { minWidth: 128, width: 128, hiddenBelow: "@2xl" },
  state: { minWidth: 128, width: 128, hiddenBelow: "@md", fold: true },
  model_count: { minWidth: 96, width: 96, hiddenBelow: "@4xl" },
  usage_count: { minWidth: 96, width: 96, hiddenBelow: "@4xl" },
  created_by: { minWidth: 96, width: 96, hiddenBelow: "@6xl" },
  last_modified_by: { minWidth: 104, width: 104, hiddenBelow: "@6xl" },
  updated_at: { minWidth: 128, width: 128, hiddenBelow: "@3xl" },
  actions: { minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

const providerId = (provider: InferenceProvider) => JSON.stringify([provider.scope, provider.id])

/** Without a page, the grid holds its loading layout. */
export function InferenceProviderTable({
  canCreate,
  page,
  scope,
}: {
  canCreate: boolean
  page?: { providers: InferenceProvider[]; nextPageToken: string }
  scope: GatewayScope
}) {
  "use no memo"

  const providers = page?.providers ?? []
  const owner = scope.workspaceId ? "Workspace" : "Organisation"
  const isOwned = (provider: InferenceProvider) => provider.scope === owner
  const references = providers.filter(isOwned).map(({ id, scope }) => ({ name: id, scope }))
  const watched = useStreamedRows({
    queryKey: ["watchInferenceProviders", scope, references],
    rows: providers,
    events: "snapshots",
    watched: isOwned,
    id: providerId,
    updates: (event: WatchInferenceProvidersEvent) => event.providers,
    watch: async (options) =>
      watchInferenceProviders({
        baseUrl: await getGatewayBaseURL(options.signal),
        body: { providers: references },
        ...browserCall(scope),
        ...options,
      }),
  })
  const [editing, setEditing] = React.useState<InferenceProvider>()
  const columns = React.useMemo<ColumnDef<AdminTableFeatures, InferenceProvider>[]>(
    () => [
      {
        accessorKey: "display_name",
        header: "Name",
        cell: ({ row }) => (
          <div className="flex min-w-0 flex-col">
            <div className="flex min-w-0 items-center gap-2">
              <ProviderIcon
                provider={row.original.catalog_provider}
                kind={row.original.kind}
                className="size-4 shrink-0"
              />
              <span className="min-w-0 truncate font-medium">{row.original.display_name}</span>
              {scope.workspaceId !== undefined && row.original.scope === "Organisation" ? (
                <Badge variant="secondary">Organization</Badge>
              ) : null}
            </div>
            <div className={cn("flex", whileHidden(layout.state))}>
              <ProviderStatus provider={row.original} />
            </div>
          </div>
        ),
      },
      {
        accessorKey: "kind",
        header: "Kind",
        cell: ({ row }) => <span>{providerKindLabels[row.original.kind]}</span>,
      },
      {
        accessorKey: "state",
        header: "Status",
        cell: ({ row }) => <ProviderStatus provider={row.original} />,
      },
      {
        accessorKey: "model_count",
        header: "Models",
        cell: ({ row }) => <span>{row.original.model_count}</span>,
      },
      {
        accessorKey: "usage_count",
        header: "Used by",
        cell: ({ row }) => <span>{row.original.usage_count}</span>,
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
        accessorKey: "updated_at",
        header: "Updated",
        cell: ({ row }) => <RelativeDateTime value={row.original.updated_at} />,
      },
      {
        id: "actions",
        cell: ({ row }) => (
          <ProviderActions provider={row.original} scope={scope} onEditAction={setEditing} />
        ),
      },
    ],
    [scope]
  )

  const table = useTable({
    data: watched,
    columns,
    features: adminTableFeatures,
    getRowId: providerId,
  })

  return (
    <div className="flex min-w-0 flex-col gap-4">
      <AdminDataGrid
        ariaLabel="Inference providers"
        emptyState={
          <AdministrationState
            icon={Brain}
            kind={canCreate ? "welcome" : "empty"}
            title="No inference providers"
            description="Connect a provider to give agents access to its models."
          />
        }
        layout={layout}
        loading={!page}
        onRowActivate={setEditing}
        pagination={page ? <TokenTablePagination nextPageToken={page.nextPageToken} /> : undefined}
        rowAriaLabel={(provider) => `Edit ${provider.display_name}`}
        rowCanActivate={(provider) => provider.can_modify}
        rows={watched}
        table={table}
      />
      {editing && (
        <React.Suspense
          fallback={<InferenceSheetSkeleton editing onOpenChange={() => setEditing(undefined)} />}
        >
          <ProviderSheet
            provider={editing}
            open={Boolean(editing)}
            onOpenChange={(open) => {
              if (!open) {
                setEditing(undefined)
              }
            }}
            scope={scope}
          />
        </React.Suspense>
      )}
    </div>
  )
}

function ProviderStatus({ provider }: { provider: InferenceProvider }) {
  const failing = provider.conditions.find((condition) => condition.status === "False")
  return (
    <div className="flex flex-col gap-1">
      {provider.resource_version ? (
        <Status
          {...statuses.provider[provider.state]}
          message={provider.state === "Degraded" ? failing?.message : undefined}
        />
      ) : null}
      <CredentialProgress credential={provider.credential} />
    </div>
  )
}

/** ProviderActions renders the per-row menu and its delete confirmation. */
function ProviderActions({
  provider,
  scope,
  onEditAction,
}: {
  provider: InferenceProvider
  scope: GatewayScope
  onEditAction: (provider: InferenceProvider) => void
}) {
  const [deleteOpen, setDeleteOpen] = React.useState(false)
  const [cancelOpen, setCancelOpen] = React.useState(false)
  const credential = provider.credential?.can_cancel ? provider.credential : undefined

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
      {provider.can_modify || provider.can_delete || credential ? (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button variant="ghost" size="icon" className="size-8">
              <span className="sr-only">Open menu</span>
              <MoreHorizontal />
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent align="end">
            <DropdownMenuGroup>
              {provider.can_modify ? (
                <DropdownMenuItem onSelect={() => onEditAction(provider)}>
                  <Pencil />
                  Edit
                </DropdownMenuItem>
              ) : null}
              {credential ? (
                <DropdownMenuItem onSelect={() => setCancelOpen(true)}>
                  <CircleX />
                  Cancel saved credentials
                </DropdownMenuItem>
              ) : null}
              {provider.can_delete ? (
                <DropdownMenuItem variant="destructive" onSelect={() => setDeleteOpen(true)}>
                  <Trash2 />
                  Delete
                </DropdownMenuItem>
              ) : null}
            </DropdownMenuGroup>
          </DropdownMenuContent>
        </DropdownMenu>
      ) : null}
      <DeleteProviderDialog
        provider={provider}
        open={deleteOpen}
        scope={scope}
        setOpen={setDeleteOpen}
      />
      {credential ? (
        <ConfirmDeleteDialog
          open={cancelOpen}
          onOpenChange={setCancelOpen}
          title={`Cancel the saved credentials for ${provider.display_name}?`}
          description={
            provider.resource_version
              ? "The saved changes and encrypted credentials are discarded unless the cluster already uses them."
              : "The provider and its encrypted credentials are discarded unless the cluster already uses them."
          }
          action={async () => {
            const { error } = await cancelProviderCredential(
              scope,
              credential.id,
              provider.resource_version ? provider.id : undefined
            )
            return error ? { error } : { success: true }
          }}
          confirm="Discard credentials"
          success="Cancellation requested"
        />
      ) : null}
    </div>
  )
}

/**
 * DeleteProviderDialog confirms removal and shows backend validation
 * errors, such as the provider still being referenced by a sandbox.
 */
function DeleteProviderDialog({
  provider,
  open,
  scope,
  setOpen,
}: {
  provider: InferenceProvider
  open: boolean
  scope: GatewayScope
  setOpen: React.Dispatch<React.SetStateAction<boolean>>
}) {
  const [error, setError] = React.useState("")
  const [pending, startTransition] = React.useTransition()
  const operation = useAttempt()

  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        setError("")
        setOpen(nextOpen)
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete {provider.display_name}?</DialogTitle>
          <DialogDescription>
            This deletes the provider and its stored credentials. You cannot delete a provider while
            a Pool or Sandbox uses it.
          </DialogDescription>
        </DialogHeader>
        {error ? (
          <Alert variant="destructive">
            <CircleAlert aria-hidden="true" />
            <AlertTitle>Provider could not be deleted</AlertTitle>
            <AlertDescription className="whitespace-pre-line">{error}</AlertDescription>
          </Alert>
        ) : null}
        <DialogFooter>
          <DialogClose asChild>
            <Button type="button" variant="outline" disabled={pending}>
              Cancel
            </Button>
          </DialogClose>
          <HoldToConfirm
            pending={pending}
            variant="destructive"
            onConfirm={() => {
              startTransition(async () => {
                const result = await deleteInferenceProviderAction(
                  scope,
                  provider.id,
                  provider.resource_version,
                  operation([provider.id, provider.resource_version])
                )
                if (result.error) {
                  const details = result.error.errors?.map(
                    (fieldError) => `${fieldError.field}: ${fieldError.message}`
                  )
                  setError([result.error.message, ...(details ?? [])].join("\n"))
                  return
                }
                setOpen(false)
                toast.success("Inference provider deleted")
              })
            }}
          >
            <Trash2 />
            Hold to delete
          </HoldToConfirm>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
