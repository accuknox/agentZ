"use client"

import { useMemo, useState } from "react"
import { type CellContext, type ColumnDef, useTable } from "@tanstack/react-table"
import { AdministrationPageHeader } from "@/components/administration"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { EventsChart } from "@/components/events-chart"
import { TokenTablePagination } from "@/components/table-pagination"
import { CodeBlock } from "@/components/ai-elements/code-block"
import { Sheet, SheetContent, SheetTitle } from "@/components/ui/sheet"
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
  created_at: { minWidth: 144, width: 144 },
  actor: { minWidth: 224, contentMaxWidth: 288, hiddenBelow: "@4xl" },
  action: { minWidth: 192, contentMaxWidth: 288 },
  target: { minWidth: 224, contentMaxWidth: 288 },
  workspace: { minWidth: 224, contentMaxWidth: 288, hiddenBelow: "@6xl" },
  result: { minWidth: 112, width: 112 },
} satisfies Record<string, AdminColumnLayout>

export function EventTrailEvents({
  actorImages,
  chart,
  chartError,
  eventTrail,
  filters,
  workspace,
}: {
  actorImages: Record<string, string>
  chart?: EventsChartData
  chartError?: GatewayError
  eventTrail: ListEventTrailEventsResponse
  filters: EventTrailFilter[]
  workspace?: { name: string }
}) {
  "use no memo"

  const [selected, setSelected] = useState<EventTrailEvent>()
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
            image={row.original.actor.id ? actorImages[row.original.actor.id] : undefined}
            name={row.original.actor.name ?? row.original.actor.id ?? "System"}
          />
        ),
      },
      {
        accessorKey: "action",
        header: "Event",
        cell: ({ row }) => (
          <>
            <span className="font-mono text-sm font-medium">
              {row.original.action.replace("guardrail_connection", "guardrail_provider")}
            </span>
            <span
              className={cn("mt-1 block text-xs text-muted-foreground", whileHidden(layout.actor))}
            >
              {row.original.actor.name ??
                row.original.actor.email ??
                row.original.actor.id ??
                "System"}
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
            <span className="text-xs text-muted-foreground">
              {targetLabels[row.original.target.type] ?? row.original.target.type}
            </span>
          </>
        ),
      },
      ...(!workspace
        ? [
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
          ]
        : []),
      {
        accessorKey: "result",
        header: "Result",
        cell: ({ row }) => <ResultBadge result={row.original.result} />,
      },
    ],
    [actorImages, workspace]
  )
  const table = useTable({
    columns,
    data: eventTrail.events,
    features: adminTableFeatures,
  })

  return (
    <Sheet open={selected !== undefined} onOpenChange={(open) => !open && setSelected(undefined)}>
      <div className="flex min-w-0 flex-col">
        <AdministrationPageHeader title="Event trail" />
        <EventTrailFilters
          actorImages={actorImages}
          filters={filters}
          hideWorkspace={Boolean(workspace)}
          options={eventTrail.filter_options}
        />
        {chartError ? (
          <RequestError
            compact
            className="p-4 md:p-6"
            title="Could not load event activity"
            error={chartError}
          />
        ) : null}
        {chart ? <EventsChart data={chart} /> : null}
        <AdminDataGrid
          ariaLabel={
            workspace ? `${workspace.name} event trail events` : "Organization event trail events"
          }
          emptyState={<p className="py-8 text-center text-muted-foreground">No events found.</p>}
          layout={layout}
          onRowActivate={setSelected}
          pagination={
            <TokenTablePagination
              hasNextPage={Boolean(eventTrail.next_page_token)}
              nextPageToken={eventTrail.next_page_token}
            />
          }
          rowAriaLabel={(event) =>
            `View event trail event: ${event.action.replace("guardrail_connection", "guardrail_provider")}`
          }
          rows={eventTrail.events}
          table={table}
        />
      </div>
      <SheetContent size="md" className="gap-0 overflow-hidden p-0">
        <SheetTitle className="sr-only">Event trail event</SheetTitle>
        <div className="min-h-0 flex-1 overflow-y-auto">
          {selected ? (
            <CodeBlock
              className="min-h-full rounded-none border-0 [&>div]:overflow-y-visible"
              code={JSON.stringify(selected, null, 2)}
              language="json"
              showLineNumbers
            />
          ) : null}
        </div>
      </SheetContent>
    </Sheet>
  )
}
