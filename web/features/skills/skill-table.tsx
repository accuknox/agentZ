"use client"

import * as React from "react"
import { type ColumnDef, type SortingState, useTable } from "@tanstack/react-table"
import { Download, MoreHorizontal, Pencil, Trash2, CircleAlert } from "lucide-react"
import { useServerSorting, useTokenPagination } from "@/lib/use-token-pagination"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
} from "@/components/admin-data-grid"
import { TablePagination } from "@/components/table-pagination"
import { Button } from "@/components/ui/button"
import { UserAvatar } from "@/components/ui/avatar"
import { Badge } from "@/components/ui/badge"
import { Checkbox } from "@/components/ui/checkbox"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Spinner } from "@/components/ui/spinner"
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip"
import { EmptyValue, RelativeDateTime } from "@/components/ui/table"
import { formatByteSize } from "@/lib/format"
import type { ImmutableSkill, Skill } from "./skills-client"
import type {
  MutableSkillSortByQuery,
  SkillSummarySortByQuery,
  SortOrderQuery,
} from "@/lib/gateway/client"
import { Alert, AlertDescription } from "@/components/ui/alert"

const layout = {
  select: { minWidth: 48, width: 48 },
  name: { minWidth: 224, contentMaxWidth: 384 },
  version: { minWidth: 96, width: 96, hiddenBelow: "@xl" },
  file_count: { minWidth: 96, width: 96, hiddenBelow: "@2xl" },
  size_bytes: { minWidth: 112, width: 112, hiddenBelow: "@4xl" },
  agents: { minWidth: 208, contentMaxWidth: 288, hiddenBelow: "@5xl" },
  created_by: { minWidth: 112, width: 112, hiddenBelow: "@7xl" },
  last_modified_by: { minWidth: 112, width: 112, hiddenBelow: "@7xl" },
  modified_at: { minWidth: 144, width: 176, hiddenBelow: "@lg" },
  actions: { minWidth: 64, width: 64 },
} satisfies Record<string, AdminColumnLayout>

export function SkillTable({
  data,
  disabled,
  waiting,
  error,
  exporting,
  hasNextPage,
  showAgents,
  showImmutable,
  showOrganization,
  loading,
  nextPageToken,
  selected,
  setSelected,
  sortBy,
  sortOrder,
  onDelete,
  onEdit,
  onExport,
}: {
  data: Skill[]
  disabled: boolean
  waiting?: React.ReactNode
  error: { message: string } | null
  exporting: boolean
  hasNextPage: boolean
  showAgents: boolean
  showImmutable: boolean
  showOrganization: boolean
  loading: boolean
  nextPageToken: string
  selected: Set<string>
  setSelected: React.Dispatch<React.SetStateAction<Set<string>>>
  sortBy: MutableSkillSortByQuery | SkillSummarySortByQuery
  sortOrder: SortOrderQuery
  onDelete: (key: string) => void
  onEdit: (skill: ImmutableSkill) => void
  onExport: (key: string) => void
}) {
  "use no memo"

  const { canGoPrevious, goNext, goPrevious, pending } = useTokenPagination({
    pageTokenKey: "page_token",
    tokenStackKey: "token_stack",
  })
  const sorting: SortingState = [{ id: sortBy, desc: sortOrder === "desc" }]
  const { onSortingChange } = useServerSorting({
    fields: {
      name: "name",
      version: "version",
      file_count: "file_count",
      size_bytes: "size_bytes",
      modified_at: "modified_at",
    } satisfies Record<string, MutableSkillSortByQuery | SkillSummarySortByQuery>,
    pageTokenKey: "page_token",
    sorting,
    tokenStackKey: "token_stack",
  })
  const columns = React.useMemo(
    () =>
      createSkillColumns({
        disabled,
        exporting,
        selected,
        showAgents,
        showImmutable,
        showOrganization,
        setSelected,
        onDelete,
        onEdit,
        onExport,
      }),
    [
      disabled,
      exporting,
      onEdit,
      onExport,
      selected,
      setSelected,
      onDelete,
      showAgents,
      showImmutable,
      showOrganization,
    ]
  )

  const rows = disabled || loading || error ? [] : data
  const rowSelection = React.useMemo(
    () => Object.fromEntries<true>(Array.from(selected, (key) => [key, true])),
    [selected]
  )
  const table = useTable({
    data: rows,
    columns,
    features: adminTableFeatures,
    getRowId: (row) => row.key,
    manualSorting: true,
    onSortingChange,
    state: { rowSelection, sorting },
  })

  function clearSelectionAndGoPrevious() {
    setSelected(new Set())
    goPrevious()
  }

  function clearSelectionAndGoNext() {
    setSelected(new Set())
    goNext(nextPageToken)
  }

  const emptyState = disabled ? (
    <div
      role="status"
      className="flex justify-center py-8 text-center text-sm text-muted-foreground"
    >
      {waiting}
    </div>
  ) : error ? (
    <Alert variant="destructive" className="py-8">
      <CircleAlert aria-hidden="true" />
      <AlertDescription>{error.message}</AlertDescription>
    </Alert>
  ) : (
    <p className="py-8 text-center text-muted-foreground">No skills found.</p>
  )

  return (
    <AdminDataGrid
      ariaLabel="Skills"
      emptyState={emptyState}
      layout={layout}
      loading={loading}
      pagination={
        <TablePagination
          canGoNext={!disabled && hasNextPage}
          canGoPrevious={!disabled && canGoPrevious}
          goNext={clearSelectionAndGoNext}
          goPrevious={clearSelectionAndGoPrevious}
          pending={pending}
        />
      }
      rows={rows}
      table={table}
    />
  )
}

