"use client"

import { AgentIcon } from "@/components/agent-readiness"
import * as React from "react"
import { useProgress } from "@bprogress/next"
import type { Route } from "next"
import dynamic from "next/dynamic"
import Link from "next/link"
import { usePathname, useRouter, useSearchParams } from "next/navigation"
import { keepPreviousData, queryOptions, useQuery } from "@tanstack/react-query"
import { type ColumnDef, type SortingState, useTable } from "@tanstack/react-table"
import { LayoutDashboard, RefreshCw, CircleAlert } from "lucide-react"
import {
  listDashboardTableRows,
  queryDashboard,
  type Dashboard,
  type Error as GatewayError,
  type DashboardSummary,
  type DashboardTableRow,
  type DashboardWidget,
  type DashboardWidgetQueryResult,
  type QueryDashboardResponse,
} from "@/lib/gateway/client"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
} from "@/components/admin-data-grid"
import { TablePagination } from "@/components/table-pagination"
import { Button } from "@/components/ui/button"
import { useDateRangeLabel } from "@/features/preferences/use-local-time"
import { DateRangePicker } from "@/components/ui/calendar"
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select"
import { EmptyValue, RelativeDateTime } from "@/components/ui/table"
import { dayjs } from "@/lib/format"
import { browserCall } from "@/lib/gateway/call"
import { cn } from "@/lib/utils"
import {
  DashboardTableSkeleton,
  DashboardWidgetBodySkeleton,
  dashboardGridClass,
  DashboardWidgetFrame,
} from "./dashboard-skeleton"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { RequestError } from "@/components/request-error"

const DashboardChart = dynamic(() => import("./dashboard-chart"), {
  loading: DashboardWidgetBodySkeleton,
  ssr: false,
})

export function DashboardView({
  dashboard,
  dashboards,
  from,
  initialData,
  initialError,
  maxPoints,
  to,
  workspaceId,
  workspacePath,
}: {
  dashboard: Dashboard
  dashboards: DashboardSummary[]
  from: string
  initialData?: QueryDashboardResponse
  initialError?: GatewayError
  maxPoints: number
  to: string
  workspaceId: string
  workspacePath: string
}) {
  const router = useRouter()
  const pathname = usePathname()
  const searchParams = useSearchParams()
  const [navigationPending, startNavigation] = React.useTransition()
  const progress = useProgress()
  const dashboardQueryKey = [
    "dashboard",
    workspaceId,
    dashboard.agent_name,
    dashboard.name,
    dashboard.revision,
    from,
    to,
    maxPoints,
    "widgets",
  ] as const

  React.useEffect(() => {
    if (navigationPending) {
      progress.start(undefined, 100)
      return
    }

    progress.stop()
  }, [navigationPending, progress])

  const widgetsQuery = useQuery(
    queryOptions<QueryDashboardResponse, GatewayError>({
      queryKey: dashboardQueryKey,
      queryFn: async ({ signal }) => {
        const { data, error } = await queryDashboard({
          ...browserCall(workspaceId, signal),
          path: { agentName: dashboard.agent_name, dashboardName: dashboard.name },
          query: { revision: dashboard.revision },
          body: { from, to, max_points: maxPoints },
        })
        if (error) throw error
        return data
      },
      initialData,
      refetchInterval: 60_000,
      refetchIntervalInBackground: false,
      refetchOnWindowFocus: true,
    })
  )

  const dateRangeLabel = useDateRangeLabel(from, to)

  function updateLocation(next: {
    agentName?: string
    dashboardName?: string
    from?: string
    to?: string
  }) {
    const params = new URLSearchParams(searchParams)
    params.set("agent_name", next.agentName ?? dashboard.agent_name)
    params.set("dashboard_name", next.dashboardName ?? dashboard.name)
    if (next.from) params.set("from", next.from)
    if (next.to) params.set("to", next.to)
    startNavigation(() => {
      router.replace(`${pathname}?${params.toString()}` as Route)
    })
  }

  const agents = [...new Set(dashboards.map((item) => item.agent_name))]
  const agentDashboards = dashboards.filter((item) => item.agent_name === dashboard.agent_name)
  const results = new Map(widgetsQuery.data?.widgets.map((widget) => [widget.widget_name, widget]))

  return (
    <div className="flex min-w-0 flex-1 flex-col">
      <div className="flex min-h-14 flex-wrap items-center gap-2 border-b bg-background px-4 py-2 sm:px-6">
        <Select
          disabled={navigationPending}
          value={dashboard.agent_name}
          onValueChange={(agentName) => {
            const first = dashboards.find((item) => item.agent_name === agentName)
            if (!first) return
            updateLocation({ agentName, dashboardName: first.name })
          }}
        >
          <SelectTrigger aria-label="Agent" className="h-8 w-48">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectGroup>
              {agents.map((agent) => (
                <SelectItem key={agent} value={agent}>
                  <AgentIcon name={agent} workspaceId={workspaceId} />
                  {agent}
                </SelectItem>
              ))}
            </SelectGroup>
          </SelectContent>
        </Select>
        <Select
          disabled={navigationPending}
          value={dashboard.name}
          onValueChange={(dashboardName) => updateLocation({ dashboardName })}
        >
          <SelectTrigger aria-label="Dashboard" className="h-8 w-56">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectGroup>
              {agentDashboards.map((item) => (
                <SelectItem key={item.name} value={item.name}>
                  <LayoutDashboard className="inline-block" />
                  {item.title}
                </SelectItem>
              ))}
            </SelectGroup>
          </SelectContent>
        </Select>
        <div className="ml-auto flex flex-wrap items-center gap-2">
          <DateRangePicker
            label={dateRangeLabel}
            disabled={navigationPending}
            onSelect={(nextRange) => {
              const nextFrom = dayjs(nextRange.from).toISOString()
              const nextTo = dayjs(nextRange.to).toISOString()
              updateLocation({ from: nextFrom, to: nextTo })
            }}
            range={{ from: dayjs(from).toDate(), to: dayjs(to).toDate() }}
          />
          <Button
            aria-label="Refresh dashboard"
            disabled={navigationPending || widgetsQuery.isFetching}
            onClick={() => void widgetsQuery.refetch()}
            size="icon-sm"
            variant="ghost"
          >
            <RefreshCw className={cn(widgetsQuery.isFetching && "animate-spin")} />
          </Button>
        </div>
      </div>
      {widgetsQuery.error || (!widgetsQuery.data && initialError) ? (
        <RequestError
          title="Could not load dashboard data"
          error={widgetsQuery.error ?? initialError}
          onRetry={async () => {
            router.refresh()
          }}
        />
      ) : (
        <div className={dashboardGridClass}>
          {dashboard.widgets.map((widget) => (
            <DashboardWidgetCard
              key={widget.name}
              dashboard={dashboard}
              from={from}
              pending={widgetsQuery.isPending}
              result={results.get(widget.name)}
              to={to}
              widget={widget}
              workspaceId={workspaceId}
              workspacePath={workspacePath}
            />
          ))}
        </div>
      )}
    </div>
  )
}

