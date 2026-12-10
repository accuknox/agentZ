"use client"

import * as React from "react"
import { useRouter } from "next/navigation"
import { type SortingState, useTable } from "@tanstack/react-table"
import type { ResourceSortByQuery, Sandbox, SortOrderQuery } from "@/lib/gateway/client"
import { createSandboxColumns } from "./sandbox-columns"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { TokenTablePagination } from "@/components/table-pagination"
import type { DeleteSandboxFormState } from "@/data/types"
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

/** Without a page, the grid holds its loading layout. */
export function SandboxTable({
  basePath,
  canCreate,
  deleteSandboxAction,
  page,
  showOrganization,
  sort,
}: {
  basePath: string
  canCreate: boolean
  deleteSandboxAction: (
    name: string,
    state: DeleteSandboxFormState,
    formData: FormData
  ) => Promise<DeleteSandboxFormState>
  page?: { sandboxes: Sandbox[]; hasNextPage: boolean; nextPageToken: string }
  showOrganization: boolean
  sort?: { by: ResourceSortByQuery; order: SortOrderQuery }
}) {
  "use no memo"

  const router = useRouter()
  const sandboxes = page?.sandboxes ?? []
  const building = sandboxes.some((sandbox) => sandbox.environment.state === "building")
  React.useEffect(() => {
    if (!building) return
    const interval = window.setInterval(() => router.refresh(), 5000)
    return () => window.clearInterval(interval)
  }, [building, router])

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
        <AdministrationState kind={canCreate ? "welcome" : "empty"} title="No sandboxes" />
      }
      layout={layout}
      loading={!page}
      pagination={
        page ? (
          <TokenTablePagination hasNextPage={page.hasNextPage} nextPageToken={page.nextPageToken} />
        ) : undefined
      }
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
