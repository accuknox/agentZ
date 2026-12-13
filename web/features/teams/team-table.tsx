"use client"

import { UsersRound } from "lucide-react"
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
import { TokenTablePagination } from "@/components/table-pagination"
import type { TeamSummary } from "@/data/teams"
import { RelativeDateTime } from "@/components/ui/table"
import { cn } from "@/lib/utils"
import { TeamTableActions } from "./team-table-actions"

// Narrow tables fold the counts under the name. The row menu stays visible.
const layout = {
  name: { minWidth: 160, contentMaxWidth: 320 },
  memberCount: { minWidth: 112, width: 112, align: "end", hiddenBelow: "@2xl", fold: true },
  roleCount: { minWidth: 96, width: 96, align: "end", hiddenBelow: "@2xl" },
  accessibleWorkspaceCount: { minWidth: 128, width: 128, align: "end", hiddenBelow: "@2xl" },
  updatedAt: { minWidth: 128, width: 128, hiddenBelow: "@3xl" },
  actions: { minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

/** Lists teams, or their loading rows until `page` arrives. */
export function TeamTable({
  page,
}: {
  page?: { nextPageToken: string; orgSlug: string; teams: TeamSummary[] }
}) {
  "use no memo"

  const orgSlug = page?.orgSlug
  const columns = useMemo<ColumnDef<AdminTableFeatures, TeamSummary>[]>(
    () => [
      {
        accessorKey: "name",
        header: "Name",
        cell: ({ row }) => (
          <>
            <span className="block truncate font-medium" title={row.original.name}>
              {row.original.name}
            </span>
            <span
              className={cn(
                "block truncate text-xs text-muted-foreground",
                whileHidden(layout.memberCount)
              )}
            >
              {row.original.memberCount === 1 ? "1 member" : `${row.original.memberCount} members`}{" "}
              · {row.original.roleCount === 1 ? "1 role" : `${row.original.roleCount} roles`}
            </span>
          </>
        ),
      },
      { accessorKey: "memberCount", header: "Members" },
      { accessorKey: "roleCount", header: "Roles" },
      { accessorKey: "accessibleWorkspaceCount", header: "Workspaces" },
      {
        accessorKey: "updatedAt",
        header: "Updated",
        cell: ({ row }) => <RelativeDateTime value={row.original.updatedAt} />,
      },
      {
        id: "actions",
        header: () => <span className="sr-only">Actions</span>,
        cell: ({ row }) =>
          orgSlug && (
            <TeamTableActions name={row.original.name} orgSlug={orgSlug} teamId={row.original.id} />
          ),
      },
    ],
    [orgSlug]
  )
  const teams = page?.teams ?? []
  const table = useTable({ columns, data: teams, features: adminTableFeatures })

  return (
    <AdminDataGrid
      ariaLabel="Teams"
      emptyState={
        <AdministrationState
          icon={UsersRound}
          kind="welcome"
          title="No teams"
          description="Group members to assign roles and share agents."
        />
      }
      layout={layout}
      loading={!page}
      loadingRows={5}
      pagination={page ? <TokenTablePagination nextPageToken={page.nextPageToken} /> : undefined}
      rowHref={(team) => `/orgs/${orgSlug}/teams/${team.id}` as Route}
      rows={teams}
      table={table}
    />
  )
}
