import { resourceKey } from "@/lib/resource-reference"
import { browserCall, type GatewayScope } from "@/lib/gateway/call"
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
import { FieldError } from "@/components/ui/field"
import { Badge } from "@/components/ui/badge"
import { Switch } from "@/components/ui/switch"
import { RelativeDateTime } from "@/components/ui/table"
import * as z from "zod"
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
  gatewayScope: GatewayScope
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
  selectedByReference,
  pending,
  onExpandedChange,
  onSelectedChange,
}: {
  expandedReferences: ReadonlySet<string>
  selectedByReference: ReadonlyMap<string, SelectedMcpConnectionRef>
  pending: readonly string[]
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

        return (
          <button
            type="button"
            className="flex w-full items-center gap-2 text-left"
            onClick={() => onExpandedChange(row.id)}
          >
            <ChevronDown
              className={`size-4 shrink-0 transition-transform ${expandedReferences.has(row.id) ? "rotate-180" : ""}`}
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
      accessorFn: (row) => row.auth_mode,
      cell: ({ row }) => row.original.auth_mode,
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
      cell: ({ row }) => {
        const connection = row.original
        const selected = selectedByReference.has(row.id)
        const disabled = pending.includes(row.id) || (!connection.tool_catalog_ready && !selected)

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
  gatewayScope,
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
    () => new Map(selected.map((ref) => [resourceKey(ref), ref])),
    [selected]
  )
  const [pending, setPending] = React.useState<string[]>([])
  const [expandedReferences, setExpandedReferences] = React.useState(() => new Set<string>())
  const toggleExpandedReference = React.useCallback((reference: string) => {
    setExpandedReferences((current) => {
      const next = new Set(current)
      if (!next.delete(reference)) next.add(reference)
      return next
    })
  }, [])

  const setEnabledTools = React.useCallback(
    (scope: McpConnectionSummary["scope"], name: string, tools: SelectedMcpTool[]) => {
      const current = form.getValues("mcpConnectionRefs")
      const next = current.filter((ref) => ref.scope !== scope || ref.name !== name)
      if (tools.length) next.push({ scope, name, tools })
      form.setValue("mcpConnectionRefs", next, { shouldDirty: true, shouldValidate: true })
    },
    [form]
  )

  const setSelected = React.useCallback(
    async (connection: McpConnectionSummary, checked: boolean) => {
      const { scope, name } = connection
      if (!checked) return setEnabledTools(scope, name, [])
      const key = resourceKey(connection)
      form.clearErrors("root")
      const fail = (message: string) =>
        form.setError("root", { message: `Could not attach ${name}. ${message}` })
      const signal = AbortSignal.timeout(15_000)
      const finish = () => setPending((current) => current.filter((item) => item !== key))
      setPending((current) => [...current, key])
      // A shared token mint may still be pending when the request times out.
      signal.onabort = () => {
        finish()
        fail("The request timed out.")
      }
      try {
        const result = await getMcpConnection({
          ...browserCall(gatewayScope, signal),
          path: { name },
          query: { scope },
        })
        if (signal.aborted) return
        if (result.error) return fail(result.error.message)
        if (!result.data.tool_catalog_ready || !result.data.tools.length)
          return fail("No tools are available.")
        setEnabledTools(
          scope,
          name,
          result.data.tools.map((tool) => ({ name: tool.name, requireConsent: false }))
        )
      } finally {
        signal.onabort = null
        if (!signal.aborted) finish()
      }
    },
    [form, gatewayScope, setEnabledTools]
  )

  const sort = `${sortBy}:${sortOrder}`
  const page = useCursorPage(
    "mcps",
    gatewayScope,
    sort,
    sort === "created_at:desc"
      ? { rows: mcpConnections, nextPageToken: initialNextPageToken }
      : undefined,
    async (signal, page_token) => {
      const { data, error } = await listMcpConnections({
        ...browserCall(gatewayScope, signal),
        query: { limit: 50, page_token, sort_by: sortBy, sort_order: sortOrder },
      })
      if (error) throw new Error(error.message)
      return { rows: data.mcp_connections, nextPageToken: data.next_page_token }
    }
  )
  const columns = React.useMemo(
    () =>
      createMcpSelectionColumns({
        expandedReferences,
        selectedByReference,
        pending,
        onExpandedChange: toggleExpandedReference,
        onSelectedChange: (connection, checked) => {
          void setSelected(connection, checked)
        },
      }),
    [expandedReferences, selectedByReference, pending, setSelected, toggleExpandedReference]
  )

  const table = useTable({
    data: page.rows,
    getRowId: resourceKey,
    columns,
    features: adminTableFeatures,
    manualSorting: true,
    onSortingChange,
    state: { sorting },
  })

  return (
    <form
      id={formIdByStep.mcps}
      onSubmit={form.handleSubmit((data) => {
        if (!pending.length) onNext(data.mcpConnectionRefs)
      })}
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
            const reference = resourceKey(connection)
            return expandedReferences.has(reference) ? (
              <McpToolsPanel
                connection={connection}
                selectedRef={selectedByReference.get(reference)}
                onToolsChange={setEnabledTools}
                gatewayScope={gatewayScope}
              />
            ) : null
          }}
          rows={page.rows}
          table={table}
        />
      </div>
      <FieldError>{form.formState.errors.root?.message}</FieldError>
      <StepNavigation
        pending={form.formState.isSubmitting || pending.length > 0}
        disabled={selected.some((ref) => ref.tools.length === 0)}
      />
    </form>
  )
}
