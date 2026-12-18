import { memo, useId } from "react"
import {
  ArrowDownUp,
  Cpu,
  HardDrive,
  MemoryStick,
  TriangleAlert,
  type LucideIcon,
} from "lucide-react"
import {
  Area,
  CartesianGrid,
  ComposedChart,
  Line,
  ReferenceDot,
  ReferenceLine,
  XAxis,
  YAxis,
} from "recharts"
import { ChartContainer, ChartTooltip, chartTooltipStyle } from "@/components/ui/chart"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { dayjs } from "@/lib/format"
import type { AgentComputePoint as Point } from "@/lib/gateway/client"

type Metric = {
  title: string
  heading?: string
  icon: LucideIcon
  key: "cpu" | "memory" | "disk" | "received"
  label: string
  limit?: "cpu_limit" | "memory_limit" | "capacity"
  color: string
}

const metrics: Metric[] = [
  {
    title: "CPU",
    heading: "Average CPU",
    icon: Cpu,
    key: "cpu",
    label: "Average",
    limit: "cpu_limit",
    color: "var(--chart-2)",
  },
  {
    title: "Memory",
    heading: "Peak memory",
    icon: MemoryStick,
    key: "memory",
    label: "Peak",
    limit: "memory_limit",
    color: "var(--chart-4)",
  },
  {
    title: "Disk",
    icon: HardDrive,
    key: "disk",
    label: "Used",
    limit: "capacity",
    color: "var(--chart-1)",
  },
  {
    title: "Network",
    icon: ArrowDownUp,
    key: "received",
    label: "Received",
    color: "var(--chart-2)",
  },
]

const axis = {
  axisLine: false,
  tickLine: false,
  tickMargin: 8,
  tick: { fontSize: 11, fill: "var(--muted-foreground)" },
}
const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"]
const reading = new Intl.NumberFormat("en", { maximumSignificantDigits: 4, useGrouping: false })
const tick = new Intl.NumberFormat("en", { maximumSignificantDigits: 3, useGrouping: false })

function format(value: number | undefined, metric: Metric, compact = false) {
  if (value === undefined) return "—"
  if (compact && value === 0) return "0"
  let index = 0
  while (metric.key !== "cpu" && value >= 1024 && index < units.length - 1) {
    value /= 1024
    index++
  }
  const number =
    value > 0 && value < 0.001
      ? value.toExponential(compact ? 1 : 2)
      : (compact ? tick : reading).format(value)
  if (metric.key === "cpu")
    return compact ? number : `${number}\u00a0${value === 1 ? "core" : "cores"}`
  return `${number}\u00a0${units[index]}${metric.key === "received" ? "/s" : ""}`
}

function isolatedSamples(
  points: Point[],
  key: Metric["key"] | NonNullable<Metric["limit"]> | "sent",
  color: string
) {
  return points
    .filter(
      (point, index) =>
        point[key] !== undefined &&
        points[index - 1]?.[key] === undefined &&
        points[index + 1]?.[key] === undefined
    )
    .map((point) => (
      <ReferenceDot
        key={point.at}
        x={point.at}
        y={point[key]}
        r={3}
        fill={color}
        stroke="var(--card)"
      />
    ))
}

function timestamp(point: Point) {
  return dayjs.unix(point.at).format("MMM D, HH:mm:ss")
}

function eventLabel(point: Point) {
  return [point.restart && "Restart", point.oom && "Out of memory"].filter(Boolean).join(" · ")
}

function Events({ events }: { events: Point[] }) {
  return (
    <Popover>
      <PopoverTrigger className="flex items-center gap-1 rounded text-xs text-destructive hover:underline">
        <TriangleAlert className="size-3.5" />
        {events.length}{" "}
        <span className="sr-only @xs:not-sr-only">{events.length === 1 ? "event" : "events"}</span>
      </PopoverTrigger>
      <PopoverContent
        aria-label="Agent events"
        align="end"
        className="max-h-64 max-w-[90vw] overflow-auto"
      >
        {events.map((point) => (
          <div key={point.at} className="flex flex-col gap-0.5">
            <span className="text-xs text-muted-foreground">{timestamp(point)}</span>
            {eventLabel(point)}
          </div>
        ))}
      </PopoverContent>
    </Popover>
  )
}

function ReadingTooltip({ point, metric }: { point: Point; metric: Metric }) {
  const { key, label, limit } = metric
  const ceiling = limit && point[limit]
  const used = point[key]
  return (
    <div style={chartTooltipStyle} className="space-y-1 rounded-lg border text-xs tabular-nums">
      <div className="text-muted-foreground">{timestamp(point)}</div>
      <div className="flex justify-between gap-2">
        {label}
        <strong>{format(used, metric)}</strong>
      </div>
      {key === "received" && (
        <div className="flex justify-between gap-2">
          Sent<strong>{format(point.sent, metric)}</strong>
        </div>
      )}
      {ceiling !== undefined && (
        <div className="flex justify-between gap-2">
          {limit === "capacity" ? "Capacity" : "Limit"}
          <strong>{format(ceiling, metric)}</strong>
        </div>
      )}
      {ceiling !== undefined && ceiling > 0 && used !== undefined && (
        <div className="text-muted-foreground">
          {tick.format((used / ceiling) * 100)}% of {limit === "capacity" ? "capacity" : "limit"}
        </div>
      )}
      {key === "memory" && (point.oom || point.restart) && (
        <div className="text-destructive">{eventLabel(point)}</div>
      )}
    </div>
  )
}

