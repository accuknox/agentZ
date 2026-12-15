"use client"
import { resourceKey } from "@/lib/resource-reference"
import dynamic from "next/dynamic"
import { McpSheetSkeleton } from "./mcp-sheet-skeleton"

import * as React from "react"
import { Cable } from "lucide-react"
import { type SortingState, useTable } from "@tanstack/react-table"
import {
  watchMcpConnections,
  type McpConnectionSummary,
  type ResourceSortByQuery,
  type SortOrderQuery,
  type WatchMcpConnectionsEvent,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { browserCall } from "@/lib/gateway/call"
import { TokenTablePagination } from "@/components/table-pagination"
import { AdminDataGrid, adminTableFeatures } from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import type { FormState } from "@/data/types"
import { createMcpColumns, mcpColumnLayout } from "./mcp-columns"
import { useServerSorting } from "@/lib/use-token-pagination"
import { useStreamedRows } from "@/lib/use-streamed-rows"
const McpViewSheet = dynamic(() => import("./mcp-view-sheet").then((m) => m.McpViewSheet))

/** McpTableSkeleton holds the grid's loading layout before the page's scope resolves. */
export function McpTableSkeleton({ workspace }: { workspace: boolean }) {
  return (
    <McpTable
      deleteMcpAction={async (_name, state) => state}
      organizationId=""
      sort={{ by: "created_at", order: "desc" }}
      workspaceId={workspace ? "" : undefined}
    />
  )
}

/** Without a page, the grid holds its loading layout. */
export function McpTable({
  canCreate,
  deleteMcpAction,
  organizationId,
  page,
  sort,
  workspaceId,
}: {
  canCreate?: boolean
  deleteMcpAction: (name: string, state: FormState, formData: FormData) => Promise<FormState>
  organizationId: string
  page?: { mcpConnections: McpConnectionSummary[]; nextPageToken: string }
  sort?: { by: ResourceSortByQuery; order: SortOrderQuery }
  workspaceId?: string
}) {
  "use no memo"

  const sorting: SortingState = sort
    ? [{ id: sort.by === "created_at" ? "age" : "name", desc: sort.order === "desc" }]
    : []
  const { onSortingChange } = useServerSorting({
    fields: { age: "created_at", name: "name" } satisfies Record<string, ResourceSortByQuery>,
    pageTokenKey: "page_token",
    sorting,
    tokenStackKey: "token_stack",
  })

  const [viewConnection, setViewConnection] = React.useState<McpConnectionSummary>()
  const mcpConnections = page?.mcpConnections ?? []
  const scope = workspaceId ? "Workspace" : "Organisation"
  const watched = (connection: McpConnectionSummary) => connection.scope === scope
  const connections = mcpConnections.filter(watched).map(({ name, scope }) => ({ name, scope }))
  const rows = useStreamedRows({
    queryKey: ["watchMcpConnections", organizationId, workspaceId, connections],
    rows: mcpConnections,
    events: "changes",
    watched,
    id: resourceKey,
    updates: (event: WatchMcpConnectionsEvent) => event.mcp_connections,
    watch: async (options) =>
      watchMcpConnections({
        baseUrl: await getGatewayBaseURL(options.signal),
        body: { connections },
        ...browserCall({ organizationId, workspaceId }),
        ...options,
      }),
  })
  const columns = React.useMemo(
    () =>
      createMcpColumns({
        deleteMcpAction,
        showOrganization: workspaceId !== undefined,
        onViewAction: setViewConnection,
      }),
    [deleteMcpAction, workspaceId]
  )

  const table = useTable({
    data: rows,
    columns,
    features: adminTableFeatures,
    getRowId: resourceKey,
    manualSorting: true,
    onSortingChange,
    state: { sorting },
  })

  return (
    <div className="flex min-w-0 flex-col gap-4">
      <AdminDataGrid
        ariaLabel="MCP connections"
        emptyState={
          <AdministrationState
            icon={Cable}
            kind={canCreate ? "welcome" : "empty"}
            title="No MCP connections"
            description="Connect an MCP server to give agents access to its tools."
          />
        }
        layout={mcpColumnLayout}
        loading={!page}
        onRowActivate={setViewConnection}
        pagination={page ? <TokenTablePagination nextPageToken={page.nextPageToken} /> : undefined}
        rowAriaLabel={(connection) => `View ${connection.name}`}
        rows={rows}
        table={table}
      />
      {viewConnection ? (
        <React.Suspense
          fallback={
            <McpSheetSkeleton view onOpenChange={(open) => !open && setViewConnection(undefined)} />
          }
        >
          <McpViewSheet
            name={viewConnection.name}
            organizationId={organizationId}
            scope={viewConnection.scope}
            workspaceId={workspaceId}
            open
            onOpenChangeAction={(open) => {
              if (!open) {
                setViewConnection(undefined)
              }
            }}
          />
        </React.Suspense>
      ) : null}
    </div>
  )
}
