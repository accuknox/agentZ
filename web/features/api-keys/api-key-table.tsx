"use client"

import { useMemo, type ReactNode } from "react"
import { type ColumnDef, useTable } from "@tanstack/react-table"
import { Eye, MoreHorizontal, Pencil, Plug, Trash2, Webhook } from "lucide-react"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { OpenCode } from "@/components/brand-logos/opencode"
import { AgentAvatar } from "@/components/interior/agent-presence"
import { useIsPast } from "@/components/relative-date-time"
import { Status, statuses } from "@/components/status"
import { UserIdentity } from "@/components/ui/avatar"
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
import { cn } from "@/lib/utils"
import type { APIKeyRow } from "@/data/api-key.queries"
import { targetLabel, type AgentAppearances } from "./targets"

/** apiKeyKinds holds what the API key UI shows for each kind of key and the targets it reaches. */
export const apiKeyKinds = {
  opencode: {
    label: "OpenCode",
    icon: OpenCode,
    emptyIcon: Plug,
    heading: "Connections",
    description: null,
    createLabel: "Add connection",
    emptyTitle: "No connections",
    nameHeader: "Connection",
    target: "Agent",
    targets: "Agents",
  },
  webhook: {
    label: "Webhook",
    icon: Webhook,
    emptyIcon: Webhook,
    heading: "Webhook",
    createLabel: "Create API key",
    emptyTitle: "No API keys",
    nameHeader: "Key",
    description:
      "Start this workflow from another system with an HTTP POST. The JSON body becomes the run’s input.",
    target: "workflow",
    targets: "Workflows",
  },
}

export type APIKeyKind = keyof typeof apiKeyKinds

const layout = {
  name: { minWidth: 240, contentMaxWidth: 320, lines: 2 },
  owner: { minWidth: 160, contentMaxWidth: 224, hiddenBelow: "@4xl" },
  targets: { minWidth: 192, contentMaxWidth: 280, hiddenBelow: "@lg" },
  triggered: { minWidth: 152, width: 152, hiddenBelow: "@2xl", fold: true },
  created: { minWidth: 120, width: 120, hiddenBelow: "@5xl" },
  expires: { minWidth: 120, width: 120, hiddenBelow: "@3xl" },
  actions: { minWidth: 64, width: 64, align: "end" },
} satisfies Record<string, AdminColumnLayout>

export function APIKeyTable({
  kind,
  data,
  emptyState,
}: {
  kind: APIKeyKind
  data?: {
    keys: APIKeyRow[]
    appearances: AgentAppearances
    onOpen: (id: string) => void
    onRevoke: (id: string) => void
  }
  emptyState?: ReactNode
}) {
  "use no memo"

  const { keys = [], appearances, onOpen, onRevoke } = data ?? {}
  const columns = useMemo<ColumnDef<AdminTableFeatures, APIKeyRow>[]>(
    () => [
      {
        id: "name",
        header: apiKeyKinds[kind].nameHeader,
        cell: ({ row: { original: key } }) => (
          <div className="flex min-w-0 items-center gap-3">
            <APIKeyMark kind={kind} />
            <div className="flex min-w-0 flex-col gap-0.5">
              <span className="truncate font-medium">{key.name}</span>
              <code className="truncate text-xs text-muted-foreground">{key.start}…</code>
              {kind === "webhook" ? (
                <span
                  className={cn("text-xs text-muted-foreground", whileHidden(layout.triggered))}
                >
                  Last triggered · <LastTriggered value={key.lastTriggeredAt} />
                </span>
              ) : null}
            </div>
          </div>
        ),
      },
      {
        id: "owner",
        header: "Owner",
        cell: ({ row }) => <UserIdentity {...row.original.owner} />,
      },
      {
        id: "targets",
        header: apiKeyKinds[kind].targets,
        cell: ({ row }) =>
          appearances && <APIKeyTargets targets={row.original.targets} appearances={appearances} />,
      },
      {
        id: "triggered",
        header: "Last triggered",
        cell: ({ row }) => <LastTriggered value={row.original.lastTriggeredAt} />,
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
            <KeyExpiry value={row.original.expiresAt} />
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
                  <DropdownMenuItem onSelect={() => onOpen?.(key.id)}>
                    {key.owned ? <Pencil aria-hidden /> : <Eye aria-hidden />}
                    {key.owned ? "Edit access" : "View access"}
                  </DropdownMenuItem>
                  <DropdownMenuItem variant="destructive" onSelect={() => onRevoke?.(key.id)}>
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
    [kind, appearances, onOpen, onRevoke]
  )
  const table = useTable({
    data: keys,
    columns,
    getRowId: (key) => key.id,
    features: adminTableFeatures,
    state: {
      // Only a superadmin is shown keys they don't own.
      columnVisibility: { owner: keys.some((key) => !key.owned), triggered: kind === "webhook" },
    },
  })

  return (
    <AdminDataGrid
      ariaLabel={kind === "webhook" ? "API keys" : apiKeyKinds[kind].heading}
      className="-mx-4 md:-mx-6"
      rows={keys}
      table={table}
      layout={layout}
      loading={!data}
      loadingRows={3}
      onRowActivate={(key) => onOpen?.(key.id)}
      rowAriaLabel={(key) => `Open ${key.name}`}
      emptyState={emptyState}
    />
  )
}

export function APIKeyMark({ kind }: { kind: APIKeyKind }) {
  const Icon = apiKeyKinds[kind].icon
  return (
    <span className="flex size-8 shrink-0 items-center justify-center rounded-lg border bg-background">
      <Icon aria-hidden className="size-4" />
    </span>
  )
}

function KeyExpiry({ value }: { value: Date }) {
  const expired = useIsPast(value)
  return expired ? <Status {...statuses.apiKey.expired} /> : <RelativeDateTime value={value} />
}

function LastTriggered({ value }: { value: APIKeyRow["lastTriggeredAt"] }) {
  if (value) return <RelativeDateTime value={value} />
  return <span className="text-muted-foreground">{value === null ? "Never" : "Unavailable"}</span>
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
