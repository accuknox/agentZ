"use client"

import { useMemo, type ReactNode } from "react"
import { type ColumnDef, useTable } from "@tanstack/react-table"
import { Eye, MoreHorizontal, Pencil, Trash2 } from "lucide-react"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
} from "@/components/admin-data-grid"
import { OpenCode } from "@/components/brand-logos/opencode"
import { AgentAvatar } from "@/components/interior/agent-presence"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { EmptyValue, RelativeDateTime } from "@/components/ui/table"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import type { APIKeyRow } from "@/data/api-key.queries"
import type { AgentAppearance } from "@/lib/gateway/client"

export type AgentAppearances = ReadonlyMap<string, AgentAppearance | undefined>

const layout = {
  name: { minWidth: 240, contentMaxWidth: 320 },
  targets: { minWidth: 192, contentMaxWidth: 280, hiddenBelow: "@lg" },
  created: { minWidth: 120, width: 120, hiddenBelow: "@5xl" },
  expires: { minWidth: 120, width: 120, hiddenBelow: "@3xl" },
  actions: { minWidth: 64, width: 64, align: "end" },
} satisfies Record<string, AdminColumnLayout>

export function APIKeyTable({
  keys,
  appearances,
  onOpen,
  onRevoke,
  emptyState,
}: {
  keys: APIKeyRow[]
  appearances: AgentAppearances
  onOpen: (key: APIKeyRow) => void
  onRevoke: (key: APIKeyRow) => void
  emptyState: ReactNode
}) {
  "use no memo"

  const columns = useMemo<ColumnDef<AdminTableFeatures, APIKeyRow>[]>(
    () => [
      {
        id: "name",
        header: "Key",
        cell: ({ row: { original: key } }) => (
          <div className="flex min-w-0 items-center gap-3">
            <APIKeyMark />
            <div className="flex min-w-0 flex-col gap-0.5">
              <span className="truncate font-medium">{key.name}</span>
              <code className="truncate text-xs text-muted-foreground">{key.start}…</code>
            </div>
          </div>
        ),
      },
      {
        id: "targets",
        header: "Agents",
        cell: ({ row }) => (
          <APIKeyTargets targets={row.original.targets} appearances={appearances} />
        ),
      },
      {
        id: "created",
        header: "Created",
        cell: ({ row }) => <RelativeDateTime value={row.original.createdAt} />,
      },
      {
        id: "expires",
        header: "Expires",
        cell: ({ row }) =>
          row.original.expiresAt ? (
            <RelativeDateTime value={row.original.expiresAt} />
          ) : (
            <span className="text-muted-foreground">Never</span>
          ),
      },
      {
        id: "actions",
        header: () => <span className="sr-only">Actions</span>,
        cell: ({ row: { original: key } }) => (
          <div
            onClick={(event) => event.stopPropagation()}
            onKeyDown={(event) => event.stopPropagation()}
          >
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button variant="ghost" size="icon" aria-label={`Actions for ${key.name}`}>
                  <MoreHorizontal aria-hidden className="text-muted-foreground" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                <DropdownMenuGroup>
                  <DropdownMenuItem onSelect={() => onOpen(key)}>
                    {key.owned ? <Pencil aria-hidden /> : <Eye aria-hidden />}
                    {key.owned ? "Edit access" : "View access"}
                  </DropdownMenuItem>
                  <DropdownMenuItem variant="destructive" onSelect={() => onRevoke(key)}>
                    <Trash2 aria-hidden />
                    Revoke
                  </DropdownMenuItem>
                </DropdownMenuGroup>
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        ),
      },
    ],
    [appearances, onOpen, onRevoke]
  )
  const table = useTable({
    data: keys,
    columns,
    getRowId: (key) => key.id,
    features: adminTableFeatures,
  })

  return (
    <AdminDataGrid
      ariaLabel="API keys"
      className="-mx-4 md:-mx-6"
      rows={keys}
      table={table}
      layout={layout}
      onRowActivate={onOpen}
      rowAriaLabel={(key) => `Open ${key.name}`}
      emptyState={emptyState}
    />
  )
}

const skeletonColumns: ColumnDef<AdminTableFeatures, APIKeyRow>[] = [
  { id: "name", header: "Key" },
  { id: "targets", header: "Agents" },
  { id: "created", header: "Created" },
  { id: "expires", header: "Expires" },
  { id: "actions" },
]

export function APIKeyTableSkeleton() {
  "use no memo"

  const table = useTable({ data: [], columns: skeletonColumns, features: adminTableFeatures })
  return (
    <AdminDataGrid
      ariaLabel="API keys"
      className="-mx-4 md:-mx-6"
      emptyState={null}
      layout={layout}
      loading
      loadingRows={3}
      rows={[]}
      table={table}
    />
  )
}

export function APIKeyMark() {
  return (
    <span className="flex size-8 shrink-0 items-center justify-center rounded-lg border bg-background">
      <OpenCode aria-hidden className="size-4" />
    </span>
  )
}

export function targetLabel({ agentName, workflowName }: APIKeyRow["targets"][number]) {
  return workflowName ? `${agentName} / ${workflowName}` : agentName
}

function APIKeyTargets({
  targets,
  appearances,
}: {
  targets: APIKeyRow["targets"]
  appearances: AgentAppearances
}) {
  const [first] = targets
  if (!first) return <EmptyValue />
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span tabIndex={0} className="flex min-w-0 items-center gap-2">
          <AgentAvatar appearance={appearances.get(first.agentName)} />
          <span className="truncate text-muted-foreground">{targetLabel(first)}</span>
          {targets.length > 1 ? <Badge variant="secondary">+{targets.length - 1}</Badge> : null}
        </span>
      </TooltipTrigger>
      <TooltipContent className="max-w-96 break-all whitespace-pre-line">
        {targets.map(targetLabel).join("\n")}
      </TooltipContent>
    </Tooltip>
  )
}
