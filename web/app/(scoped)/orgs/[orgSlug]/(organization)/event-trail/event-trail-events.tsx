"use client"

import { useMemo, useState } from "react"
import { type CellContext, type ColumnDef, useTable } from "@tanstack/react-table"
import { AdministrationState } from "@/components/administration"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { EventsChart } from "@/components/events-chart"
import { EventsChartSkeleton } from "@/components/events-chart-skeleton"
import { TokenTablePagination } from "@/components/table-pagination"
import { CodeBlock } from "@/components/ai-elements/code-block"
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"
import { UserIdentity } from "@/components/ui/avatar"
import { RelativeDateTime } from "@/components/ui/table"
import type {
  Error as GatewayError,
  EventTrailEvent,
  EventTrailFilter,
  ListEventTrailEventsResponse,
} from "@/lib/gateway/client"
import { RequestError } from "@/components/request-error"
import { cn } from "@/lib/utils"
import type { EventsChartData } from "@/data/types"
import { ResultBadge, targetLabels } from "./event-trail-event"
import { EventTrailFilters } from "./event-trail-filters"

const layout = {
  created_at: { minWidth: 144, width: 144, hiddenBelow: "@xl", fold: true },
  actor: { minWidth: 224, contentMaxWidth: 288, hiddenBelow: "@4xl", fold: true },
  action: { minWidth: 192, contentMaxWidth: 288 },
  target: { minWidth: 224, contentMaxWidth: 288, hiddenBelow: "@2xl", fold: true, lines: 2 },
  workspace: { minWidth: 224, contentMaxWidth: 288, hiddenBelow: "@6xl" },
  result: { minWidth: 112, width: 112 },
} satisfies Record<string, AdminColumnLayout>

function eventAction(event: EventTrailEvent) {
  return event.action.replace("guardrail_connection", "guardrail_provider")
}

/** Renders the event trail toolbar, chart and grid, or their loading geometry until `trail` arrives. */
export function EventTrailEvents({
  trail,
  workspace = false,
}: {
  trail?: {
    actorImages: Record<string, string>
    chart?: EventsChartData
    chartError?: GatewayError
    eventTrail: ListEventTrailEventsResponse
    filters: EventTrailFilter[]
  }
  workspace?: boolean
}) {
  "use no memo"

  const [selected, setSelected] = useState<EventTrailEvent>()
  const actorImages = trail?.actorImages
  const columns = useMemo<ColumnDef<AdminTableFeatures, EventTrailEvent>[]>(
    () => [
      {
        accessorKey: "created_at",
        header: "Time",
        cell: ({ row }) => <RelativeDateTime className="text-xs" value={row.original.created_at} />,
      },
      {
        id: "actor",
        header: "Actor",
        cell: ({ row }) => (
          <UserIdentity
            email={row.original.actor.email}
            image={row.original.actor.id ? actorImages?.[row.original.actor.id] : undefined}
            name={row.original.actor.name ?? row.original.actor.id ?? "System"}
          />
        ),
      },
      {
        accessorKey: "action",
        header: "Event",
        cell: ({ row }) => (
          <>
            <span className="block truncate font-mono text-sm font-medium">
              {eventAction(row.original)}
            </span>
            <span
              className={cn(
                "block truncate text-xs text-muted-foreground",
                whileHidden(layout.actor)
              )}
            >
              {row.original.actor.name ??
                row.original.actor.email ??
                row.original.actor.id ??
                "System"}
              <span className={whileHidden(layout.target)}>
                {" · "}
                {row.original.target.name ?? row.original.target.id}
              </span>
              <span className={whileHidden(layout.created_at)}>
                {" · "}
                <RelativeDateTime value={row.original.created_at} />
              </span>
            </span>
          </>
        ),
      },
      {
        id: "target",
        header: "Target",
        cell: ({ row }) => (
          <>
            <span
              className="block truncate"
              title={row.original.target.name ?? row.original.target.id}
            >
              {row.original.target.name ?? row.original.target.id}
            </span>
            <span className="block text-xs text-muted-foreground">
              {targetLabels[row.original.target.type] ?? row.original.target.type}
            </span>
          </>
        ),
      },
      ...(workspace
        ? []
        : [
            {
              id: "workspace",
              header: "Workspace",
              cell: ({ row }: CellContext<AdminTableFeatures, EventTrailEvent, unknown>) => (
                <span
                  className="block truncate"
                  title={row.original.workspace?.name ?? row.original.workspace?.id}
                >
                  {row.original.workspace?.name ?? row.original.workspace?.id ?? "Organization"}
                </span>
              ),
            } satisfies ColumnDef<AdminTableFeatures, EventTrailEvent>,
          ]),
      {
        accessorKey: "result",
        header: "Result",
        cell: ({ row }) => <ResultBadge result={row.original.result} />,
      },
    ],
    [actorImages, workspace]
  )
  const events = trail?.eventTrail.events ?? []
  const table = useTable({ columns, data: events, features: adminTableFeatures })

  return (
    <Sheet open={selected !== undefined} onOpenChange={(open) => !open && setSelected(undefined)}>
      {trail ? (
        <>
          <EventTrailFilters
            actorImages={trail.actorImages}
            filters={trail.filters}
            hideWorkspace={workspace}
            options={trail.eventTrail.filter_options}
          />
          {trail.chartError ? (
            <RequestError
              compact
              className="p-4 md:p-6"
              title="Could not load event activity"
              error={trail.chartError}
            />
          ) : null}
          {trail.chart ? <EventsChart data={trail.chart} /> : null}
        </>
      ) : (
        <>
          <div
            aria-label="Loading event trail"
            className="mt-4 flex min-h-12 items-center gap-1.5 border-b px-4 py-2 md:px-6"
            role="status"
          >
            <Skeleton className="h-7 w-58" />
            <Skeleton className="h-7 w-21.5" />
          </div>
          <EventsChartSkeleton />
        </>
      )}
      <AdminDataGrid
        ariaLabel={workspace ? "Workspace event trail events" : "Organization event trail events"}
        emptyState={
          <AdministrationState
            description="No events match these filters. Change the date range or filters."
            kind="empty"
            title="No events"
          />
        }
        layout={layout}
        loading={!trail}
        loadingRows={8}
        onRowActivate={setSelected}
        pagination={
          trail ? (
            <TokenTablePagination
              hasNextPage={Boolean(trail.eventTrail.next_page_token)}
              nextPageToken={trail.eventTrail.next_page_token}
            />
          ) : undefined
        }
        rowAriaLabel={(event) => `View event trail event: ${eventAction(event)}`}
        rows={events}
        table={table}
      />
      <SheetContent size="md" className="gap-0 overflow-hidden">
        {selected ? (
          <>
            <SheetHeader>
              <SheetTitle className="truncate font-mono">{eventAction(selected)}</SheetTitle>
              <SheetDescription className="truncate">
                {selected.target.name ?? selected.target.id} ·{" "}
                <RelativeDateTime value={selected.created_at} />
              </SheetDescription>
            </SheetHeader>
            <div className="min-h-0 flex-1 overflow-y-auto">
              <CodeBlock
                className="min-h-full rounded-none border-0 [&>div]:overflow-y-visible"
                code={JSON.stringify(selected, null, 2)}
                language="json"
                showLineNumbers
              />
            </div>
          </>
        ) : null}
      </SheetContent>
    </Sheet>
  )
}
