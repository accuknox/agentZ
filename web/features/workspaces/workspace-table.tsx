"use client"

import { workspacePlacement } from "@/features/workspaces/placement"
import { Building2 } from "lucide-react"
import type { Route } from "next"
import { type ColumnDef, useTable } from "@tanstack/react-table"
import { useMemo } from "react"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { Status, statuses } from "@/components/status"
import { TokenTablePagination } from "@/components/table-pagination"
import type { Workspace } from "@/lib/gateway/client"
import { RelativeDateTime } from "@/components/ui/table"
import { cn } from "@/lib/utils"
import { WorkspaceTableActions } from "./workspace-table-actions"

// Narrow tables fold the administrator count under the name. Status and actions stay visible.
const layout = {
  name: { minWidth: 160, contentMaxWidth: 320, lines: 2 },
  state: { minWidth: 144, width: 144 },
  workspace_admin_count: {
    minWidth: 144,
    width: 144,
    align: "end",
    hiddenBelow: "@xl",
    fold: true,
  },
  updated_at: { minWidth: 128, width: 128, hiddenBelow: "@2xl" },
  actions: { minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

/** Lists workspaces, or their loading rows until `page` arrives. */
export function WorkspaceTable({
  page,
}: {
  page?: { canCreate: boolean; nextPageToken: string; orgSlug: string; workspaces: Workspace[] }
}) {
  "use no memo"

  const orgSlug = page?.orgSlug
  const columns = useMemo<ColumnDef<AdminTableFeatures, Workspace>[]>(
    () => [
      {
        accessorKey: "name",
        header: "Name",
        cell: ({ row }) => (
          <>
            <span className="block truncate font-medium">{row.original.name}</span>
            <span className="block truncate text-xs text-muted-foreground">
              {workspacePlacement(row.original)}
            </span>
            <span
              className={cn(
                "block text-xs text-muted-foreground",
                whileHidden(layout.workspace_admin_count)
              )}
            >
              {row.original.workspace_admin_count === 1
                ? "1 administrator"
                : `${row.original.workspace_admin_count} administrators`}
            </span>
          </>
        ),
      },
      {
        accessorKey: "state",
        header: "Status",
        cell: ({ row }) => <Status {...statuses.workspace[row.original.state]} />,
      },
      {
        accessorKey: "workspace_admin_count",
        header: "Administrators",
        cell: ({ row }) => row.original.workspace_admin_count,
      },
      {
        accessorKey: "updated_at",
        header: "Updated",
        cell: ({ row }) => <RelativeDateTime value={row.original.updated_at} />,
      },
      {
        id: "actions",
        header: () => <span className="sr-only">Actions</span>,
        cell: ({ row }) =>
          orgSlug && (
            <WorkspaceTableActions
              name={row.original.name}
              orgSlug={orgSlug}
              workspaceId={row.original.id}
              workspaceSlug={row.original.slug}
            />
          ),
      },
    ],
    [orgSlug]
  )
  const workspaces = page?.workspaces ?? []
  const table = useTable({ columns, data: workspaces, features: adminTableFeatures })

  return (
    <AdminDataGrid
      ariaLabel="Workspaces"
      emptyState={
        <AdministrationState
          icon={Building2}
          kind={page?.canCreate ? "welcome" : "empty"}
          title="No workspaces"
          description="Organize agents and resources by team or project."
        />
      }
      layout={layout}
      loading={!page}
      loadingRows={5}
      pagination={page ? <TokenTablePagination nextPageToken={page.nextPageToken} /> : undefined}
      rowHref={(workspace) => `/orgs/${orgSlug}/workspaces/manage/${workspace.slug}` as Route}
      rows={workspaces}
      table={table}
    />
  )
}