function createSkillColumns({
  disabled,
  exporting,
  selected,
  showAgents,
  showImmutable,
  showOrganization,
  setSelected,
  onDelete,
  onEdit,
  onExport,
}: {
  disabled: boolean
  exporting: boolean
  selected: Set<string>
  showAgents: boolean
  showImmutable: boolean
  showOrganization: boolean
  setSelected: React.Dispatch<React.SetStateAction<Set<string>>>
  onDelete: (key: string) => void
  onEdit: (skill: ImmutableSkill) => void
  onExport: (key: string) => void
}): ColumnDef<AdminTableFeatures, Skill>[] {
  const columns: ColumnDef<AdminTableFeatures, Skill>[] = [
    {
      id: "select",
      header: ({ table }) => {
        const rows = table.getRowModel().rows
        const allSelected = rows.length > 0 && rows.every((row) => selected.has(row.original.key))
        return (
          <Checkbox
            disabled={disabled}
            checked={allSelected}
            aria-label="Select all skills"
            onCheckedChange={(checked) => {
              setSelected((current) => {
                const next = new Set(current)
                for (const row of rows) {
                  if (checked === true) {
                    next.add(row.original.key)
                  } else {
                    next.delete(row.original.key)
                  }
                }
                return next
              })
            }}
          />
        )
      },
      cell: ({ row }) => (
        <Checkbox
          checked={selected.has(row.original.key)}
          aria-label={`Select ${row.original.name}`}
          onCheckedChange={(checked) => {
            setSelected((current) => {
              const next = new Set(current)
              if (checked === true) {
                next.add(row.original.key)
              } else {
                next.delete(row.original.key)
              }
              return next
            })
          }}
        />
      ),
    },
    {
      accessorKey: "name",
      enableSorting: true,
      header: "Name",
      cell: ({ row }) => (
        <div className="flex min-w-0 items-center gap-2">
          <span className="min-w-0 truncate font-medium" title={row.original.name}>
            {row.original.name}
          </span>
          {showOrganization &&
          row.original.type === "immutable" &&
          row.original.scope === "Organisation" ? (
            <Badge variant="secondary">Organization</Badge>
          ) : null}
        </div>
      ),
    },
  ]

  if (showImmutable) {
    columns.push(
      {
        accessorKey: "version",
        enableSorting: true,
        header: "Version",
        cell: ({ row }) => {
          const skill = row.original
          return skill.type === "immutable" ? (
            <span className="whitespace-nowrap text-muted-foreground">v{skill.version}</span>
          ) : null
        },
      },
      {
        id: "created_by",
        header: "Created by",
        cell: ({ row }) =>
          row.original.type === "immutable" ? <UserAvatar {...row.original.created_by} /> : null,
      },
      {
        id: "last_modified_by",
        header: "Modified by",
        cell: ({ row }) =>
          row.original.type === "immutable" ? (
            <UserAvatar {...row.original.last_modified_by} />
          ) : null,
      }
    )
  }

  columns.push(
    {
      accessorKey: "file_count",
      enableSorting: true,
      header: "Files",
      cell: ({ row }) => (
        <span className="whitespace-nowrap text-muted-foreground">{row.original.file_count}</span>
      ),
    },
    {
      accessorKey: "size_bytes",
      enableSorting: true,
      header: "Size",
      cell: ({ row }) => (
        <span className="whitespace-nowrap text-muted-foreground">
          {formatByteSize(row.original.size_bytes)}
        </span>
      ),
    }
  )

  if (showAgents) {
    columns.push({
      id: "agents",
      header: "Agents",
      cell: ({ row }) => (
        <AgentsSummary agents={row.original.type === "immutable" ? row.original.agents : []} />
      ),
    })
  }

  columns.push(
    {
      accessorKey: "modified_at",
      enableSorting: true,
      header: "Modified at",
      cell: ({ row }) => (
        <span className="whitespace-nowrap text-muted-foreground">
          {row.original.modified_at ? (
            <RelativeDateTime value={row.original.modified_at} />
          ) : (
            <EmptyValue />
          )}
        </span>
      ),
    },
    {
      id: "actions",
      cell: ({ row }) => (
        <SkillRowActions
          exporting={exporting}
          skill={row.original}
          onDelete={onDelete}
          onEdit={onEdit}
          onExport={onExport}
        />
      ),
    }
  )

  return columns
}

