"use client"

import * as React from "react"
import dynamic from "next/dynamic"
import {
  Area,
  Bar,
  BarChart,
  CartesianGrid,
  ComposedChart,
  Line,
  Pie,
  PieChart,
  PolarAngleAxis,
  RadialBar,
  RadialBarChart,
  Sankey,
  XAxis,
  YAxis,
  type SankeyNodeProps,
} from "recharts"
import {
  ChartContainer,
  ChartTooltip,
  chartColorProperty,
  chartTooltipStyle,
} from "@/components/ui/chart"
import { dayjs } from "@/lib/format"
import type { DashboardWidget, DashboardWidgetQueryResult } from "@/lib/gateway/client"

const resizeDebounce = 250
const axis = {
  tick: { fill: "var(--muted-foreground)" },
  axisLine: false,
  tickLine: false,
  tickMargin: 8,
  fontSize: 11,
}
const compact = new Intl.NumberFormat("en-US", { notation: "compact", maximumSignificantDigits: 4 })
const precision: Intl.NumberFormatOptions = {
  maximumFractionDigits: 4,
  maximumSignificantDigits: 6,
  roundingPriority: "morePrecision",
}
const DashboardScatterChart = dynamic(() => import("./dashboard-scatter-chart"), {
  ssr: false,
})

function timeFormat(span: number) {
  const minute = 60_000
  const day = 1440 * minute
  if (span >= 7 * day) return "MMM D"
  if (span >= day) return "MMM D HH:mm"
  return span < 10 * minute ? "HH:mm:ss" : "HH:mm"
}

function color(index: number) {
  return `var(${chartColorProperty(index)})`
}

function ScrollablePlot({ children }: { children: (tooltip: React.ReactNode) => React.ReactNode }) {
  const [portal, setPortal] = React.useState<HTMLDivElement | null>(null)
  return (
    <div className="relative h-full">
      <div className="h-full overflow-auto">
        {portal && children(<WidgetTooltip portal={portal} />)}
      </div>
      <div
        ref={setPortal}
        className="pointer-events-none absolute top-0 right-0 z-10 w-max max-w-full"
      />
    </div>
  )
}

function WidgetTooltip({ time = false, portal }: { time?: boolean; portal?: HTMLElement }) {
  return (
    <ChartTooltip
      isAnimationActive={false}
      portal={portal}
      wrapperStyle={{ maxWidth: portal ? "15rem" : "min(15rem, 76%)" }}
      content={({ label, payload }) => (
        <div
          className="grid min-w-28 grid-cols-1 gap-1 border text-xs tabular-nums"
          style={chartTooltipStyle}
        >
          {label != null && (
            <div className="mb-1 line-clamp-2 font-medium wrap-anywhere">
              {time ? dayjs(label).format("MMM D, YYYY · HH:mm:ss") : label}
            </div>
          )}
          {payload.map(({ name, value, color, graphicalItemId }) => (
            <div className="flex items-center gap-2" key={graphicalItemId}>
              {color && (
                <span className="size-2 shrink-0 rounded-full" style={{ background: color }} />
              )}
              <span className="mr-auto truncate text-muted-foreground">{name}</span>
              <span className="font-medium">{value?.toLocaleString("en-US", precision)}</span>
            </div>
          ))}
        </div>
      )}
    />
  )
}

type ChartProps = { result: DashboardWidgetQueryResult; widget: DashboardWidget }