export const DashboardWidgetCard = React.memo(function DashboardWidgetCard({
  dashboard,
  from,
  pending,
  result,
  to,
  widget,
  workspaceId,
  workspacePath,
}: {
  dashboard: Dashboard
  from: string
  pending: boolean
  result?: DashboardWidgetQueryResult
  to: string
  widget: DashboardWidget
  workspaceId: string
  workspacePath: string
}) {
  let body: React.ReactNode
  if (widget.kind === "table") {
    body = (
      <DashboardTable
        key={dashboard.revision}
        dashboard={dashboard}
        from={from}
        to={to}
        widget={widget}
        workspaceId={workspaceId}
        workspacePath={workspacePath}
      />
    )
  } else if (result?.status === "invalid_data") {
    body = (
      <InvalidWidget
        agentName={dashboard.agent_name}
        message={result.error?.message}
        workspacePath={workspacePath}
      />
    )
  } else if (pending) {
    body = null
  } else if (!result || result.status === "empty") {
    body = (
      <div className="flex h-full items-center justify-center text-sm text-muted-foreground">
        No data
      </div>
    )
  } else if (result.status !== "ok") {
    body = <WidgetError message={result.error?.message} />
  } else {
    body = <DashboardChart widget={widget} result={result} />
  }

  return (
    <DashboardWidgetFrame widget={widget} pending={pending && widget.kind !== "table"}>
      {body}
    </DashboardWidgetFrame>
  )
})

function WidgetError({ message }: { message?: string }) {
  return (
    <Alert variant="destructive" className="p-4">
      <CircleAlert aria-hidden="true" />
      <AlertDescription>{message ?? "Could not load widget data."}</AlertDescription>
    </Alert>
  )
}

function InvalidWidget({
  agentName,
  message,
  workspacePath,
}: {
  agentName: string
  message?: string
  workspacePath: string
}) {
  return (
    <Alert variant="destructive" className="p-6">
      <CircleAlert aria-hidden="true" />
      <AlertTitle>This widget&apos;s stored data is invalid.</AlertTitle>
      {message ? <AlertDescription>{message}</AlertDescription> : null}
      <Button asChild size="sm" variant="outline">
        <Link
          href={`${workspacePath}/sessions/new?agent=${encodeURIComponent(agentName)}` as Route}
        >
          Ask agent to fix
        </Link>
      </Button>
    </Alert>
  )
}

