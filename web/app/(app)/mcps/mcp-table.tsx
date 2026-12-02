"use client"

import * as React from "react"
import { experimental_streamedQuery as streamedQuery } from "@tanstack/react-query"
import { queryOptions, useQuery } from "@tanstack/react-query"
import { type SortingState, useTable } from "@tanstack/react-table"
import {
  watchMcpConnections,
  type McpConnectionSummary,
  type ResourceSortByQuery,
  type SortOrderQuery,
  type WatchMcpConnectionsEvent,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { TokenTablePagination } from "@/components/table-pagination"
import { AdminDataGrid, adminTableFeatures } from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import type { DeleteMcpFormState } from "@/data/mcp.actions"
import { createMcpColumns, mcpColumnLayout } from "./mcp-columns"
import { McpViewSheet } from "./mcp-view-sheet"
import { useServerSorting } from "@/lib/use-token-pagination"

const watchMcpConnectionsQueryOptions = (
  connectionNames: string[],
  mcpConnections: McpConnectionSummary[],
  workspaceId?: string
) =>
  queryOptions({
    queryKey: ["watchMcpConnections", workspaceId, connectionNames] as const,
    enabled: connectionNames.length > 0,
    placeholderData: mcpConnections,
    queryFn: streamedQuery<
      WatchMcpConnectionsEvent,
      McpConnectionSummary[],
      readonly ["watchMcpConnections", string | undefined, string[]]
    >({
      initialValue: mcpConnections,
      reducer: (rows, event) => {
        const byReference = new Map(rows.map((row) => [JSON.stringify([row.scope, row.name]), row]))

        for (const connection of event.mcp_connections) {
          const reference = JSON.stringify([connection.scope, connection.name])
          if (!byReference.has(reference)) {
            continue
          }
          byReference.set(reference, connection)
        }

        return rows.map((row) => byReference.get(JSON.stringify([row.scope, row.name])) ?? row)
      },
      refetchMode: "reset",
      streamFn: async ({ signal }) => {
        const result = await watchMcpConnections({
          baseUrl: await getGatewayBaseURL(),
          body: {
            connections: connectionNames.map((name) => ({
              name,
              scope: workspaceId ? "Workspace" : "Organisation",
            })),
          },
          signal,
          headers: workspaceId ? { "X-AgentZ-Workspace-ID": workspaceId } : undefined,
        })
        return result.stream
      },
    }),
    refetchOnMount: "always",
    refetchOnReconnect: "always",
    refetchOnWindowFocus: false,
    retry: true,
    retryDelay: (attempt) => Math.min(1000 * 2 ** attempt, 10_000),
    staleTime: Infinity,
  })

/** Without a page, the grid holds its loading layout. */
export function McpTable({
  canCreate,
  deleteMcpAction,
  page,
  sort,
  workspaceId,
}: {
  canCreate: boolean
  deleteMcpAction: (
    name: string,
    state: DeleteMcpFormState,
    formData: FormData
  ) => Promise<DeleteMcpFormState>
  page?: { mcpConnections: McpConnectionSummary[]; hasNextPage: boolean; nextPageToken: string }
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
  const connectionNames = mcpConnections
    .filter((connection) => connection.scope === (workspaceId ? "Workspace" : "Organisation"))
    .map((connection) => connection.name)
  const query = useQuery(
    watchMcpConnectionsQueryOptions(connectionNames, mcpConnections, workspaceId)
  )
  const rows = query.data ?? mcpConnections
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
    manualSorting: true,
    onSortingChange,
    state: { sorting },
  })

  return (
    <div className="flex min-w-0 flex-col gap-4">
      <AdminDataGrid
        ariaLabel="MCP connections"
        emptyState={
          <AdministrationState kind={canCreate ? "welcome" : "empty"} title="No MCP connections" />
        }
        layout={mcpColumnLayout}
        loading={!page}
        onRowActivate={setViewConnection}
        pagination={
          page ? (
            <TokenTablePagination
              hasNextPage={page.hasNextPage}
              nextPageToken={page.nextPageToken}
            />
          ) : undefined
        }
        rowAriaLabel={(connection) => `View ${connection.name}`}
        rows={rows}
        table={table}
      />
      {viewConnection ? (
        <McpViewSheet
          name={viewConnection.name}
          scope={viewConnection.scope}
          workspaceId={workspaceId}
          open
          onOpenChangeAction={(open) => {
            if (!open) {
              setViewConnection(undefined)
            }
          }}
        />
      ) : null}
    </div>
  )
}
