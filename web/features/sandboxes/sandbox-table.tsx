"use client"

import { Box } from "lucide-react"
import * as React from "react"
import { type SortingState, useTable } from "@tanstack/react-table"
import {
  listSandboxes,
  type ListSandboxesData,
  type ResourceSortByQuery,
  type Sandbox,
  type SortOrderQuery,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { useRefreshWhenSettled } from "@/hooks/use-refresh-when-settled"
import { createSandboxColumns } from "./sandbox-columns"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { TokenTablePagination } from "@/components/table-pagination"
import type { FormState } from "@/data/types"
import type { Route } from "next"
import { useServerSorting } from "@/lib/use-token-pagination"

const layout = {
  name: { minWidth: 160, contentMaxWidth: 240 },
  environment: { minWidth: 112, width: 112 },
  packages: { minWidth: 96, width: 96, hiddenBelow: "@lg" },
  allowed_hosts: { minWidth: 96, width: 96, hiddenBelow: "@xl" },
  models: { minWidth: 128, width: 128, hiddenBelow: "@md" },
  mcps: { minWidth: 64, width: 64, hiddenBelow: "@4xl" },
  skills: { minWidth: 80, width: 80, hiddenBelow: "@4xl" },
  created_by: { minWidth: 112, width: 112, hiddenBelow: "@6xl" },
  last_modified_by: { minWidth: 112, width: 112, hiddenBelow: "@6xl" },
  created_at: { minWidth: 112, width: 112, hiddenBelow: "@2xl" },
  actions: { minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

/** SandboxTableSkeleton holds the grid's loading layout before the page's scope resolves. */
export function SandboxTableSkeleton({ workspace }: { workspace: boolean }) {
  return (
    <SandboxTable
      basePath=""
      deleteSandboxAction={async (_name, state) => state}
      showOrganization={workspace}
      sort={{ by: "name", order: "asc" }}
    />
  )
}

/** Without a page, the grid holds its loading layout. */
export function SandboxTable({
  basePath,
  canCreate,
  deleteSandboxAction,
  page,
  query,
  showOrganization,
  sort,
  workspaceId,
}: {
  basePath: string
  canCreate?: boolean
  deleteSandboxAction: (name: string, state: FormState, formData: FormData) => Promise<FormState>
  page?: { sandboxes: Sandbox[]; nextPageToken: string }
  query?: ListSandboxesData["query"]
  showOrganization: boolean
  sort?: { by: ResourceSortByQuery; order: SortOrderQuery }
  workspaceId?: string
}) {
  "use no memo"

  const sandboxes = page?.sandboxes ?? []
  const building = sandboxes
    .filter((sandbox) => sandbox.environment.state === "building")
    .map((sandbox) => sandbox.name)
  useRefreshWhenSettled({
    interval: 5000,
    pending: building.length > 0,
    queryKey: ["sandbox-builds", workspaceId, query, building],
    settled: async (signal) => {
      const result = await listSandboxes({
        baseUrl: await getGatewayBaseURL(),
        headers: workspaceId ? { "X-AgentZ-Workspace-ID": workspaceId } : undefined,
        query,
        signal,
      })
      if (result.error) throw new Error(result.error.message)
      return !result.data.sandboxes.some(
        (sandbox) => building.includes(sandbox.name) && sandbox.environment.state === "building"
      )
    },
  })

  const sorting: SortingState = sort ? [{ id: sort.by, desc: sort.order === "desc" }] : []
  const { onSortingChange } = useServerSorting({
    fields: { name: "name", created_at: "created_at" } satisfies Record<
      string,
      ResourceSortByQuery
    >,
    pageTokenKey: "page_token",
    sorting,
    tokenStackKey: "token_stack",
  })

  const columns = React.useMemo(
    () => createSandboxColumns(basePath, deleteSandboxAction, showOrganization),
    [basePath, deleteSandboxAction, showOrganization]
  )
  const table = useTable({
    data: sandboxes,
    columns,
    features: adminTableFeatures,
    manualSorting: true,
    onSortingChange,
    state: { sorting },
  })

  return (
    <AdminDataGrid
      ariaLabel="Sandboxes"
      emptyState={
        <AdministrationState
          icon={Box}
          kind={canCreate ? "welcome" : "empty"}
          title="No sandboxes"
          description="Define the packages and network access available to agents."
        />
      }
      layout={layout}
      loading={!page}
      pagination={page ? <TokenTablePagination nextPageToken={page.nextPageToken} /> : undefined}
      rowHref={(sandbox) =>
        sandbox.can_modify
          ? (`${basePath}/update/${encodeURIComponent(sandbox.name)}` as Route)
          : undefined
      }
      rows={sandboxes}
      table={table}
    />
  )
}
