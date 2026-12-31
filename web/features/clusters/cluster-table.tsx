"use client"

import { useMemo, useState } from "react"
import {
  Bot,
  Boxes,
  CirclePlay,
  ListOrdered,
  MoreHorizontal,
  Server,
  Sun,
  Trash2,
  Unplug,
} from "lucide-react"
import type { Route } from "next"
import { type ColumnDef, useTable } from "@tanstack/react-table"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { Progress } from "@/components/interior/progress-bar"
import { clusterStatus, Status } from "@/components/status"
import { Skeleton } from "@/components/ui/skeleton"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { EmptyValue, RelativeDateTime } from "@/components/ui/table"
import type { Cluster } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"
import { progressColor } from "./cluster-capacity"
import { DisconnectClusterDialog } from "./cluster-enrollment"
import { DeleteClusterDialog } from "./cluster-removal"

const layout = {
  name: { minWidth: 150, contentMaxWidth: 320 },
  status: { minWidth: 152, width: 164 },
  agents: { minWidth: 150, width: 192, hiddenBelow: "@lg", fold: true },
  awake: { minWidth: 84, width: 96, align: "end", hiddenBelow: "@2xl" },
  running: { minWidth: 120, width: 128, align: "end", hiddenBelow: "@4xl" },
  queued: { minWidth: 110, width: 124, align: "end", hiddenBelow: "@4xl" },
  contact: { minWidth: 128, width: 144, hiddenBelow: "@3xl" },
  created_at: { minWidth: 128, width: 144, hiddenBelow: "@6xl" },
  actions: { minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

function currentCapacity(cluster: Cluster) {
  return !cluster.removal && cluster.connection.state === "connected" ? cluster.capacity : undefined
}

const columns: ColumnDef<AdminTableFeatures, Cluster>[] = [
  {
    accessorKey: "name",
    header: "Name",
    cell: ({ row: { original: cluster } }) => {
      const agents = currentCapacity(cluster)?.agents
      let detail = agents ? (
        <span
          className={cn(
            "pl-6 text-xs text-muted-foreground tabular-nums",
            whileHidden(layout.agents)
          )}
        >
          {agents.allocated} / {agents.limit} slots
        </span>
      ) : null
      if (cluster.encryption_key?.pending && !cluster.removal) {
        detail = (
          <span className="block pl-6 text-xs text-warning-foreground">Needs key approval</span>
        )
      }
      return (
        <>
          <span className="flex min-w-0 items-center gap-2 font-medium" title={cluster.name}>
            <Server aria-hidden className="size-4 shrink-0 text-muted-foreground" />
            <span className="truncate">{cluster.name}</span>
          </span>
          {detail}
        </>
      )
    },
  },
  {
    id: "status",
    header: "Status",
    cell: ({ row }) => <Status {...clusterStatus(row.original)} />,
  },
  {
    id: "agents",
    header: "Agent slots",
    cell: ({ row }) => {
      const agents = currentCapacity(row.original)?.agents
      if (!agents) return <EmptyValue />
      const { allocated, limit } = agents
      return (
        <div className="grid grid-cols-[minmax(2rem,1fr)_minmax(4.5rem,auto)] items-center gap-2 tabular-nums">
          <Progress
            aria-label="Allocated slots"
            aria-valuetext={`${allocated} of ${limit}`}
            className={progressColor(allocated >= limit)}
            value={allocated}
            max={Math.max(limit, allocated, 1)}
          />
          <span className="text-right">
            {allocated} <span className="text-muted-foreground">/ {limit}</span>
          </span>
        </div>
      )
    },
  },
  {
    id: "awake",
    header: "Awake",
    cell: ({ row }) => currentCapacity(row.original)?.agents.awake ?? <EmptyValue />,
  },
  {
    id: "running",
    header: "Running steps",
    cell: ({ row }) => currentCapacity(row.original)?.steps.running ?? <EmptyValue />,
  },
  {
    id: "queued",
    header: "Queued steps",
    cell: ({ row }) => currentCapacity(row.original)?.steps.queued ?? <EmptyValue />,
  },
  {
    id: "contact",
    header: "Last contact",
    cell: ({ row }) =>
      row.original.connection.last_contact_at ? (
        <RelativeDateTime value={row.original.connection.last_contact_at} />
      ) : (
        <EmptyValue />
      ),
  },
  {
    accessorKey: "created_at",
    header: "Registered",
    cell: ({ row }) => <RelativeDateTime value={row.original.created_at} />,
  },
]
const noClusters: Cluster[] = []

function ClusterSummary({ clusters }: { clusters?: Cluster[] }) {
  let reporting = 0
  let allocated = 0
  let awake = 0
  let free = 0
  let running = 0
  let queued = 0
  for (const cluster of clusters ?? noClusters) {
    const capacity = currentCapacity(cluster)
    if (!capacity) continue
    reporting++
    allocated += capacity.agents.allocated
    awake += capacity.agents.awake
    free += Math.max(0, capacity.agents.limit - capacity.agents.allocated)
    running += capacity.steps.running
    queued += capacity.steps.queued
  }
  if (clusters && !reporting) return null
  return (
    <dl
      aria-label="Capacity of connected clusters with reports"
      className="metrics-palette grid grid-cols-3 gap-y-4 border-y px-4 py-5 md:px-6 @3xl:grid-cols-6"
    >
      {(
        [
          ["Reporting clusters", reporting, Server, "text-chart-2"],
          ["Running steps", running, CirclePlay, "text-chart-1"],
          ["Queued steps", queued, ListOrdered, "text-muted-foreground"],
          ["Allocated agents", allocated, Bot, "text-chart-2"],
          ["Awake agents", awake, Sun, "text-chart-3"],
          ["Free slots", free, Boxes, "text-chart-4"],
        ] as const
      ).map(([label, value, Icon, color]) => (
        <div key={label} className="flex flex-col gap-1">
          <dt className="text-sm text-muted-foreground">{label}</dt>
          <dd className="flex items-center gap-2 text-2xl font-semibold tabular-nums">
            <Icon aria-hidden className={cn("size-4", color)} />
            {clusters ? value.toLocaleString("en") : <Skeleton className="my-1 h-6 w-12" />}
          </dd>
        </div>
      ))}
    </dl>
  )
}

export function ClusterTable({
  page,
}: {
  page?: { canRegister: boolean; clusters: Cluster[]; orgSlug: string }
}) {
  "use no memo"

  const clusters = page?.clusters ?? noClusters
  const orgSlug = page?.orgSlug ?? ""
  const withActions = useMemo<ColumnDef<AdminTableFeatures, Cluster>[]>(
    () => [
      ...columns,
      {
        id: "actions",
        cell: ({ row }) => <ClusterActions cluster={row.original} orgSlug={orgSlug} />,
      },
    ],
    [orgSlug]
  )
  const table = useTable({ columns: withActions, data: clusters, features: adminTableFeatures })

  return (
    <div className="flex min-w-0 flex-col">
      <ClusterSummary clusters={page?.clusters} />
      <AdminDataGrid
        ariaLabel="Clusters"
        emptyState={
          <AdministrationState
            icon={Server}
            kind={page?.canRegister ? "welcome" : "empty"}
            title="No clusters"
            description={
              page?.canRegister
                ? "Bring your own Kubernetes clusters to host workspaces."
                : "Cluster registration is turned off for this organization."
            }
          />
        }
        layout={layout}
        loading={!page}
        loadingRows={5}
        rowHref={(cluster) => `/orgs/${page?.orgSlug}/clusters/${cluster.id}` as Route}
        rows={clusters}
        table={table}
      />
    </div>
  )
}

function ClusterActions({ cluster, orgSlug }: { cluster: Cluster; orgSlug: string }) {
  const [confirming, setConfirming] = useState<"disconnect" | "delete">()
  const state = cluster.enrollment?.state
  const disconnectable = state === "pending" || state === "active"
  if (cluster.removal) return null
  const close = (open: boolean) => open || setConfirming(undefined)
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
            {disconnectable ? (
              <DropdownMenuItem variant="destructive" onSelect={() => setConfirming("disconnect")}>
                <Unplug /> {state === "pending" ? "Cancel invitation" : "Disconnect"}
              </DropdownMenuItem>
            ) : null}
            <DropdownMenuItem variant="destructive" onSelect={() => setConfirming("delete")}>
              <Trash2 /> Delete
            </DropdownMenuItem>
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
      <DisconnectClusterDialog
        cluster={cluster}
        onOpenChange={close}
        open={confirming === "disconnect"}
        orgSlug={orgSlug}
      />
      <DeleteClusterDialog
        cluster={cluster}
        onOpenChange={close}
        open={confirming === "delete"}
        orgSlug={orgSlug}
      />
    </div>
  )
}
