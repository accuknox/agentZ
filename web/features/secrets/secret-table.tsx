"use client"

import { Lock } from "lucide-react"
import type { SortingState } from "@tanstack/react-table"
import {
  watchSecrets,
  type SecretListItem,
  type SecretSortByQuery,
  type SortOrderQuery,
  type WatchSecretsEvent,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { TokenTablePagination } from "@/components/table-pagination"
import { AdministrationState } from "@/components/administration"
import type { SecretSealing } from "./sealing"
import { SecretGrid, secretRowId } from "./secret-columns"
import type { DeleteSecretFormAction, PutSecretFormState } from "@/data/types"
import type { SaveLoginInput } from "./actions"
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
  saveLoginAction,
  sealing,
  sortBy,
  sortOrder,
  workspaceId,
}: {
  agentName: string
  canCreate?: boolean
  canDelete: boolean
  deleteSecretAction: DeleteSecretFormAction
  page?: { items: SecretListItem[]; nextPageToken: string }
  /** Set when the person may replace website logins. */
  saveLoginAction?: (agentName: string, input: SaveLoginInput) => Promise<PutSecretFormState>
  /** Lets a person replace or cancel values on the organization's own cluster. */
  sealing?: SecretSealing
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
    events: "changes",
    id: secretRowId,
    updates: (event: WatchSecretsEvent) => event.items,
    watch: async (options) =>
      watchSecrets({
        baseUrl: await getGatewayBaseURL(options.signal),
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        path: { agentName },
        body: { keys },
        ...options,
      }),
  })

  return (
    <SecretGrid
      key={JSON.stringify([workspaceId, agentName])}
      agentName={agentName}
      deleteAction={canDelete ? deleteSecretAction.bind(null, agentName) : undefined}
      saveLoginAction={saveLoginAction?.bind(null, agentName)}
      sealing={sealing}
      sorting={sorting}
      onSortingChange={onSortingChange}
      emptyState={
        <AdministrationState
          icon={Lock}
          kind={canCreate ? "welcome" : "empty"}
          title="No secrets"
          description="Store credentials for services your agents use."
        />
      }
      pagination={page ? <TokenTablePagination nextPageToken={page.nextPageToken} /> : undefined}
      rows={page ? rows : undefined}
    />
  )
}