function AgentsSummary({ agents }: { agents: ImmutableSkill["agents"] }) {
  if (agents.length === 0) {
    return <span className="text-muted-foreground">-</span>
  }
  const sorted = agents.toSorted()
  const summary =
    sorted.length <= 2
      ? sorted.join(", ")
      : `${sorted.slice(0, 2).join(", ")}, +${sorted.length - 2}`

  return (
    <TooltipProvider>
      <Tooltip>
        <TooltipTrigger asChild>
          <code className="cursor-default">{summary}</code>
        </TooltipTrigger>
        <TooltipContent sideOffset={6}>{sorted.join(", ")}</TooltipContent>
      </Tooltip>
    </TooltipProvider>
  )
}

function SkillRowActions({
  exporting,
  skill,
  onDelete,
  onEdit,
  onExport,
}: {
  exporting: boolean
  skill: Skill
  onDelete: (key: string) => void
  onEdit: (skill: ImmutableSkill) => void
  onExport: (key: string) => void
}) {
  return (
    <div className="flex justify-end">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="icon" className="size-8">
            <span className="sr-only">Open skill menu</span>
            <MoreHorizontal />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuGroup>
            {skill.type === "immutable" && skill.can_modify ? (
              <DropdownMenuItem onSelect={() => onEdit(skill)}>
                <Pencil />
                Edit
              </DropdownMenuItem>
            ) : null}
            <DropdownMenuItem
              aria-busy={exporting}
              disabled={exporting}
              onSelect={() => onExport(skill.key)}
            >
              {exporting ? <Spinner /> : <Download />}
              {exporting ? "Exporting..." : "Export"}
            </DropdownMenuItem>
            {skill.type === "mutable" || skill.can_delete ? (
              <DropdownMenuItem variant="destructive" onSelect={() => onDelete(skill.key)}>
                <Trash2 />
                Delete
              </DropdownMenuItem>
            ) : null}
          </DropdownMenuGroup>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  )
}