export default memo(function ComputeCharts({ points }: { points: Point[] }) {
  const syncId = useId()
  const ticks = points
    .filter((_, i) => i % Math.ceil(points.length / 8) === 0 || i === points.length - 1)
    .map((point) => point.at)
  const byTime = new Map<number | string, Point>(points.map((point) => [point.at, point]))
  return metrics.map((metric) => {
    const { title, icon: Icon, key, limit, color } = metric
    const network = key === "received"
    const latest = points.findLast(
      (point) => point[key] !== undefined || (network && point.sent !== undefined)
    )
    const lastReading = latest ?? (limit && points.findLast((point) => point[limit] !== undefined))
    const events = key === "memory" ? points.filter((point) => point.oom || point.restart) : []
    const gradient = `${syncId}-${key}`
    return (
      <section
        key={key}
        aria-label={title}
        className="@container flex h-72 min-w-0 flex-col gap-3 rounded-xl border bg-card p-4 shadow-xs"
      >
        <header className="flex items-center gap-2 whitespace-nowrap">
          <Icon className="hidden size-4 text-muted-foreground @xs:block" />
          <h3 className="mr-auto text-sm font-medium">{metric.heading ?? title}</h3>
          {events.length > 0 && <Events events={events} />}
          {lastReading && (
            <span className="text-xs text-muted-foreground tabular-nums">
              {timestamp(lastReading)}
            </span>
          )}
        </header>
        {latest ? (
          <div className="flex h-8 items-center gap-2 tabular-nums">
            {network ? (
              <>
                <div className="flex-1">
                  <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
                    <span className="size-2 rounded-full bg-chart-2" />
                    Received
                  </div>
                  <span className="text-sm font-semibold">{format(latest.received, metric)}</span>
                </div>
                <div className="flex-1">
                  <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
                    <span className="size-2 rounded-full bg-chart-5" />
                    Sent
                  </div>
                  <span className="text-sm font-semibold">{format(latest.sent, metric)}</span>
                </div>
              </>
            ) : (
              <>
                <span className="text-base font-semibold tracking-tight @xs:text-xl">
                  {format(latest[key], metric)}
                </span>
                {limit && latest[limit] !== undefined && (
                  <span className="text-xs whitespace-nowrap text-muted-foreground @xs:text-sm">
                    / {format(latest[limit], metric)}
                  </span>
                )}
              </>
            )}
          </div>
        ) : (
          <p className="m-auto max-w-60 text-center text-sm text-muted-foreground">
            {key === "disk"
              ? "No volume statistics available for this period."
              : "No samples for this period"}
            {limit && lastReading && (
              <span className="mt-1 block">
                {limit === "capacity" ? "Capacity" : "Limit"} {format(lastReading[limit], metric)}
              </span>
            )}
          </p>
        )}
        {latest && (
          <ChartContainer className="min-h-0 w-full flex-1" resizeDebounce={100}>
            <ComposedChart data={points} syncId={syncId} margin={{ left: 0, right: 16, top: 8 }}>
              <defs>
                <linearGradient id={gradient} x1="0" x2="0" y1="0" y2="1">
                  <stop offset="0%" stopColor={color} stopOpacity={0.25} />
                  <stop offset="100%" stopColor={color} stopOpacity={0.02} />
                </linearGradient>
              </defs>
              <CartesianGrid stroke="var(--border)" vertical={false} strokeDasharray="3 4" />
              <XAxis
                {...axis}
                dataKey="at"
                interval="preserveStartEnd"
                ticks={ticks}
                minTickGap={20}
                tickFormatter={(at) => dayjs.unix(at).format("HH:mm")}
              />
              <YAxis {...axis} width={76} tickFormatter={(value) => format(value, metric, true)} />
              <ChartTooltip
                isAnimationActive={false}
                filterNull={false}
                content={({ label: at }) => {
                  const point = at === undefined ? undefined : byTime.get(at)
                  return point && <ReadingTooltip point={point} metric={metric} />
                }}
              />
              {limit && (
                <Line
                  dataKey={limit}
                  stroke="var(--muted-foreground)"
                  strokeDasharray="5 4"
                  type="stepAfter"
                  isAnimationActive={false}
                  dot={false}
                  activeDot={false}
                />
              )}
              <Area
                dataKey={key}
                fill={`url(#${gradient})`}
                stroke={color}
                strokeWidth={2}
                isAnimationActive={false}
                type={key === "disk" ? "stepAfter" : "linear"}
              />
              {network && (
                <Line
                  dataKey="sent"
                  stroke="var(--chart-5)"
                  strokeWidth={2}
                  dot={false}
                  isAnimationActive={false}
                />
              )}
              {isolatedSamples(points, key, color)}
              {limit && isolatedSamples(points, limit, "var(--muted-foreground)")}
              {network && isolatedSamples(points, "sent", "var(--chart-5)")}
              {events.map((point) => (
                <ReferenceLine
                  key={point.at}
                  x={point.at}
                  stroke={point.oom ? "var(--destructive)" : "var(--muted-foreground)"}
                  strokeDasharray="3 3"
                />
              ))}
            </ComposedChart>
          </ChartContainer>
        )}
      </section>
    )
  })
})
