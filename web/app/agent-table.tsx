"use client"

import type { Route } from "next"
import { useQuery } from "@tanstack/react-query"
import { type SortingState, useTable } from "@tanstack/react-table"
import type {
  Agent,
  ResourceSortByQuery,
  Sandbox,
  Skill,
  SortOrderQuery,
} from "@/lib/gateway/client"
import { agentColumns, agentLayout, AgentTableContext } from "@/app/agent-columns"
import { AdminDataGrid, adminTableFeatures } from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { watchAgentsQueryOptions } from "@/components/agent-readiness"
import { TokenTablePagination } from "@/components/table-pagination"
import type { AgentActionScope } from "@/data/agent.actions"
import type { DeleteAgentFormState } from "@/data/types"
import { useServerSorting } from "@/lib/use-token-pagination"

export function AgentTable({
  agents,
  canCreate,
  immutableSkills,
  sandboxes,
  hasNextPage,
  initialHasNextSandboxPage,
  initialNextSandboxPageToken,
  nextPageToken,
  sortBy,
  sortOrder,
  deleteAgentAction,
  actionScope,
}: {
  agents: Agent[]
  canCreate: boolean
  immutableSkills: Skill[]
  sandboxes: Sandbox[]
  hasNextPage: boolean
  initialHasNextSandboxPage: boolean
  initialNextSandboxPageToken: string
  nextPageToken: string
  sortBy: ResourceSortByQuery
  sortOrder: SortOrderQuery
  deleteAgentAction: (
    agentName: string,
    state: DeleteAgentFormState,
    formData: FormData
  ) => Promise<DeleteAgentFormState>
  actionScope: AgentActionScope
}) {
  "use no memo"

  const sorting: SortingState = [{ id: sortBy, desc: sortOrder === "desc" }]
  const { onSortingChange } = useServerSorting({
    fields: { name: "name", created_at: "created_at" } satisfies Record<
      string,
      ResourceSortByQuery
    >,
    pageTokenKey: "page_token",
    sorting,
    tokenStackKey: "token_stack",
  })
  const query = useQuery({
    ...watchAgentsQueryOptions(
      actionScope.workspaceId,
      agents,
      agents.map((agent) => agent.name)
    ),
    enabled: agents.length > 0,
  })
  const rows = query.data ?? agents

  const table = useTable({
    data: rows,
    columns: agentColumns,
    getRowId: (agent) => agent.name,
    features: adminTableFeatures,
    manualSorting: true,
    onSortingChange,
    state: {
      sorting,
      columnVisibility: {
        actions: rows.some((agent) => agent.capabilities.modify || agent.capabilities.delete),
      },
    },
  })

  return (
    <AgentTableContext
      value={{
        deleteAgentAction,
        immutableSkills,
        sandboxes,
        initialHasNextSandboxPage,
        initialNextSandboxPageToken,
        actionScope,
      }}
    >
      <AdminDataGrid
        ariaLabel="Agents"
        emptyState={
          <AdministrationState kind={canCreate ? "welcome" : "empty"} title="No agents" />
        }
        layout={agentLayout}
        pagination={
          <TokenTablePagination hasNextPage={hasNextPage} nextPageToken={nextPageToken} />
        }
        rowHref={(agent) =>
          `${actionScope.workspacePath}/agents/${encodeURIComponent(agent.name)}` as Route
        }
        rows={rows}
        table={table}
      />
    </AgentTableContext>
  )
}

export function AgentTableSkeleton() {
  "use no memo"

  const table = useTable({ data: [], columns: agentColumns, features: adminTableFeatures })
  return (
    <AdminDataGrid
      ariaLabel="Agents"
      emptyState={null}
      layout={agentLayout}
      loading
      loadingRows={6}
      rows={[]}
      table={table}
    />
  )
}
