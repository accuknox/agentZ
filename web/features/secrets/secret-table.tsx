"use client"

import { Lock } from "lucide-react"
import * as React from "react"
import { type SortingState, useTable } from "@tanstack/react-table"
import {
  watchSecrets,
  type SecretListItem,
  type SecretSortByQuery,
  type SortOrderQuery,
  type WatchSecretsEvent,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { TokenTablePagination } from "@/components/table-pagination"
import { AdminDataGrid, adminTableFeatures } from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { createSecretColumns, secretColumnLayout } from "./secret-columns"
import type { DeleteSecretFormAction } from "@/data/types"
import { useServerSorting } from "@/lib/use-token-pagination"
import { useStreamedRows } from "@/lib/use-streamed-rows"

/** SecretTableSkeleton holds the grid's loading layout before the page's Agent resolves. */
export function SecretTableSkeleton() {
  return (
    <SecretTable
      agentName=""
      canDelete={false}
      deleteSecretAction={async (_key, state) => state}
      sortBy="key"
      sortOrder="asc"
      workspaceId=""
    />
  )
}

/** Without a page, the grid holds its loading layout. */
export function SecretTable({
  agentName,
  canCreate,
  canDelete,
  deleteSecretAction,
  page,
  sortBy,
  sortOrder,
  workspaceId,
}: {
  agentName: string
  canCreate?: boolean
  canDelete: boolean
  deleteSecretAction: DeleteSecretFormAction
  page?: { items: SecretListItem[]; nextPageToken: string }
  sortBy: SecretSortByQuery
  sortOrder: SortOrderQuery
  workspaceId: string
}) {
  "use no memo"

  const sorting: SortingState = [
    { id: sortBy === "created_at" ? "age" : "key", desc: sortOrder === "desc" },
  ]
  const { onSortingChange } = useServerSorting({
    fields: { age: "created_at", key: "key" } satisfies Record<string, SecretSortByQuery>,
    pageTokenKey: "page_token",
    sorting,
    tokenStackKey: "token_stack",
  })

  const secrets = page?.items ?? []
  const keys = secrets.map((secret) => secret.key)
  const rows = useStreamedRows({
    queryKey: ["watchSecrets", workspaceId, agentName, keys],
    rows: secrets,
    id: (secret) => secret.key,
    updates: (event: WatchSecretsEvent) => event.items,
    stream: async (signal) => {
      const result = await watchSecrets({
        baseUrl: await getGatewayBaseURL(),
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { agentName },
        body: { keys },
        signal,
      })
      return result.stream
    },
  })
  const columns = React.useMemo(
    () => createSecretColumns(agentName, deleteSecretAction, canDelete),
    [agentName, deleteSecretAction, canDelete]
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
    <AdminDataGrid
      ariaLabel="Secrets"
      emptyState={
        <AdministrationState
          icon={Lock}
          kind={canCreate ? "welcome" : "empty"}
          title="No secrets"
          description="Store credentials for services your agents use."
        />
      }
      layout={secretColumnLayout}
      loading={!page}
      pagination={page ? <TokenTablePagination nextPageToken={page.nextPageToken} /> : undefined}
      rows={rows}
      table={table}
    />
  )
}
