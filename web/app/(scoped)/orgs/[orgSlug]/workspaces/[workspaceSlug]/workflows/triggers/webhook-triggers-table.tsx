"use client"

import * as React from "react"
import type { Route } from "next"
import { type ColumnDef, useTable } from "@tanstack/react-table"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { TokenTablePagination } from "@/components/table-pagination"
import { Status, statuses } from "@/components/status"
import { RelativeDateTime } from "@/components/ui/table"
import { workflowPath } from "@/lib/workflow-routes"

export type WebhookTriggerRow = {
  apiKeyID: string
  /** Missing once the key is deleted. */
  apiKey?: { display: string; name?: string; revoked: boolean }
  lastTriggeredAt: string
  workflowName: string
}

const layout: Record<string, AdminColumnLayout> = {
  api_key: { minWidth: 192, contentMaxWidth: 352 },
  workflow_name: { minWidth: 192, contentMaxWidth: 288, hiddenBelow: "lg" },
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

  const columns = React.useMemo<ColumnDef<AdminTableFeatures, WebhookTriggerRow>[]>(
    () => [
      {
        id: "api_key",
        header: "API key",
        cell: ({ row: { original } }) => (
          <div className="flex min-w-0 flex-col">
            {original.apiKey ? (
              <div className="flex min-w-0 items-center gap-2">
                <span className="truncate font-medium">
                  {original.apiKey.name || "Unnamed key"}
                </span>
                <code className="hidden shrink-0 text-xs text-muted-foreground sm:inline">
                  {original.apiKey.display}
                </code>
                {original.apiKey.revoked ? <Status {...statuses.apiKey.revoked} /> : null}
              </div>
            ) : (
              <span className="text-muted-foreground">Deleted key</span>
            )}
            {scoped ? null : (
              <span className="truncate font-mono text-xs text-muted-foreground lg:hidden">
                {original.workflowName}
              </span>
            )}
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
    [scoped]
  )
  const table = useTable({
    data: rows,
    columns,
    features: adminTableFeatures,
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
