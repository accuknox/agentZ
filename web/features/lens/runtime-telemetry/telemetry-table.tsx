"use client"

import * as React from "react"
import { type ColumnDef, type RowData, useTable } from "@tanstack/react-table"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { Badge } from "@/components/ui/badge"
import { TablePagination } from "@/components/table-pagination"
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip"
import { useTokenPagination } from "@/lib/use-token-pagination"
import { cn } from "@/lib/utils"

export type TelemetryTableColumn<T> = {
  header: string
  layout: AdminColumnLayout
  render: (row: T) => React.ReactNode
  key: string
}

type TelemetryOutcome = { action: string; occurrences: number; lastSeen: string }

const lastSeenLayout = {
  minWidth: 160,
  width: 160,
  hiddenBelow: "@4xl",
  fold: true,
} satisfies AdminColumnLayout

/** The action stays visible on phones. Counts and recency fold into the primary cell. */
export const outcomeColumns: TelemetryTableColumn<TelemetryOutcome>[] = [
  {
    key: "action",
    header: "Action",
    layout: { minWidth: 112, width: 112 },
    render: (row) => <ActionBadge action={row.action} />,
  },
  {
    key: "occurrences",
    header: "Occurrences",
    layout: { minWidth: 112, width: 112, align: "end", hiddenBelow: "@3xl" },
    render: (row) => (
      <span className="text-right font-mono text-xs">
        {row.occurrences.toLocaleString("en-US")}
      </span>
    ),
  },
  {
    key: "lastSeen",
    header: "Last seen",
    layout: lastSeenLayout,
    render: (row) => <span className="text-sm text-muted-foreground">{row.lastSeen}</span>,
  },
]

export function OutcomeSummary({ row }: { row: TelemetryOutcome }) {
  return (
    <span className={cn("text-xs text-muted-foreground", whileHidden(lastSeenLayout))}>
      {row.occurrences.toLocaleString("en-US")} × · {row.lastSeen}
    </span>
  )
}

/** Without a page, the grid holds its loading layout. */
export function TelemetryTable<T extends RowData>({
  columns,
  page,
}: {
  columns: TelemetryTableColumn<T>[]
  page?: {
    rows: T[]
    emptyText: string
    pagination: React.ComponentProps<typeof TablePagination>
  }
}) {
  "use no memo"

  const tableColumns = React.useMemo<ColumnDef<AdminTableFeatures, T>[]>(
    () =>
      columns.map((column) => ({
        id: column.key,
        header: column.header,
        cell: ({ row }) => column.render(row.original),
      })),
    [columns]
  )
  const rows = page?.rows ?? []
  const table = useTable({
    data: rows,
    columns: tableColumns,
    features: adminTableFeatures,
  })

  return (
    <section className="flex w-full flex-1 flex-col">
      <AdminDataGrid
        ariaLabel="Runtime telemetry"
        emptyState={<AdministrationState kind="empty" title={page?.emptyText} />}
        layout={Object.fromEntries(columns.map((column) => [column.key, column.layout]))}
        loading={!page}
        pagination={
          page ? (
            <div className="bg-muted/10 py-3">
              <TablePagination {...page.pagination} />
            </div>
          ) : undefined
        }
        rows={rows}
        table={table}
      />
    </section>
  )
}

/** Pages a runtime telemetry view through the URL. */
export function RuntimeTelemetryTable<T extends TelemetryOutcome>({
  columns,
  data,
  emptyText,
}: {
  columns: TelemetryTableColumn<T>[]
  data?: { rows: T[]; nextPageToken: string }
  emptyText: string
}) {
  if (!data) return <TelemetryTable columns={columns} />
  return <PagedRuntimeTelemetryTable columns={columns} data={data} emptyText={emptyText} />
}

function PagedRuntimeTelemetryTable<T extends TelemetryOutcome>({
  columns,
  data,
  emptyText,
}: {
  columns: TelemetryTableColumn<T>[]
  data: { rows: T[]; nextPageToken: string }
  emptyText: string
}) {
  const { canGoPrevious, goNext, goPrevious, pending } = useTokenPagination({
    pageTokenKey: "telemetry_page_token",
    tokenStackKey: "telemetry_token_stack",
  })
  return (
    <TelemetryTable
      columns={columns}
      page={{
        rows: data.rows,
        emptyText,
        pagination: {
          canGoNext: data.nextPageToken.length > 0,
          canGoPrevious,
          goNext: () => goNext(data.nextPageToken),
          goPrevious,
          pending,
        },
      }}
    />
  )
}

const actionVariants: Partial<Record<string, "destructive" | "success">> = {
  Blocked: "destructive",
  Allowed: "success",
}

export function ActionBadge({ action }: { action: string }) {
  return <Badge variant={actionVariants[action] ?? "pending"}>{action}</Badge>
}

export function TruncateCell({ value }: { value: string }) {
  if (!value) {
    return <span className="font-mono text-xs text-muted-foreground">_</span>
  }

  return (
    <TooltipProvider>
      <Tooltip>
        <TooltipTrigger asChild>
          <span className="block max-w-full min-w-0 truncate font-mono text-xs">{value}</span>
        </TooltipTrigger>
        <TooltipContent className="max-w-120 font-mono text-xs break-all">{value}</TooltipContent>
      </Tooltip>
    </TooltipProvider>
  )
}