export function DashboardChart({ result, widget }: ChartProps) {
  const gradientId = React.useId()
  if (widget.kind === "line" || widget.kind === "area" || widget.kind === "step") {
    const data = result.points.map(({ at, values }) => ({ at: Date.parse(at), values }))
    const span = (data.at(-1)?.at ?? 0) - (data[0]?.at ?? 0)
    const format = timeFormat(span)
    return (
      <SeriesPlot widget={widget}>
        <ChartContainer className="h-full w-full" resizeDebounce={resizeDebounce}>
          <ComposedChart data={data} margin={{ top: 8, right: format === "MMM D HH:mm" ? 40 : 24 }}>
            <CartesianGrid stroke="var(--border)" strokeDasharray="3 4" vertical={false} />
            <XAxis
              {...axis}
              type="number"
              scale="time"
              domain={["dataMin", "dataMax"]}
              dataKey="at"
              tickFormatter={(at: number) => dayjs(at).format(format)}
              minTickGap={16}
              interval="preserveStartEnd"
            />
            <YAxis {...axis} width="auto" tickFormatter={compact.format} />
            <WidgetTooltip time />
            {widget.series.map((series, index) => {
              const stroke = color(index)
              const shared = {
                dataKey: `values[${index}]`,
                name: series.label,
                stroke,
                isAnimationActive: false,
                strokeWidth: 2.25,
                dot: data.length === 1,
                activeDot: { r: 4, stroke: "var(--card)", strokeWidth: 2 },
              }
              if (widget.kind !== "area")
                return (
                  <Line
                    key={series.name}
                    {...shared}
                    type={widget.kind === "step" ? "stepAfter" : "linear"}
                    strokeLinejoin="round"
                  />
                )
              const id = `${gradientId}-${index}`
              return (
                <React.Fragment key={series.name}>
                  <defs>
                    <linearGradient id={id} x1="0" x2="0" y1="0" y2="1">
                      <stop offset="0%" stopColor={stroke} stopOpacity={0.28} />
                      <stop offset="100%" stopColor={stroke} stopOpacity={0.02} />
                    </linearGradient>
                  </defs>
                  <Area {...shared} fill={`url(#${id})`} />
                </React.Fragment>
              )
            })}
          </ComposedChart>
        </ChartContainer>
      </SeriesPlot>
    )
  }
  if (widget.kind === "bar" || widget.kind === "horizontal_grouped_bar") {
    const horizontal = widget.kind === "horizontal_grouped_bar"
    const size =
      result.categories.length * Math.max(horizontal ? 32 : 52, widget.series.length * 12)
    return (
      <SeriesPlot widget={widget}>
        <ScrollablePlot>
          {(tooltip) => (
            <ChartContainer
              className="h-full w-full"
              resizeDebounce={resizeDebounce}
              style={horizontal ? { minHeight: size + 32 } : { minWidth: size + 48 }}
            >
              <BarChart
                data={result.categories}
                layout={horizontal ? "vertical" : "horizontal"}
                margin={{ top: 8, right: 12, left: 0, bottom: 0 }}
                barGap={2}
              >
                <CartesianGrid
                  stroke="var(--border)"
                  horizontal={!horizontal}
                  strokeDasharray="3 4"
                  vertical={horizontal}
                />
                {horizontal ? (
                  <>
                    <XAxis {...axis} tickFormatter={compact.format} type="number" />
                    <YAxis
                      {...axis}
                      dataKey="label"
                      type="category"
                      width={84}
                      tickFormatter={shortLabel}
                    />
                  </>
                ) : (
                  <>
                    <XAxis {...axis} dataKey="label" tickFormatter={shortLabel} />
                    <YAxis {...axis} width="auto" tickFormatter={compact.format} />
                  </>
                )}
                {tooltip}
                {widget.series.map((series, index) => (
                  <Bar
                    dataKey={`values[${index}]`}
                    fill={color(index)}
                    isAnimationActive={false}
                    key={series.name}
                    maxBarSize={32}
                    name={series.label}
                    radius={horizontal ? [0, 4, 4, 0] : [4, 4, 0, 0]}
                  />
                ))}
              </BarChart>
            </ChartContainer>
          )}
        </ScrollablePlot>
      </SeriesPlot>
    )
  }

  if (widget.kind === "pie" || widget.kind === "funnel" || widget.kind === "horizontal_funnel") {
    const data = result.categories.map(({ label, values }, i) => ({
      fill: color(i),
      name: label,
      value: values[0] ?? 0,
    }))
    if (widget.kind !== "pie")
      return <StageFunnel data={data} horizontal={widget.kind === "horizontal_funnel"} />
    if (data.some(({ value }) => value < 0))
      return (
        <div role="alert" className="text-sm text-destructive">
          Pie charts require non-negative values.
        </div>
      )
    const total = data.reduce((sum, item) => sum + item.value, 0)
    return (
      <ScrollablePlot>
        {(tooltip) => (
          <div className="mx-auto flex h-full max-w-xl items-center gap-4 text-xs tabular-nums">
            <div className="relative h-full min-w-0 flex-1">
              <ChartContainer className="h-full w-full" resizeDebounce={resizeDebounce}>
                <PieChart>
                  {tooltip}
                  <Pie
                    data={data}
                    dataKey="value"
                    nameKey="name"
                    innerRadius="68%"
                    outerRadius="96%"
                    cornerRadius={3}
                    isAnimationActive={false}
                    stroke="var(--card)"
                    strokeWidth={2}
                  />
                </PieChart>
              </ChartContainer>
              <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center">
                <span className="text-[11px] text-muted-foreground">Total</span>
                <span className="text-sm font-semibold">{compact.format(total)}</span>
              </div>
            </div>
            <div className="max-h-full w-1/2 overflow-auto">
              {data.map(({ name, value, fill }) => (
                <div
                  key={name}
                  title={`${name} · ${value.toLocaleString("en-US", precision)}`}
                  className="flex flex-wrap items-center gap-x-1.5 gap-y-0.5 border-b py-2 last:border-0"
                >
                  <span className="size-2 shrink-0 rounded-full" style={{ background: fill }} />
                  <span className="mr-auto min-w-12 flex-1 truncate">{name}</span>
                  <span className="font-medium">{compact.format(value)}</span>
                  <span className="ml-auto w-11 text-right text-muted-foreground">
                    {share(value, total)}
                  </span>
                </div>
              ))}
            </div>
          </div>
        )}
      </ScrollablePlot>
    )
  }

  if (widget.kind === "sankey") {
    return (
      <ScrollablePlot>
        {(tooltip) => (
          <ChartContainer
            className="h-full w-full"
            resizeDebounce={resizeDebounce}
            style={{ minHeight: result.sankey_nodes.length * 40 }}
          >
            <Sankey
              data={{ nodes: result.sankey_nodes, links: result.sankey_links }}
              dataKey="value"
              iterations={24}
              link={{ stroke: "var(--chart-2)", strokeOpacity: 0.28 }}
              margin={{ bottom: 18, left: 84, right: 4, top: 18 }}
              nameKey="name"
              node={(props) => <DashboardSankeyNode {...props} />}
              nodePadding={32}
              nodeWidth={12}
            >
              {tooltip}
            </Sankey>
          </ChartContainer>
        )}
      </ScrollablePlot>
    )
  }

  if (widget.kind === "scatter") {
    if (!widget.axes)
      return (
        <div role="alert" className="text-sm text-destructive">
          Missing scatter plot axes.
        </div>
      )
    return (
      <SeriesPlot widget={widget}>
        <DashboardScatterChart
          axes={widget.axes}
          resizeDebounce={resizeDebounce}
          result={result}
          widget={widget}
        />
      </SeriesPlot>
    )
  }

  const minimum = widget.minimum ?? 0
  const maximum = widget.maximum ?? 100
  const value = result.value ?? minimum
  const percent = Math.max(0, Math.min(100, ((value - minimum) / (maximum - minimum)) * 100))
  const tone = widget.thresholds.findLast((threshold) => value >= threshold.value)?.tone
  const fill = {
    critical: "var(--destructive)",
    warning: "var(--warning)",
    neutral: color(0),
  }[tone ?? "neutral"]

  return (
    <div className="relative mx-auto h-full max-w-64 text-center tabular-nums">
      <ChartContainer className="h-full w-full" resizeDebounce={resizeDebounce}>
        <RadialBarChart
          data={[{ value: percent, fill }]}
          endAngle={-32}
          innerRadius="77%"
          outerRadius="100%"
          startAngle={212}
        >
          <PolarAngleAxis angleAxisId={0} domain={[0, 100]} tick={false} type="number" />
          <RadialBar
            background={{ fill: "var(--muted)" }}
            cornerRadius={8}
            dataKey="value"
            isAnimationActive={false}
          />
        </RadialBarChart>
      </ChartContainer>
      <div className="absolute inset-x-1/4 top-1/2 -translate-y-1/2">
        <div className="text-2xl font-semibold" title={value.toLocaleString("en-US", precision)}>
          {compact.format(value)}
        </div>
        <div className="truncate text-xs text-muted-foreground" title={widget.series[0]?.label}>
          {widget.series[0]?.label}
        </div>
      </div>
      <div className="absolute inset-x-0 bottom-3 flex justify-between px-6 text-xs text-muted-foreground">
        <span>{compact.format(minimum)}</span>
        {tone === "critical" && <span className="font-medium text-destructive">Critical</span>}
        {tone === "warning" && <span className="font-medium text-warning-foreground">Warning</span>}
        <span>{compact.format(maximum)}</span>
      </div>
    </div>
  )
}

