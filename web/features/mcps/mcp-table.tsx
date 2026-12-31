"use client"
import { resourceKey } from "@/lib/resource-reference"
import dynamic from "next/dynamic"
import { McpSheetSkeleton } from "./mcp-sheet-skeleton"

import * as React from "react"
import { Cable } from "lucide-react"
import { type SortingState, useTable } from "@tanstack/react-table"
import {
  listMcpConnections,
  watchMcpConnections,
  type McpConnectionSummary,
  type ResourceSortByQuery,
  type SortOrderQuery,
  type WatchMcpConnectionsEvent,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { browserCall } from "@/lib/gateway/call"
import { useRefreshWhenSettled } from "@/hooks/use-refresh-when-settled"
import { TokenTablePagination } from "@/components/table-pagination"
import { AdminDataGrid, adminTableFeatures } from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import type { FormState } from "@/data/types"
import { createMcpColumns, mcpColumnLayout } from "./mcp-columns"
import type { McpSealing } from "./sealing"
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
  live = true,
  installationId,
  organizationId,
  page,
  sealing,
  sort,
  workspaceId,
}: {
  canCreate?: boolean
  /** Unset while the cluster that reports status is disconnected. */
  live?: boolean
  /** Set for the organization's own cluster. */
  sealing?: McpSealing
  deleteMcpAction: (name: string, state: FormState, formData: FormData) => Promise<FormState>
  /** The cluster that holds organization connections. Unset for Hosted and workspaces. */
  installationId?: string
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
  const watched = (connection: McpConnectionSummary) => live && connection.scope === scope
  const connections = mcpConnections.filter(watched).map(({ name, scope }) => ({ name, scope }))
  const rows = useStreamedRows({
    queryKey: ["watchMcpConnections", organizationId, workspaceId ?? installationId, connections],
    rows: mcpConnections,
    events: "changes",
    watched,
    id: resourceKey,
    updates: (event: WatchMcpConnectionsEvent) => event.mcp_connections,
    watch: async (options) =>
      watchMcpConnections({
        baseUrl: await getGatewayBaseURL(options.signal),
        body: { connections },
        ...browserCall({ installationId, organizationId, workspaceId }),
        ...options,
      }),
  })
  // Only a connected cluster can finish pending credentials or stream their progress.
  useRefreshWhenSettled({
    interval: 5000,
    pending: !live,
    queryKey: ["mcpClusterReconnected", organizationId, workspaceId ?? installationId],
    settled: async (signal) => {
      const { data, error } = await listMcpConnections({
        ...browserCall({ installationId, organizationId, workspaceId }, signal),
        baseUrl: await getGatewayBaseURL(signal),
        query: { allow_summary: true, limit: 1 },
      })
      if (error) throw new Error(error.message)
      return !data.summaries
    },
  })
  const columns = React.useMemo(
    () =>
      createMcpColumns({
        deleteMcpAction,
        sealing,
        showOrganization: workspaceId !== undefined,
        onViewAction: setViewConnection,
      }),
    [deleteMcpAction, sealing, workspaceId]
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
        onRowActivate={(connection) => connection.revision && setViewConnection(connection)}
        pagination={
          page && live ? <TokenTablePagination nextPageToken={page.nextPageToken} /> : undefined
        }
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
            installationId={installationId}
            sealing={sealing}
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
