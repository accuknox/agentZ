import { browserCall } from "@/lib/gateway/call"
import {
  getMcpConnection,
  listMcpConnections,
  type McpConnectionSummary,
  type ResourceSortByQuery,
} from "@/lib/gateway/client"
import { useSearchParams } from "next/navigation"
import { type ColumnDef, type SortingState, useTable } from "@tanstack/react-table"
import { zodResolver } from "@hookform/resolvers/zod"
import { ChevronDown } from "lucide-react"
import * as React from "react"
import { useForm, useWatch } from "react-hook-form"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
} from "@/components/admin-data-grid"
import { Badge } from "@/components/ui/badge"
import { Switch } from "@/components/ui/switch"
import { RelativeDateTime } from "@/components/ui/table"
import * as z from "zod"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { renderMcpServerIcon } from "@/features/mcps/catalog"
import { useServerSorting } from "@/lib/use-token-pagination"
import {
  mcpStepSchema,
  type SelectedMcpConnectionRef,
  type SelectedMcpTool,
  type McpStepValues,
  formIdByStep,
  StepNavigation,
} from "./wizard-form"
import { useCursorPage, SelectionPagination } from "./selection"
import { McpToolsPanel } from "./mcp-tools-panel"

type McpStepProps = {
  initialMcpConnectionRefs: SelectedMcpConnectionRef[]
  initialNextPageToken: string
  mcpConnections: McpConnectionSummary[]
  workspaceId?: string
  onNext: (mcpConnectionRefs: SelectedMcpConnectionRef[]) => void
}

const mcpLayout: Record<string, AdminColumnLayout> = {
  name: { minWidth: 160, contentMaxWidth: 256 },
  auth_mode: { minWidth: 128, width: 128 },
  endpoint: { minWidth: 224, contentMaxWidth: 320 },
  age: { minWidth: 112, width: 112 },
  attach: { minWidth: 56, width: 56 },
}

function createMcpSelectionColumns({
  expandedReferences,
  selectedReferences,
  onExpandedChange,
  onSelectedChange,
}: {
  expandedReferences: ReadonlySet<string>
  selectedReferences: ReadonlySet<string>
  onExpandedChange: (reference: string) => void
  onSelectedChange: (connection: McpConnectionSummary, checked: boolean) => void
}): ColumnDef<AdminTableFeatures, McpConnectionSummary>[] {
  return [
    {
      accessorKey: "name",
      enableSorting: true,
      header: "Name",
      cell: ({ row }) => {
        const connection = row.original
        const reference = JSON.stringify([connection.scope, connection.name])

        return (
          <button
            type="button"
            className="flex w-full items-center gap-2 text-left"
            onClick={() => onExpandedChange(reference)}
          >
            <ChevronDown
              className={`size-4 shrink-0 transition-transform ${expandedReferences.has(reference) ? "rotate-180" : ""}`}
            />
            <div className="flex min-w-0 items-center gap-2">
              {renderMcpServerIcon(connection.endpoint_url, {
                "aria-hidden": true,
                className: "size-4 shrink-0",
              })}
              <span className="min-w-0 truncate font-medium">{connection.name}</span>
              <Badge variant="outline">{connection.scope}</Badge>
            </div>
          </button>
        )
      },
    },
    {
      id: "auth_mode",
      header: () => <span className="text-foreground">Auth type</span>,
      accessorFn: (row) => row.auth_mode.toLowerCase(),
      cell: ({ row }) => <span className="capitalize">{row.original.auth_mode.toLowerCase()}</span>,
    },
    {
      id: "endpoint",
      header: () => <span className="text-foreground">Endpoint</span>,
      accessorFn: (row) => row.endpoint_url,
      cell: ({ row }) => (
        <span
          className="block min-w-0 truncate text-muted-foreground"
          title={row.original.endpoint_url}
        >
          {row.original.endpoint_url}
        </span>
      ),
    },
    {
      id: "age",
      accessorKey: "created_at",
      enableSorting: true,
      header: "Age",
      cell: ({ row }) => <RelativeDateTime value={row.original.created_at} />,
    },
    {
      id: "attach",
      header: "",
      accessorFn: (row) => selectedReferences.has(JSON.stringify([row.scope, row.name])),
      cell: ({ row }) => {
        const connection = row.original
        const selected = selectedReferences.has(JSON.stringify([connection.scope, connection.name]))
        const disabled = !connection.tool_catalog_ready && !selected

        return (
          <div className="flex justify-end">
            <Switch
              checked={selected}
              aria-label={`Attach ${connection.name}`}
              disabled={disabled}
              onCheckedChange={(checked) => onSelectedChange(connection, checked)}
            />
          </div>
        )
      },
    },
  ]
}

