"use client"

import { InferenceSheetSkeleton } from "../inference-sheet-skeleton"
import dynamic from "next/dynamic"

import { useStreamedRows } from "@/lib/use-streamed-rows"
import { HoldToConfirm } from "@/components/interior/hold-to-confirm"

import { useAttempt } from "@/hooks/use-attempt"
import * as React from "react"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { type ColumnDef, useTable } from "@tanstack/react-table"
import type { Route } from "next"
import Link from "next/link"
import {
  ArrowUpRight,
  CircleAlert,
  Eye,
  Layers3,
  MoreHorizontal,
  Pencil,
  Trash2,
  TriangleAlert,
} from "lucide-react"
import { toast } from "sonner"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { cn } from "@/lib/utils"
import { AdministrationState } from "@/components/administration"
import { Badge } from "@/components/ui/badge"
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
import {
  Sheet,
  SheetBody,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"
import { RelativeDateTime } from "@/components/ui/table"
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip"
import { TokenTablePagination } from "@/components/table-pagination"
import {
  deleteInferencePoolAction,
  type InferencePoolActionScope,
} from "@/features/inference/pools/actions"

import { formatCompactNumber } from "@/lib/format"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import {
  getInferencePool,
  getInferencePoolUsage,
  watchInferencePools,
  type InferencePool,
  type InferencePoolMember,
  type InferenceProvider,
  type WatchInferencePoolsEvent,
} from "@/lib/gateway/client"
import { ProviderIcon } from "../providers/provider-shared"
const PoolSheet = dynamic(() => import("./pool-sheet").then((m) => m.PoolSheet))

const layout = {
  display_name: { minWidth: 224, contentMaxWidth: 320 },
  state: { minWidth: 176, width: 176, hiddenBelow: "@lg", fold: true },
  members: { minWidth: 256, contentMaxWidth: 320, hiddenBelow: "@3xl" },
  automatic_failover: { minWidth: 160, width: 160, hiddenBelow: "@6xl" },
  usage_count: { minWidth: 96, width: 96, hiddenBelow: "@4xl" },
  updated_at: { minWidth: 112, width: 112, hiddenBelow: "@5xl" },
  actions: { minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

const poolId = (pool: InferencePool) => pool.id
const memberKey = (member: InferencePoolMember) =>
  `${member.scope}\u0000${member.provider}\u0000${member.model}`

/** Without a page, the grid holds its loading layout. */
export function InferencePoolTable({
  canCreate,
  page,
  scope,
}: {
  canCreate: boolean
  page?: {
    pools: InferencePool[]
    nextPageToken: string
    providers: InferenceProvider[]
  }
  scope: InferencePoolActionScope
}) {
  "use no memo"

  const [viewing, setViewing] = React.useState<InferencePool>()
  const [editing, setEditing] = React.useState<InferencePool>()
  const pools = page?.pools ?? []
  const providers = page?.providers ?? []
  const poolIDs = pools.map((pool) => pool.id)
  const watched = useStreamedRows({
    queryKey: ["watchInferencePools", scope.workspaceId, poolIDs],
    rows: pools,
    events: "snapshots",
    id: poolId,
    updates: (event: WatchInferencePoolsEvent) => event.pools,
    watch: async (options) =>
      watchInferencePools({
        baseUrl: await getGatewayBaseURL(options.signal),
        body: { pool_ids: poolIDs },
        headers: { "X-AgentZ-Workspace-ID": scope.workspaceId },
        ...options,
      }),
  })
  const providerFor = React.useMemo(() => {
    const byScopeAndID = new Map(
      page?.providers.map((provider) => [`${provider.scope}:${provider.id}`, provider])
    )
    return (member: InferencePoolMember) => byScopeAndID.get(`${member.scope}:${member.provider}`)
  }, [page?.providers])
  const columns = React.useMemo<ColumnDef<AdminTableFeatures, InferencePool>[]>(
    () => [
      {
        accessorKey: "display_name",
        header: "Name",
        cell: ({ row }) => (
          <div className="flex min-w-0 flex-col">
            <span className="truncate font-medium">{row.original.display_name}</span>
            <div className={cn("flex", whileHidden(layout.state))}>
              <PoolStatus pool={row.original} />
            </div>
          </div>
        ),
      },
      {
        accessorKey: "state",
        header: "Status",
        cell: ({ row }) => <PoolStatus pool={row.original} />,
      },
      {
        id: "members",
        header: "Members",
        cell: ({ row }) => {
          const primary = row.original.members[0]
          if (!primary) return null
          const provider = providerFor(primary)
          return (
            <Tooltip>
              <TooltipTrigger asChild>
                <div className="flex min-w-0 cursor-default items-center gap-2">
                  {provider ? (
                    <ProviderIcon
                      provider={provider.catalog_provider}
                      kind={provider.kind}
                      className="size-4 shrink-0"
                    />
                  ) : null}
                  <span className="min-w-0 truncate">
                    {provider?.display_name ?? primary.provider} / {primary.model}
                  </span>
                  {row.original.members.length > 1 ? (
                    <Badge variant="secondary" className="shrink-0">
                      +{row.original.members.length - 1}
                    </Badge>
                  ) : null}
                </div>
              </TooltipTrigger>
              <TooltipContent
                sideOffset={6}
                className="max-w-[min(42rem,var(--radix-tooltip-content-available-width))] flex-col items-stretch gap-2 p-2.5"
              >
                {row.original.members.map((member, index) => {
                  const itemProvider = providerFor(member)
                  return (
                    <div key={memberKey(member)} className="flex min-w-0 items-center gap-2">
                      <span className="w-4 shrink-0 text-right text-background tabular-nums">
                        {index + 1}
                      </span>
                      {itemProvider ? (
                        <ProviderIcon
                          provider={itemProvider.catalog_provider}
                          kind={itemProvider.kind}
                          className="size-4 shrink-0"
                          inverted
                        />
                      ) : (
                        <Layers3 className="size-4 shrink-0 text-background" />
                      )}
                      <span className="min-w-0">
                        <span className="font-medium">
                          {itemProvider?.display_name ?? member.provider}
                        </span>
                        <span className="text-background"> / {member.model}</span>
                      </span>
                    </div>
                  )
                })}
              </TooltipContent>
            </Tooltip>
          )
        },
      },
      {
        accessorKey: "automatic_failover",
        header: "Automatic failover",
        cell: ({ row }) => (row.original.automatic_failover ? "Enabled" : "Pinned"),
      },
      {
        accessorKey: "usage_count",
        header: "Used by",
      },
      {
        accessorKey: "updated_at",
        header: "Updated",
        cell: ({ row }) => <RelativeDateTime value={row.original.updated_at} />,
      },
      {
        id: "actions",
        cell: ({ row }) => (
          <PoolActions
            pool={row.original}
            scope={scope}
            view={() => setViewing(row.original)}
            edit={() => setEditing(row.original)}
          />
        ),
      },
    ],
    [providerFor, scope]
  )

  const table = useTable({
    data: watched,
    columns,
    features: adminTableFeatures,
    getRowId: poolId,
  })

  return (
    <TooltipProvider>
      <div className="flex min-w-0 flex-col gap-4">
        <AdminDataGrid
          ariaLabel="Inference pools"
          emptyState={
            <AdministrationState
              icon={Layers3}
              kind={canCreate ? "welcome" : "empty"}
              title="No inference pools"
              description="Group models so requests can fall back to another model."
            />
          }
          layout={layout}
          loading={!page}
          onRowActivate={setViewing}
          pagination={
            page ? <TokenTablePagination nextPageToken={page.nextPageToken} /> : undefined
          }
          rowAriaLabel={(pool) => `View ${pool.display_name}`}
          rows={watched}
          table={table}
        />
        <PoolViewSheet
          pool={viewing}
          providerFor={providerFor}
          open={Boolean(viewing)}
          onOpenChange={(open) => !open && setViewing(undefined)}
          scope={scope}
        />
        {editing && (
          <React.Suspense
            fallback={
              <InferenceSheetSkeleton
                pool
                editing
                memberCount={editing.members.length}
                onOpenChange={() => setEditing(undefined)}
              />
            }
          >
            <PoolSheet
              pool={editing}
              providers={providers}
              open={Boolean(editing)}
              onOpenChange={(open) => !open && setEditing(undefined)}
              scope={scope}
            />
          </React.Suspense>
        )}
      </div>
    </TooltipProvider>
  )
}

function PoolStatus({ pool }: { pool: InferencePool }) {
  let message: string | undefined
  if (pool.state === "Degraded")
    message = pool.conditions.find((condition) => condition.status === "False")?.message
  if (pool.state === "PartiallyDegraded")
    message = pool.member_statuses
      .filter((member) => !member.ready)
      .map((member) => `${member.provider}/${member.model}: ${member.message}`)
      .join("\n")
  return <Status {...statuses.pool[pool.state]} message={message} />
}

function PoolActions({
  pool,
  scope,
  view,
  edit,
}: {
  pool: InferencePool
  scope: InferencePoolActionScope
  view: () => void
  edit: () => void
}) {
  const [deleteOpen, setDeleteOpen] = React.useState(false)
  return (
    <div
      className="flex justify-end"
      onClick={(event) => event.stopPropagation()}
      onKeyDown={(event) => event.stopPropagation()}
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
            <DropdownMenuItem onSelect={() => view()}>
              <Eye /> View
            </DropdownMenuItem>
            {pool.can_modify ? (
              <DropdownMenuItem onSelect={() => edit()}>
                <Pencil /> Edit
              </DropdownMenuItem>
            ) : null}
            {pool.can_delete ? (
              <DropdownMenuItem variant="destructive" onSelect={() => setDeleteOpen(true)}>
                <Trash2 /> Delete
              </DropdownMenuItem>
            ) : null}
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      <DeletePoolDialog pool={pool} open={deleteOpen} scope={scope} setOpen={setDeleteOpen} />
    </div>
  )
}

function DeletePoolDialog({
  pool,
  open,
  scope,
  setOpen,
}: {
  pool: InferencePool
  open: boolean
  scope: InferencePoolActionScope
  setOpen: React.Dispatch<React.SetStateAction<boolean>>
}) {
  const [error, setError] = React.useState("")
  const [pending, startTransition] = React.useTransition()
  const operation = useAttempt()
  return (
    <Dialog
      open={open}
      onOpenChange={(next) => {
        setError("")
        setOpen(next)
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>Delete {pool.display_name}?</DialogTitle>
          <DialogDescription>
            You cannot delete this Pool while a Sandbox uses it. Remove it from every Sandbox first.
          </DialogDescription>
        </DialogHeader>
        {error ? (
          <Alert variant="destructive">
            <CircleAlert aria-hidden="true" />
            <AlertTitle>Pool could not be deleted</AlertTitle>
            <AlertDescription className="whitespace-pre-line">{error}</AlertDescription>
          </Alert>
        ) : null}
        <DialogFooter>
          <DialogClose asChild>
            <Button variant="outline" disabled={pending}>
              Cancel
            </Button>
          </DialogClose>
          <HoldToConfirm
            pending={pending}
            variant="destructive"
            onConfirm={() =>
              startTransition(async () => {
                const result = await deleteInferencePoolAction(
                  scope,
                  pool.id,
                  pool.resource_version,
                  operation([pool.id, pool.resource_version])
                )
                if (result.error) {
                  const details =
                    result.error.errors?.map((item) => `${item.field}: ${item.message}`) ?? []
                  setError([result.error.message, ...details].join("\n"))
                  return
                }
                setOpen(false)
                toast.success("Inference pool deleted")
              })
            }
          >
            <Trash2 /> Hold to delete
          </HoldToConfirm>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

function PoolViewSheet({
  pool,
  providerFor,
  open,
  onOpenChange,
  scope,
}: {
  pool?: InferencePool
  providerFor: (member: InferencePoolMember) => InferenceProvider | undefined
  open: boolean
  onOpenChange: (open: boolean) => void
  scope: InferencePoolActionScope
}) {
  const poolName = pool?.id
  const query = useQuery(
    queryOptions({
      enabled: open && Boolean(poolName),
      queryKey: ["inference-pool", scope.workspaceId, poolName],
      queryFn: async () => {
        if (!poolName) throw new Error("Pool is unavailable")
        const baseUrl = await getGatewayBaseURL()
        const [detail, usage] = await Promise.all([
          getInferencePool({
            baseUrl,
            headers: { "X-AgentZ-Workspace-ID": scope.workspaceId },
            path: { poolName },
          }),
          getInferencePoolUsage({
            baseUrl,
            headers: { "X-AgentZ-Workspace-ID": scope.workspaceId },
            path: { poolName },
          }),
        ])
        if (detail.error) throw new Error(detail.error.message)
        if (usage.error) throw new Error(usage.error.message)
        return { pool: detail.data, usage: usage.data }
      },
      retry: false,
      staleTime: 0,
      refetchOnMount: "always",
    })
  )

  let body: React.ReactNode = (
    <>
      <span role="status" className="sr-only">
        Loading pool details
      </span>
      {Object.entries({
        Identity: ["Name", "ID", "Status"],
        Routing: ["Primary protocol", "Automatic failover"],
        "Pool Contract": [
          "Input",
          "Output",
          "Context",
          "Maximum input",
          "Maximum output",
          "Capabilities",
        ],
      }).map(([title, labels]) => (
        <DetailSection key={title} title={title}>
          {labels.map((label) => (
            <DetailRow
              key={label}
              label={label}
              value={<Skeleton className="h-5 w-32 max-w-full" />}
            />
          ))}
        </DetailSection>
      ))}
      <DetailSection title="Members">
        <div className="divide-y rounded-lg border">
          {pool?.members.map((_, index) => (
            <div key={index} className="flex min-w-0 items-center gap-2.5 px-3 py-2.5">
              <Skeleton className="size-4" />
              <Skeleton className="size-4" />
              <Skeleton className="h-5 flex-1" />
              <Skeleton className="h-5 w-20 rounded-full" />
            </div>
          ))}
        </div>
      </DetailSection>
      {["Compatibility", "Usage"].map((title) => (
        <DetailSection title={title} key={title}>
          <Skeleton className="h-5 w-64 max-w-full" />
        </DetailSection>
      ))}
    </>
  )
  if (query.data) {
    const { pool, usage } = query.data
    body = (
      <>
        <DetailSection title="Identity">
          <DetailRow label="Name" value={pool.display_name} />
          <DetailRow label="ID" value={pool.id} />
          <DetailRow label="Status" value={<PoolStatus pool={pool} />} />
        </DetailSection>
        <DetailSection title="Routing">
          <DetailRow
            label="Primary protocol"
            value={
              pool.protocol ? (
                <span className="flex items-center gap-2">
                  <ProviderIcon
                    provider={pool.protocol === "Anthropic" ? "anthropic" : "openai"}
                    className="size-4 shrink-0"
                  />
                  {pool.protocol}
                </span>
              ) : (
                "Pending"
              )
            }
          />
          <DetailRow
            label="Automatic failover"
            value={pool.automatic_failover ? "Enabled" : "Pinned to primary"}
          />
        </DetailSection>
        <DetailSection title="Pool Contract">
          {pool.contract ? (
            <>
              <DetailRow label="Input" value={pool.contract.modalities.input.join(", ")} />
              <DetailRow label="Output" value={pool.contract.modalities.output.join(", ")} />
              <DetailRow
                label="Context"
                value={formatCompactNumber(pool.contract.limits.context)}
              />
              <DetailRow
                label="Maximum input"
                value={formatCompactNumber(
                  pool.contract.limits.input ?? pool.contract.limits.context
                )}
              />
              <DetailRow
                label="Maximum output"
                value={formatCompactNumber(pool.contract.limits.output ?? null)}
              />
              <DetailRow
                label="Capabilities"
                value={
                  Object.entries(pool.contract.capabilities)
                    .filter(([, enabled]) => enabled)
                    .map(([name]) => name.replace("_", " "))
                    .join(", ") || "Text generation only"
                }
              />
            </>
          ) : (
            <p className="text-sm text-muted-foreground">
              We are still calculating the Pool Contract.
            </p>
          )}
        </DetailSection>
        <DetailSection title="Members">
          <div className="divide-y rounded-lg border">
            {pool.members.map((member, index) => {
              const provider = providerFor(member)
              const status = pool.member_statuses.find(
                (item) => memberKey(item) === memberKey(member)
              )
              return (
                <div
                  key={memberKey(member)}
                  className="flex min-w-0 items-center gap-2.5 px-3 py-2.5"
                >
                  <span className="w-4 shrink-0 text-right text-sm text-muted-foreground tabular-nums">
                    {index + 1}
                  </span>
                  {provider ? (
                    <ProviderIcon
                      provider={provider.catalog_provider}
                      kind={provider.kind}
                      className="size-4 shrink-0"
                    />
                  ) : (
                    <Layers3 className="size-4 shrink-0 text-muted-foreground" />
                  )}
                  <span className="min-w-0 flex-1 truncate text-sm">
                    <span className="font-medium">{provider?.display_name ?? member.provider}</span>
                    <span className="text-muted-foreground"> / {member.model}</span>
                  </span>
                  {status ? (
                    <span className="flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground">
                      <ProviderIcon
                        provider={status.protocol === "Anthropic" ? "anthropic" : "openai"}
                        className="size-3.5"
                      />
                      {status.protocol}
                    </span>
                  ) : null}
                  {status ? (
                    <Status
                      status={status.ready ? "succeeded" : "failed"}
                      label={status.ready ? "Ready" : status.reason || "Not ready"}
                      message={status.message}
                    />
                  ) : (
                    <Status status="pending" label="Pending" />
                  )}
                </div>
              )
            })}
          </div>
        </DetailSection>
        <DetailSection title="Compatibility">
          {pool.warnings.length ? (
            pool.warnings.map((warning) => (
              <Alert key={warning.code} variant="warning">
                <TriangleAlert aria-hidden="true" />
                <AlertTitle>These models use different API formats</AlertTitle>
                <AlertDescription>
                  A request that uses provider-specific fields may fail after this Pool switches
                  models.
                </AlertDescription>
              </Alert>
            ))
          ) : (
            <p className="text-sm text-muted-foreground">
              All members use compatible request formats.
            </p>
          )}
        </DetailSection>
        <DetailSection title="Usage">
          {usage.sandboxes.length ? (
            <div className="grid grid-cols-2 gap-2">
              {usage.sandboxes.map((sandbox) => (
                <Link
                  key={sandbox}
                  href={
                    `${scope.basePath}/sandboxes/update/${encodeURIComponent(sandbox)}` as Route
                  }
                  className="flex min-w-0 items-center justify-between gap-3 rounded-md border px-3 py-2 text-sm transition-colors outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background"
                >
                  <span className="break-anywhere min-w-0">{sandbox}</span>
                  <ArrowUpRight className="size-4 shrink-0 text-muted-foreground" />
                </Link>
              ))}
            </div>
          ) : (
            <p className="text-sm text-muted-foreground">No Sandboxes use this Pool.</p>
          )}
        </DetailSection>
      </>
    )
  }
  if (query.error) {
    body = (
      <Alert variant="destructive">
        <CircleAlert aria-hidden="true" />
        <AlertTitle>Pool could not be loaded</AlertTitle>
        <AlertDescription>{query.error.message}</AlertDescription>
      </Alert>
    )
  }

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="lg">
        <SheetHeader>
          <SheetTitle className="flex items-center gap-2">
            <Layers3 className="size-4" />
            Inference Pool
          </SheetTitle>
          <SheetDescription className="sr-only">View inference Pool</SheetDescription>
        </SheetHeader>
        <SheetBody className="space-y-6">{body}</SheetBody>
      </SheetContent>
    </Sheet>
  )
}

function DetailSection({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section className="space-y-3">
      <h2 className="text-sm font-medium">{title}</h2>
      <div className="space-y-3">{children}</div>
    </section>
  )
}

function DetailRow({ label, value }: { label: string; value: React.ReactNode }) {
  return (
    <div className="grid gap-1 sm:grid-cols-[11rem_minmax(0,1fr)] sm:gap-3">
      <div className="text-sm text-muted-foreground">{label}</div>
      <div className="break-anywhere min-w-0 text-sm">{value}</div>
    </div>
  )
}