function SeriesPlot({ widget, children }: { widget: DashboardWidget; children: React.ReactNode }) {
  return (
    <div className="flex h-full flex-col gap-2 text-xs">
      <div className="min-h-0 flex-1">{children}</div>
      <div className="flex max-h-14 shrink-0 flex-wrap justify-center gap-x-4 gap-y-1 overflow-auto">
        {widget.series.map((series, i) => (
          <div key={series.name} className="flex min-w-0 items-center gap-1.5">
            <span className="size-2 shrink-0 rounded-full" style={{ background: color(i) }} />
            <span title={series.label} className="truncate">
              {series.label}
            </span>
          </div>
        ))}
      </div>
    </div>
  )
}

const percentFormat = new Intl.NumberFormat("en-US", { style: "percent", maximumFractionDigits: 1 })
function share(value: number, total: number) {
  return total ? percentFormat.format(value / total) : "—"
}

function shortLabel(label: string) {
  return label.length > 10 ? `${label.slice(0, 9)}…` : label
}

type Stage = { name: string; value: number; fill: string }
function StageFunnel({ data, horizontal }: { data: Stage[]; horizontal: boolean }) {
  const first = data[0]?.value ?? 0
  return (
    <div className={horizontal ? "flex h-full gap-0.5" : "flex h-full flex-col gap-0.5"}>
      {data.map(({ name, value, fill }, i) => {
        const start = first ? value / first : 0
        const end = first ? (data[i + 1]?.value ?? value) / first : 0
        return (
          <div
            key={name}
            title={`${name} · ${value.toLocaleString("en-US", precision)} · ${share(value, first)}`}
            className={
              horizontal
                ? "flex min-w-16 flex-1 flex-col items-center gap-2"
                : "flex min-h-11 flex-1 items-center gap-4"
            }
          >
            <svg
              className="size-full min-h-0 min-w-0 flex-1"
              viewBox="-1 -1 2 2"
              preserveAspectRatio="none"
              aria-hidden="true"
            >
              <polygon
                fill={fill}
                transform={horizontal ? "rotate(-90)" : undefined}
                points={`${-start},-1 ${start},-1 ${end},1 ${-end},1`}
              />
            </svg>
            <div
              className={
                horizontal
                  ? "w-full text-center text-xs tabular-nums"
                  : "w-2/5 text-xs tabular-nums"
              }
            >
              <div className="truncate font-medium">{name}</div>
              <div className="text-muted-foreground">
                {compact.format(value)} · {share(value, first)}
              </div>
            </div>
          </div>
        )
      })}
    </div>
  )
}

function DashboardSankeyNode({ x, y, width, height, payload }: SankeyNodeProps) {
  const spacing = payload.depth ? payload.x / payload.depth - width : x
  const labelWidth = Math.max(0, spacing - 8)
  return (
    <g>
      <rect
        x={x}
        y={y}
        width={width}
        height={Math.max(height, 3)}
        rx={3}
        fill={color(payload.depth)}
      />
      <foreignObject x={x - labelWidth - 4} y={y + height / 2 - 16} width={labelWidth} height={32}>
        <div className="ml-auto w-fit max-w-full rounded bg-card/80 px-1 text-right">
          <div className="truncate text-xs font-medium">{payload.name}</div>
          <div className="text-xs tabular-nums">{compact.format(payload.value)}</div>
        </div>
      </foreignObject>
    </g>
  )
}
