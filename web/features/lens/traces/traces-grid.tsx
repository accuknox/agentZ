"use client"

import * as React from "react"
import { type ColumnDef, useTable } from "@tanstack/react-table"
import { Brain, CircleAlert, type LucideIcon, Route, Wrench } from "lucide-react"
import type { TraceListItem } from "@/data/types"
import { Badge } from "@/components/ui/badge"
import { EmptyValue, RelativeDateTime } from "@/components/ui/table"
import {
  AdminDataGrid,
  type AdminColumnLayout,
  adminTableFeatures,
  type AdminTableFeatures,
  whileHidden,
} from "@/components/admin-data-grid"
import { Progress } from "@/components/interior/progress-bar"
import { formatCompactNumber } from "@/lib/format"
import { cn } from "@/lib/utils"

export const traceLayout = {
  trace: { minWidth: 160, width: 176, contentMaxWidth: 256 },
  duration: { minWidth: 208, width: 224, contentMaxWidth: 320, lines: 2 },
  observed: { minWidth: 160, width: 160, contentMaxWidth: 240 },
  graph: { minWidth: 288, contentMaxWidth: 448, hiddenBelow: "@2xl", fold: true },
  tokens: { minWidth: 192, width: 208, contentMaxWidth: 288, hiddenBelow: "@4xl" },
} satisfies Record<string, AdminColumnLayout>

function traceColumns(copilotStudio: boolean): ColumnDef<AdminTableFeatures, TraceListItem>[] {
  return [
    {
      id: "trace",
      header: "Trace",
      cell: ({ row }) => {
        const trace = row.original

        return (
          <div className="flex min-w-0 flex-col gap-0.5">
            <span className="font-mono text-xs font-medium text-foreground">
              {trace.traceId.slice(0, 8)}
            </span>
            <span className="text-xs text-muted-foreground">
              {trace.startedDate} · {trace.startedTime}
            </span>
            {trace.errorCount > 0 ? (
              <span className={cn("text-xs text-destructive", whileHidden(traceLayout.graph))}>
                {trace.errorCount === 1 ? "1 error" : `${trace.errorCount} errors`}
              </span>
            ) : null}
          </div>
        )
      },
    },
    {
      id: "duration",
      header: "Duration",
      cell: ({ row }) => {
        const trace = row.original

        return (
          <div className="flex flex-col gap-1.5">
            <div className="flex items-baseline gap-4">
              <span className="text-sm font-medium">{trace.duration}</span>
              <span className="text-xs text-muted-foreground">
                {trace.durationMs === null ? "Last observed" : "Ended"} {trace.endedTime}
              </span>
            </div>
            {trace.durationMs === null ? null : <WaterfallProgress trace={trace} />}
          </div>
        )
      },
    },
    {
      id: "observed",
      header: "Last observed",
      cell: ({ row }) => <RelativeDateTime value={row.original.endedAt} />,
    },
    {
      id: "graph",
      header: copilotStudio ? "Activity" : "Execution",
      cell: ({ row }) => {
        const trace = row.original

        return (
          <div className="flex flex-wrap gap-1.5">
            <MetricBadge icon={Route} value={trace.spanCount} singular="span" />
            <MetricBadge icon={Wrench} value={trace.toolCount} singular="tool span" />
            {copilotStudio ? null : (
              <MetricBadge icon={Brain} value={trace.modelCount} singular="llm span" />
            )}
            <MetricBadge
              icon={CircleAlert}
              value={trace.errorCount}
              singular="error"
              variant={trace.errorCount > 0 ? "destructive" : "outline"}
            />
          </div>
        )
      },
    },
    {
      id: "tokens",
      header: "Tokens",
      cell: ({ row }) => {
        const trace = row.original
        if (trace.inputTokens === null || trace.outputTokens === null) {
          return <EmptyValue />
        }
        const outputWidth = trace.totalTokens === 0 ? 0 : trace.tokenRatio * 100
        const inputWidth = trace.totalTokens === 0 ? 0 : 100 - outputWidth

        return (
          <div className="flex min-w-0 flex-col gap-2">
            <div className="flex items-center justify-between gap-3 text-xs text-muted-foreground">
              <span>{formatCompactNumber(trace.inputTokens)} in</span>
              <span>{formatCompactNumber(trace.outputTokens)} out</span>
            </div>
            <div className="flex h-1.5 overflow-hidden rounded-full bg-muted">
              <span className="h-full bg-chart-1" style={{ width: `${inputWidth}%` }} />
              <span className="h-full bg-chart-4" style={{ width: `${outputWidth}%` }} />
            </div>
            <span className="sr-only">{formatCompactNumber(trace.totalTokens)} tokens</span>
          </div>
        )
      },
    },
  ]
}

export function useTraceTable(copilotStudio: boolean, traces: TraceListItem[]) {
  "use no memo"
  const columns = React.useMemo(() => traceColumns(copilotStudio), [copilotStudio])
  return useTable({
    data: traces,
    columns,
    features: adminTableFeatures,
    state: {
      columnVisibility: {
        duration: !copilotStudio,
        tokens: !copilotStudio,
        observed: copilotStudio,
      },
    },
  })
}

/** The traces grid in its loading layout, before the subject's traces arrive. */
export function TracesTableSkeleton({ copilotStudio }: { copilotStudio: boolean }) {
  "use no memo"
  const table = useTraceTable(copilotStudio, [])
  return (
    <AdminDataGrid
      ariaLabel="Traces"
      emptyState={null}
      layout={traceLayout}
      loading
      rows={[]}
      table={table}
    />
  )
}

function MetricBadge({
  icon: Icon,
  value,
  singular,
  variant = "outline",
}: {
  icon: LucideIcon
  value: number
  singular: string
  variant?: React.ComponentProps<typeof Badge>["variant"]
}) {
  return (
    <Badge variant={variant}>
      <Icon data-icon="inline-start" />
      {formatCompactNumber(value)} {value === 1 ? singular : `${singular}s`}
    </Badge>
  )
}

function WaterfallProgress({ trace }: { trace: TraceListItem }) {
  const style: React.CSSProperties & {
    "--waterfall-delay": string
    "--waterfall-transform": string
  } = {
    "--waterfall-delay": `${trace.waterfallDelayMs}ms`,
    "--waterfall-transform": `translateX(-${100 - trace.cumulativeDurationPercent}%)`,
  }

  return (
    <Progress
      aria-label="Cumulative share of listed trace time"
      value={trace.cumulativeDurationPercent}
      className="trace-waterfall-progress h-1.5 **:data-[slot=progress-indicator]:bg-foreground"
      style={style}
    />
  )
}
