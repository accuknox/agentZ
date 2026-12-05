"use client"

import * as React from "react"
import { experimental_streamedQuery as streamedQuery } from "@tanstack/react-query"
import { queryOptions, useQuery } from "@tanstack/react-query"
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

const watchSecretsQueryOptions = (
  agentName: string,
  workspaceId: string,
  secrets: SecretListItem[]
) =>
  queryOptions({
    queryKey: [
      "watchSecrets",
      workspaceId,
      agentName,
      secrets.map((secret) => secret.key),
    ] as const,
    enabled: secrets.length > 0,
    placeholderData: secrets,
    queryFn: streamedQuery<
      WatchSecretsEvent,
      SecretListItem[],
      readonly ["watchSecrets", string, string, string[]]
    >({
      initialValue: secrets,
      reducer: (rows, event) => {
        const byKey = new Map(rows.map((row) => [row.key, row]))

        for (const secret of event.items) {
          if (!byKey.has(secret.key)) {
            continue
          }
          byKey.set(secret.key, secret)
        }

        return rows.map((row) => byKey.get(row.key) ?? row)
      },
      refetchMode: "reset",
      streamFn: async ({ signal }) => {
        const result = await watchSecrets({
          baseUrl: await getGatewayBaseURL(),
          headers: {
            "X-AgentZ-Workspace-ID": workspaceId,
          },
          path: {
            agentName,
          },
          body: {
            keys: secrets.map((secret) => secret.key),
          },
          signal,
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
  canCreate: boolean
  canDelete: boolean
  deleteSecretAction: DeleteSecretFormAction
  page?: { items: SecretListItem[]; hasNextPage: boolean; nextPageToken: string }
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
  const query = useQuery(watchSecretsQueryOptions(agentName, workspaceId, secrets))
  const rows = query.data ?? secrets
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
      emptyState={<AdministrationState kind={canCreate ? "welcome" : "empty"} title="No secrets" />}
      layout={secretColumnLayout}
      loading={!page}
      pagination={
        page ? (
          <TokenTablePagination hasNextPage={page.hasNextPage} nextPageToken={page.nextPageToken} />
        ) : undefined
      }
      rows={rows}
      table={table}
    />
  )
}
