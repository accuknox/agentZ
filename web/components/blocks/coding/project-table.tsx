"use client"

import { useMemo, useState, type ReactNode } from "react"
import type { Route } from "next"
import { useTable, type ColumnDef, type SortingState } from "@tanstack/react-table"
import { Ellipsis, Pencil, Trash2 } from "lucide-react"
import { GitHubDark, GitHubLight } from "@ridemountainpig/svgl-react"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { RelativeDateTime } from "@/components/ui/table"
import { cn } from "@/lib/utils"
import type { ProjectActions } from "./projects"
import type { CodingProject } from "@/lib/gateway/client"

// Narrow tables fold the repository into the name cell.
const columnLayout = {
  name: { minWidth: 224, contentMaxWidth: 320 },
  repository: { minWidth: 200, contentMaxWidth: 320, hiddenBelow: "@lg", fold: true },
  default_branch: { minWidth: 160, contentMaxWidth: 240, hiddenBelow: "@2xl" },
  age: { minWidth: 104, width: 104, hiddenBelow: "@3xl" },
  actions: { align: "end", minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

const columns: ColumnDef<AdminTableFeatures, CodingProject>[] = [
  {
    accessorKey: "name",
    header: "Name",
    enableSorting: true,
    cell: ({ row }) => (
      <div className="flex min-w-0 items-center gap-2">
        <GitHubLight className="size-4 shrink-0 dark:hidden" aria-hidden="true" />
        <GitHubDark className="hidden size-4 shrink-0 dark:block" aria-hidden="true" />
        <span className="flex min-w-0 flex-col">
          <span className="truncate font-medium" title={row.original.name}>
            {row.original.name}
          </span>
          <span
            className={cn(
              "truncate text-xs text-muted-foreground",
              whileHidden(columnLayout.repository)
            )}
          >
            {row.original.repository}
          </span>
        </span>
      </div>
    ),
  },
  {
    accessorKey: "repository",
    header: "Repository",
    cell: ({ row }) => (
      <span
        className="block min-w-0 truncate text-muted-foreground"
        title={row.original.repository}
      >
        {row.original.repository}
      </span>
    ),
  },
  {
    accessorKey: "default_branch",
    header: "Default branch",
    cell: ({ row }) => (
      <span
        className="block min-w-0 truncate text-muted-foreground"
        title={row.original.default_branch}
      >
        {row.original.default_branch}
      </span>
    ),
  },
  {
    id: "age",
    accessorFn: (project) => new Date(project.created_at).getTime(),
    header: "Age",
    enableSorting: true,
    cell: ({ row }) => <RelativeDateTime value={row.original.created_at} />,
  },
]

export function ProjectTable({
  projects,
  rowHref,
  emptyState,
  onProjectAction,
  pending,
}: {
  projects: CodingProject[]
  rowHref: (project: CodingProject) => Route
  emptyState: ReactNode
  onProjectAction: ProjectActions["manage"]
  pending: boolean
}) {
  "use no memo"

  const [sorting, setSorting] = useState<SortingState>([{ id: "age", desc: true }])
  const tableColumns = useMemo<ColumnDef<AdminTableFeatures, CodingProject>[]>(
    () => [
      ...columns,
      {
        id: "actions",
        cell: ({ row }) => (
          <div
            className="flex justify-end"
            onClick={(event) => event.stopPropagation()}
            onKeyDown={(event) => event.stopPropagation()}
          >
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  variant="ghost"
                  size="icon"
                  className="size-8"
                  aria-label={`Project options for ${row.original.name}`}
                  disabled={pending}
                >
                  <Ellipsis />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuItem onSelect={() => onProjectAction(row.original, "rename")}>
                  <Pencil /> Rename project
                </DropdownMenuItem>
                <DropdownMenuSeparator />
                <DropdownMenuItem
                  variant="destructive"
                  onSelect={() => onProjectAction(row.original, "delete")}
                >
                  <Trash2 /> Delete project
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        ),
      },
    ],
    [onProjectAction, pending]
  )
  const table = useTable({
    data: projects,
    columns: tableColumns,
    getRowId: (project) => project.id,
    features: adminTableFeatures,
    onSortingChange: setSorting,
    state: { sorting },
  })

  return (
    <AdminDataGrid
      ariaLabel="Projects"
      rows={projects}
      table={table}
      layout={columnLayout}
      rowHref={rowHref}
      rowAriaLabel={(project) => `Open project ${project.name}`}
      emptyState={emptyState}
    />
  )
}

const skeletonColumns: ColumnDef<AdminTableFeatures, CodingProject>[] = [
  ...columns,
  { id: "actions" },
]

export function ProjectTableSkeleton() {
  "use no memo"

  const table = useTable({ data: [], columns: skeletonColumns, features: adminTableFeatures })
  return (
    <AdminDataGrid
      ariaLabel="Projects"
      emptyState={null}
      layout={columnLayout}
      loading
      loadingRows={6}
      rows={[]}
      table={table}
    />
  )
}