export function McpStep({
  initialMcpConnectionRefs,
  initialNextPageToken,
  mcpConnections,
  workspaceId,
  onNext,
}: McpStepProps) {
  const searchParams = useSearchParams()
  const requestedSortBy = z.enum(["name", "created_at"]).safeParse(searchParams.get("mcp_sort_by"))
  const requestedSortOrder = z.enum(["asc", "desc"]).safeParse(searchParams.get("mcp_sort_order"))
  const sortBy: ResourceSortByQuery = requestedSortBy.success ? requestedSortBy.data : "created_at"
  const sortOrder = requestedSortOrder.success ? requestedSortOrder.data : "desc"
  const sorting: SortingState = [
    { id: sortBy === "created_at" ? "age" : "name", desc: sortOrder === "desc" },
  ]
  const { onSortingChange } = useServerSorting({
    fields: { age: "created_at", name: "name" } satisfies Record<string, ResourceSortByQuery>,
    sortByKey: "mcp_sort_by",
    sortOrderKey: "mcp_sort_order",
    sorting,
  })
  const form = useForm<McpStepValues>({
    resolver: zodResolver(mcpStepSchema),
    defaultValues: {
      mcpConnectionRefs: initialMcpConnectionRefs,
    },
  })
  const selected = useWatch({
    control: form.control,
    name: "mcpConnectionRefs",
    defaultValue: initialMcpConnectionRefs,
  })
  const selectedByReference = React.useMemo(
    () => new Map(selected.map((ref) => [JSON.stringify([ref.scope, ref.name]), ref])),
    [selected]
  )
  const selectedReferences = React.useMemo(
    () => new Set(selectedByReference.keys()),
    [selectedByReference]
  )
  const [expandedReferences, setExpandedReferences] = React.useState<string[]>([])
  const expandedReferenceSet = React.useMemo(
    () => new Set(expandedReferences),
    [expandedReferences]
  )
  const toggleExpandedReference = React.useCallback((reference: string) => {
    setExpandedReferences((current) =>
      current.includes(reference)
        ? current.filter((value) => value !== reference)
        : [...current, reference]
    )
  }, [])

  const setSelected = React.useCallback(
    async (connection: McpConnectionSummary, checked: boolean) => {
      const current = form.getValues("mcpConnectionRefs") ?? []
      const next = new Map(
        current.map((ref) => [JSON.stringify([ref.scope, ref.name]), ref] as const)
      )
      const reference = JSON.stringify([connection.scope, connection.name])

      if (!checked) {
        next.delete(reference)
      } else {
        const existing = next.get(reference)
        if (existing) {
          next.set(reference, {
            scope: existing.scope,
            name: existing.name,
            tools: existing.tools.toSorted((a, b) => a.name.localeCompare(b.name)),
          })
        } else {
          const result = await getMcpConnection({
            baseUrl: await getGatewayBaseURL(),
            headers: workspaceId ? { "X-AgentZ-Workspace-ID": workspaceId } : undefined,
            path: { name: connection.name },
            query: { scope: connection.scope },
          })
          if (result.error || !result.data.tool_catalog_ready) {
            return
          }
          next.set(reference, {
            scope: connection.scope,
            name: connection.name,
            tools: result.data.tools
              .map((tool) => ({
                name: tool.name,
                requireConsent: false,
              }))
              .toSorted((a, b) => a.name.localeCompare(b.name)),
          })
        }
      }

      const nextRefs = [...next.values()].toSorted(
        (a, b) => a.name.localeCompare(b.name) || a.scope.localeCompare(b.scope)
      )

      form.setValue("mcpConnectionRefs", nextRefs, {
        shouldDirty: true,
        shouldValidate: true,
      })
    },
    [form, workspaceId]
  )
  const setEnabledTools = React.useCallback(
    (scope: McpConnectionSummary["scope"], name: string, tools: SelectedMcpTool[]) => {
      const current = form.getValues("mcpConnectionRefs") ?? []
      const next = current
        .map((ref) => {
          if (ref.scope !== scope || ref.name !== name) {
            return ref
          }
          return {
            scope,
            name,
            tools,
          }
        })
        .filter((ref) => ref.tools.length > 0)

      form.setValue("mcpConnectionRefs", next, {
        shouldDirty: true,
        shouldValidate: true,
      })
    },
    [form]
  )

  const sort = `${sortBy}:${sortOrder}`
  const page = useCursorPage(
    "mcps",
    workspaceId,
    sort,
    sort === "created_at:desc"
      ? { rows: mcpConnections, nextPageToken: initialNextPageToken }
      : undefined,
    async (signal, page_token) => {
      const { data, error } = await listMcpConnections({
        ...browserCall(workspaceId, signal),
        query: { limit: 50, page_token, sort_by: sortBy, sort_order: sortOrder },
      })
      if (error) throw new globalThis.Error(error.message)
      return { rows: data.mcp_connections, nextPageToken: data.next_page_token }
    }
  )
  const columns = React.useMemo(
    () =>
      createMcpSelectionColumns({
        expandedReferences: expandedReferenceSet,
        selectedReferences,
        onExpandedChange: toggleExpandedReference,
        onSelectedChange: (connection, checked) => {
          void setSelected(connection, checked)
        },
      }),
    [expandedReferenceSet, selectedReferences, setSelected, toggleExpandedReference]
  )

  const table = useTable({
    data: page.rows,
    columns,
    features: adminTableFeatures,
    manualSorting: true,
    onSortingChange,
    state: { sorting },
  })

  return (
    <form
      id={formIdByStep.mcps}
      onSubmit={form.handleSubmit((data) =>
        onNext(data.mcpConnectionRefs.toSorted((a, b) => a.name.localeCompare(b.name)))
      )}
      className="flex min-h-full w-full min-w-0 flex-col gap-5"
      noValidate
    >
      <div className="-mx-4 w-[calc(100%+2rem)] min-w-0 space-y-4 sm:-mx-6 sm:w-[calc(100%+3rem)]">
        <AdminDataGrid
          ariaLabel="MCP connections"
          emptyState={
            <p className="py-8 text-center text-muted-foreground">No MCP connections found.</p>
          }
          layout={mcpLayout}
          pagination={<SelectionPagination page={page} />}
          renderSubRow={(connection) => {
            const reference = JSON.stringify([connection.scope, connection.name])
            return expandedReferenceSet.has(reference) ? (
              <McpToolsPanel
                connection={connection}
                selectedRef={selectedByReference.get(reference)}
                onToolsChange={setEnabledTools}
                workspaceId={workspaceId}
              />
            ) : null
          }}
          rows={page.rows}
          table={table}
        />
      </div>
      <StepNavigation
        pending={form.formState.isSubmitting}

        disabled={form.formState.isSubmitting || selected.some((ref) => ref.tools.length === 0)}
      />
    </form>
  )
}
