"use client"

import { ShieldCheck } from "lucide-react"
import type { Route } from "next"
import { type ColumnDef, useTable } from "@tanstack/react-table"
import { useMemo } from "react"
import { Badge } from "@/components/ui/badge"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { AdministrationState } from "@/components/administration"
import { TokenTablePagination } from "@/components/table-pagination"
import type { OrganizationRoleSummary } from "@/data/roles"
import { RelativeDateTime } from "@/components/ui/table"
import { cn } from "@/lib/utils"
import { RoleTableActions } from "./role-table-actions"

const layout = {
  name: { minWidth: 160, contentMaxWidth: 320 },
  immutable: { minWidth: 80, width: 80, hiddenBelow: "@2xl" },
  users: { minWidth: 64, width: 64, align: "end", hiddenBelow: "@2xl", fold: true },
  teams: { minWidth: 64, width: 64, align: "end", hiddenBelow: "@2xl" },
  permissions: { minWidth: 112, width: 112, align: "end", hiddenBelow: "@3xl" },
  dependencyState: { minWidth: 128, width: 128 },
  updatedAt: { minWidth: 144, width: 144, hiddenBelow: "@4xl" },
  actions: { minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

/** Lists roles, or their loading rows until `page` arrives. Organization roles add a row menu. */
export function RoleTable({
  page,
  workspace = false,
}: {
  page?: { nextPageToken: string; orgSlug: string; roles: OrganizationRoleSummary[]; root: string }
  workspace?: boolean
}) {
  "use no memo"

  const orgSlug = page?.orgSlug
  const columns = useMemo<ColumnDef<AdminTableFeatures, OrganizationRoleSummary>[]>(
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
                whileHidden(layout.users)
              )}
            >
              {row.original.immutable ? "System" : "Custom"} ·{" "}
              {row.original.users === 1 ? "1 user" : `${row.original.users} users`} ·{" "}
              {row.original.teams === 1 ? "1 team" : `${row.original.teams} teams`}
            </span>
          </>
        ),
      },
      {
        accessorKey: "immutable",
        header: "Type",
        cell: ({ row }) => (
          <Badge variant="plain">{row.original.immutable ? "System" : "Custom"}</Badge>
        ),
      },
      { accessorKey: "users", header: "Users" },
      { accessorKey: "teams", header: "Teams" },
      {
        id: "permissions",
        header: "Permissions",
        cell: ({ row }) =>
          row.original.systemRole === "superadmin" || row.original.systemRole === "workspace_admin"
            ? "All"
            : row.original.permissionCount,
      },
      {
        accessorKey: "dependencyState",
        header: "Dependencies",
        cell: ({ row }) => (
          <Badge
            variant={row.original.dependencyState === "Needs repair" ? "warningPlain" : "plain"}
          >
            {row.original.dependencyState}
          </Badge>
        ),
      },
      {
        accessorKey: "updatedAt",
        header: "Updated",
        cell: ({ row }) => <RelativeDateTime value={row.original.updatedAt} />,
      },
      ...(workspace
        ? []
        : [
            {
              id: "actions",
              header: () => <span className="sr-only">Actions</span>,
              cell: ({ row }) =>
                orgSlug && (
                  <RoleTableActions
                    immutable={row.original.immutable}
                    name={row.original.name}
                    orgSlug={orgSlug}
                    roleId={row.original.id}
                  />
                ),
            } satisfies ColumnDef<AdminTableFeatures, OrganizationRoleSummary>,
          ]),
    ],
    [orgSlug, workspace]
  )
  const roles = page?.roles ?? []
  const table = useTable({ columns, data: roles, features: adminTableFeatures })

  return (
    <AdminDataGrid
      ariaLabel={workspace ? "Workspace roles" : "Organization roles"}
      emptyState={
        <AdministrationState
          icon={ShieldCheck}
          kind="welcome"
          title="No roles"
          description="Define scoped permissions for members and teams."
        />
      }
      layout={layout}
      loading={!page}
      loadingRows={5}
      pagination={page ? <TokenTablePagination nextPageToken={page.nextPageToken} /> : undefined}
      rowHref={page ? (role) => `${page.root}/${role.id}/permissions` as Route : undefined}
      rows={roles}
      table={table}
    />
  )
}
