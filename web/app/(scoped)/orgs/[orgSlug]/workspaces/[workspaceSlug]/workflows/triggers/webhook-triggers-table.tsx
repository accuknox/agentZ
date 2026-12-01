"use client"

import * as React from "react"
import type { Route } from "next"
import { getCoreRowModel, type ColumnDef, useReactTable } from "@tanstack/react-table"
import { AdminDataGrid, type AdminColumnLayout } from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { TokenTablePagination } from "@/components/table-pagination"
import { Badge } from "@/components/ui/badge"
import { RelativeDateTime } from "@/components/ui/table"
import { workflowPath } from "@/lib/workflow-routes"

export type WebhookTriggerRow = {
  apiKeyID: string
  apiKeyDisplay: string
  apiKeyName?: string
  deleted: boolean
  lastTriggeredAt: string
  workflowName: string
}

const layout: Record<string, AdminColumnLayout> = {
  api_key: { minWidth: 256, contentMaxWidth: 352 },
  workflow_name: { minWidth: 192, contentMaxWidth: 288 },
  last_triggered: { minWidth: 160, width: 160 },
}

export function WebhookTriggersTable({
  agentName,
  basePath,
  hasNextPage,
  nextPageToken,
  rows,
  scoped,
}: {
  agentName: string
  basePath: string
  hasNextPage: boolean
  nextPageToken: string
  rows: WebhookTriggerRow[]
  /** Lists one workflow's webhooks, so the workflow column is redundant. */
  scoped: boolean
}) {
  "use no memo"

  const columns = React.useMemo<ColumnDef<WebhookTriggerRow>[]>(
    () => [
      {
        id: "api_key",
        header: "API key",
        cell: ({ row }) => (
          <div className="flex min-w-0 items-center gap-2">
            <span className="truncate font-medium">{row.original.apiKeyName || "Deleted key"}</span>
            <code className="shrink-0 text-xs text-muted-foreground">
              {row.original.apiKeyDisplay}
            </code>
            {row.original.deleted ? <Badge variant="outline">Deleted</Badge> : null}
          </div>
        ),
      },
      {
        accessorKey: "workflowName",
        id: "workflow_name",
        header: "Workflow",
        cell: ({ row }) => <span className="font-mono text-sm">{row.original.workflowName}</span>,
      },
      {
        accessorKey: "lastTriggeredAt",
        id: "last_triggered",
        header: "Last triggered",
        cell: ({ row }) => <RelativeDateTime value={row.original.lastTriggeredAt} />,
      },
    ],
    []
  )
  // eslint-disable-next-line react-hooks/incompatible-library -- TanStack Table is not React Compiler compatible yet.
  const table = useReactTable({
    data: rows,
    columns,
    getCoreRowModel: getCoreRowModel(),
    manualPagination: true,
    state: { columnVisibility: { workflow_name: !scoped } },
  })

  return (
    <AdminDataGrid
      ariaLabel="Webhook triggers"
      emptyState={
        <AdministrationState
          kind="empty"
          title="No webhook triggers"
          description="A webhook appears here after an API key first starts a run."
        />
      }
      layout={layout}
      pagination={<TokenTablePagination hasNextPage={hasNextPage} nextPageToken={nextPageToken} />}
      rowHref={(row) =>
        `${workflowPath(basePath, agentName, row.workflowName)}/runs?trigger_type=Webhook&webhook_api_key_id=${encodeURIComponent(row.apiKeyID)}` as Route
      }
      rows={rows}
      table={table}
    />
  )
}
