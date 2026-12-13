"use client"

import { Bot } from "lucide-react"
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
import { agentColumns, agentLayout, AgentTableContext } from "./agent-columns"
import { AdminDataGrid, adminTableFeatures } from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { watchAgentsQueryOptions } from "@/components/agent-readiness"
import { TokenTablePagination } from "@/components/table-pagination"
import type { AgentActionScope } from "@/features/agents/actions"
import type { FormState } from "@/data/types"
import { useServerSorting } from "@/lib/use-token-pagination"

export function AgentTable({
  agents,
  canCreate,
  immutableSkills,
  sandboxes,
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
  initialNextSandboxPageToken: string
  nextPageToken: string
  sortBy: ResourceSortByQuery
  sortOrder: SortOrderQuery
  deleteAgentAction: (agentName: string, state: FormState, formData: FormData) => Promise<FormState>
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
        initialNextSandboxPageToken,
        actionScope,
      }}
    >
      <AdminDataGrid
        ariaLabel="Agents"
        emptyState={
          <AdministrationState
            icon={Bot}
            kind={canCreate ? "welcome" : "empty"}
            title="No agents"
            description={
              canCreate ? "Create an agent with a sandbox, skills, and tools." : undefined
            }
          />
        }
        layout={agentLayout}
        pagination={<TokenTablePagination nextPageToken={nextPageToken} />}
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