function DashboardTable({
  dashboard,
  from,
  to,
  widget,
  workspaceId,
  workspacePath,
}: {
  dashboard: Dashboard
  from: string
  to: string
  widget: DashboardWidget
  workspaceId: string
  workspacePath: string
}) {
  "use no memo"

  const [pageTokens, setPageTokens] = React.useState<(string | undefined)[]>([undefined])
  const [sorting, setSorting] = React.useState<SortingState>([])
  const pageToken = pageTokens.at(-1)
  const query = useQuery(
    queryOptions({
      queryKey: [
        "dashboard",
        workspaceId,
        dashboard.agent_name,
        dashboard.name,
        dashboard.revision,
        from,
        to,
        "table",
        widget.name,
        widget.data_revision,
        sorting,
        pageToken,
      ],
      queryFn: async ({ signal }) => {
        const { data, error } = await listDashboardTableRows({
          ...browserCall(workspaceId, signal),
          path: {
            agentName: dashboard.agent_name,
            dashboardName: dashboard.name,
            widgetName: widget.name,
          },
          query: {
            revision: dashboard.revision,
            event_time_after: from,
            event_time_before: to,
            page_token: pageToken,
            sort: sorting.map(({ desc, id }) => `${id}:${desc ? "desc" : "asc"}`),
          },
        })
        if (error) throw new Error(error.message)
        return data
      },
      refetchInterval: 60_000,
      refetchIntervalInBackground: false,
      refetchOnWindowFocus: true,
      placeholderData: keepPreviousData,
    })
  )

  const columns = React.useMemo<ColumnDef<AdminTableFeatures, DashboardTableRow>[]>(
    () =>
      widget.columns.map((column, index) => ({
        id: column.name,
        accessorFn: (row) => row.cells[index]?.[column.type],
        header: column.label,
        enableSorting: column.sortable,
        cell: ({ row }) => {
          const cell = row.original.cells[index]
          if (!cell) return <EmptyValue />
          switch (column.type) {
            case "text":
              return cell.text || <EmptyValue />
            case "number":
              return cell.number?.toLocaleString("en-US") ?? <EmptyValue />
            case "boolean":
              if (cell.boolean === undefined) return <EmptyValue />
              return cell.boolean ? "True" : "False"
            case "datetime":
              if (cell.datetime === undefined) return <EmptyValue />
              return <RelativeDateTime value={cell.datetime} />
          }
        },
      })),
    [widget.columns]
  )
  const layout = React.useMemo<Record<string, AdminColumnLayout>>(
    () =>
      Object.fromEntries(
        widget.columns.map((column) => [
          column.name,
          {
            align: column.type === "number" ? "end" : undefined,
            minWidth: { boolean: 96, datetime: 176, number: 128, text: 160 }[column.type],
          },
        ])
      ),
    [widget.columns]
  )
  const data = query.error ? undefined : query.data
  const rows = React.useMemo(() => data?.rows ?? [], [data?.rows])
  const table = useTable({
    columns,
    data: rows,
    enableMultiSort: true,
    features: adminTableFeatures,
    manualSorting: true,
    maxMultiSortColCount: 3,
    onSortingChange: (update) => {
      setSorting(update)
      setPageTokens([undefined])
    },
    state: { sorting },
  })

  if (query.isPending) {
    return (
      <div className="h-full" role="status">
        <span className="sr-only">Loading {widget.title}</span>
        <DashboardTableSkeleton columnCount={widget.columns.length} />
      </div>
    )
  }

  if (data?.status === "invalid_data")
    return (
      <InvalidWidget
        agentName={dashboard.agent_name}
        message={data.error?.message}
        workspacePath={workspacePath}
      />
    )

  const next = data?.next_page_token
  return (
    <div className="flex h-full flex-col" aria-busy={query.isFetching}>
      {query.error || data?.status === "query_failed" || data?.status === "limit_exceeded" ? (
        <WidgetError message={query.error?.message ?? data?.error?.message} />
      ) : null}
      <AdminDataGrid
        ariaLabel={widget.title}
        className="min-h-0 flex-1"
        tableClassName="[&_thead]:sticky [&_thead]:top-0 [&_thead]:bg-background [&_thead]:shadow-[0_1px_var(--border)]"
        emptyState={
          data?.status === "empty" || data?.status === "ok" ? (
            <div className="flex flex-1 items-center justify-center text-sm text-muted-foreground">
              No data
            </div>
          ) : null
        }
        layout={layout}
        rows={rows}
        table={table}
        viewportClassName="min-h-0 flex-1 overflow-y-auto border-b-0"
      />
      {pageTokens.length > 1 || next ? (
        <div className="flex h-12 shrink-0 flex-col justify-center border-t">
          <TablePagination
            page={pageTokens.length}
            canGoPrevious={pageTokens.length > 1}
            canGoNext={!!next}
            pending={query.isFetching}
            goPrevious={() => setPageTokens((tokens) => tokens.slice(0, -1))}
            goNext={() => setPageTokens((tokens) => [...tokens, next])}
          />
        </div>
      ) : null}
    </div>
  )
}
