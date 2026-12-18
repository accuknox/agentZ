import { memo, useId, useMemo, useState, type MouseEvent } from "react"
import {
  ArrowDownToLine,
  ArrowUpFromLine,
  Cpu,
  HardDrive,
  MemoryStick,
  OctagonAlert,
  Pin,
  X,
} from "lucide-react"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { dayjs } from "@/lib/format"
import type { AgentComputePoint as Point } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"

const metrics = [
  {
    title: "CPU",
    icon: Cpu,
    key: "cpu",
    limit: "cpu_limit",
    label: "Average",
    color: "var(--chart-2)",
  },
  {
    title: "Memory",
    icon: MemoryStick,
    key: "memory",
    limit: "memory_limit",
    label: "Peak",
    color: "var(--chart-4)",
  },
  {
    title: "Disk",
    icon: HardDrive,
    key: "disk",
    limit: "capacity",
    label: "Used",
    color: "var(--chart-3)",
  },
  {
    title: "Inbound",
    icon: ArrowDownToLine,
    key: "received",
    limit: null,
    label: "Received",
    color: "var(--chart-1)",
  },
  {
    title: "Outbound",
    icon: ArrowUpFromLine,
    key: "sent",
    limit: null,
    label: "Sent",
    color: "var(--chart-5)",
  },
] as const
type Metric = (typeof metrics)[number]

const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"]
const reading = new Intl.NumberFormat("en", { maximumSignificantDigits: 4, useGrouping: false })
const percent = new Intl.NumberFormat("en", { style: "percent", maximumSignificantDigits: 3 })

function format(value: number | undefined, metric: Metric) {
  if (value === undefined) return { number: "—", unit: "" }
  let index = 0
  while (metric.key !== "cpu" && value >= 1024 && index < units.length - 1) {
    value /= 1024
    index++
  }
  const number = value > 0 && value < 0.001 ? value.toExponential(2) : reading.format(value)
  const unit =
    metric.key === "cpu"
      ? value === 1
        ? "core"
        : "cores"
      : `${units[index]}${metric.limit ? "" : "/s"}`
  return { number, unit }
}

function timestamp(point: Point) {
  return dayjs.unix(point.at).format("MMM D, HH:mm:ss")
}

function eventLabel(point: Point) {
  return [point.restart && "Restart", point.oom && "Out of memory"].filter(Boolean).join(" · ")
}

function Events({ events, pin }: { events: Point[]; pin: (at: number) => void }) {
  const [open, setOpen] = useState(false)
  const first = events[0]
  if (!first) return null
  const label = events.length === 1 ? "1 event" : `${events.length} events`
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        aria-label={label}
        className="flex h-7 items-center gap-1.5 rounded-md bg-amber-500/10 px-2 text-amber-800 hover:bg-amber-500/20 dark:text-amber-300"
      >
        <OctagonAlert className="size-3.5" />
        {events.length === 1 ? (
          <>
            <span className="hidden @lg:inline">
              {eventLabel(first)} · {dayjs.unix(first.at).format("HH:mm:ss")}
            </span>
            <span className="@lg:hidden">{label}</span>
          </>
        ) : (
          label
        )}
      </PopoverTrigger>
      <PopoverContent
        aria-label="Agent events"
        align="end"
        className="max-h-64 max-w-[90vw] gap-0 overflow-auto p-1"
      >
        {events.map((point) => (
          <button
            key={point.at}
            className="flex flex-col gap-0.5 rounded-md p-2 text-left hover:bg-muted"
            onClick={() => {
              pin(point.at)
              setOpen(false)
            }}
          >
            <span className="text-xs text-muted-foreground">{timestamp(point)}</span>
            {eventLabel(point)}
          </button>
        ))}
      </PopoverContent>
    </Popover>
  )
}

function series(points: Point[], metric: Metric) {
  const { key, limit } = metric
  let peak: number | undefined
  let ceiling = 0
  for (const point of points) {
    const value = point[key]
    if (value !== undefined) peak = Math.max(peak ?? 0, value)
    if (limit) ceiling = Math.max(ceiling, point[limit] ?? 0)
  }
  return { metric, peak, top: Math.max(ceiling, peak ?? 0) || 1 }
}

// The API returns evenly spaced buckets. Start a new path after each missing interval.
const Trace = memo(function Trace({
  points,
  metric,
  top,
}: {
  points: Point[]
  metric: Metric
  top: number
}) {
  const gradient = useId()
  let line = ""
  let fill = ""
  let dots = ""
  let segment = ""
  let start = 0
  points.forEach((point, i) => {
    const value = point[metric.key]
    if (value === undefined) return
    const y = 100 * (1 - value / top)
    const end = points[i + 1]?.[metric.key] === undefined
    if (!segment) {
      // A round cap on a zero-length stroke marks a lone sample without stretching it.
      if (end) {
        dots += `M${i} ${y}h0`
        return
      }
      start = i
      segment = `M${i} ${y}`
    } else {
      segment += metric.key === "disk" ? `H${i}V${y}` : `L${i} ${y}`
    }
    if (end) {
      line += segment
      fill += `${segment}V100H${start}Z`
      segment = ""
    }
  })
  return (
    <svg
      aria-hidden
      className="absolute inset-0 size-full overflow-visible bg-[linear-gradient(to_right,var(--border)_1px,transparent_1px)] bg-size-[16.6667%_100%]"
      viewBox={`0 0 ${points.length - 1} 100`}
      preserveAspectRatio="none"
    >
      <defs>
        <linearGradient id={gradient} x2="0" y2="100%">
          <stop stopColor="currentColor" stopOpacity=".23" />
          <stop offset="1" stopColor="currentColor" stopOpacity=".015" />
        </linearGradient>
      </defs>
      <path d={fill} fill={`url(#${gradient})`} />
      <path
        d={line}
        fill="none"
        stroke="currentColor"
        strokeWidth="2"
        strokeLinejoin="round"
        strokeLinecap="round"
        vectorEffect="non-scaling-stroke"
      />
      {dots && (
        <path
          d={dots}
          stroke="currentColor"
          strokeWidth="6"
          strokeLinecap="round"
          vectorEffect="non-scaling-stroke"
        />
      )}
    </svg>
  )
})

function MetricRow({
  points,
  cursor,
  row,
}: {
  points: Point[]
  cursor: { point: Point; x: string; date: string; inspecting: boolean; flip: boolean }
  row: ReturnType<typeof series>
}) {
  const { metric, peak, top } = row
  const { point, x, date, inspecting, flip } = cursor
  const { key, title, icon: Icon, color, limit } = metric
  const value = point[key]
  const ceiling = limit ? point[limit] : peak
  const label = limit === "capacity" ? "Capacity" : limit ? "Limit" : "Peak"
  const { number, unit } = format(value, metric)
  const reference = format(ceiling, metric)
  const ratio =
    limit && ceiling && value !== undefined ? percent.format(value / ceiling) : undefined
  return (
    <section
      aria-label={title}
      className="col-span-full grid h-[98px] grid-cols-subgrid items-center border-b"
    >
      <div>
        <h3 className="flex items-center gap-2 text-[13px] font-medium">
          <Icon size={16} color={color} />
          {title}
        </h3>
        <div className="mt-1 text-lg leading-tight font-semibold tracking-tight @lg:text-2xl">
          <span
            className={cn(
              "inline-block",
              value !== 0 && (key === "cpu" ? "min-w-[5.25ch]" : "min-w-[4.25ch]")
            )}
          >
            {number}
          </span>{" "}
          <span className="text-xs font-normal tracking-normal text-muted-foreground">{unit}</span>
        </div>
        <div className="text-[11px] leading-4 text-muted-foreground @lg:hidden">
          {label} {reference.number} {reference.unit}
          {inspecting && ratio && ` · ${ratio}`}
        </div>
      </div>
      <div className="[container-type:size] relative h-[70px]" style={{ color }}>
        {peak === undefined ? (
          <p className="grid h-full place-items-center text-center text-xs text-muted-foreground">
            {key === "disk"
              ? "No volume statistics available for this period."
              : "No samples for this period"}
          </p>
        ) : (
          <>
            <Trace points={points} metric={metric} top={top} />
            {value !== undefined && (
              <span
                className="absolute top-0 left-0 size-2.5 -translate-1/2 rounded-full border-2 border-background bg-current shadow-xs"
                style={{ transform: `translate(${x},${100 * (1 - value / top)}cqh)` }}
              />
            )}
            {inspecting && (
              <div
                role="tooltip"
                className={cn(
                  "absolute top-1/2 z-10 hidden -translate-y-1/2 rounded-md border bg-popover px-2 py-1 text-xs whitespace-nowrap text-popover-foreground shadow-sm @min-[16.5rem]:block",
                  flip ? "-translate-x-[calc(100%+0.75rem)]" : "translate-x-3"
                )}
                style={{ transform: `translateX(${x})` }}
              >
                <span className="sr-only">{date} </span>
                {metric.label}{" "}
                <strong>
                  {number} {unit}
                </strong>
                {ratio && (
                  <div className="text-muted-foreground">
                    {ratio} of {label.toLowerCase()}
                  </div>
                )}
                {key === "memory" && (point.restart || point.oom) && (
                  <div className="text-destructive">{eventLabel(point)}</div>
                )}
              </div>
            )}
          </>
        )}
      </div>
      <div className="hidden text-right text-sm font-medium @lg:block">
        <div className="mb-1 text-xs font-normal text-muted-foreground">{label}</div>
        {reference.number} {reference.unit}
      </div>
    </section>
  )
}

function locationInPlot(e: MouseEvent<HTMLDivElement>, last: number) {
  const box = e.currentTarget.getBoundingClientRect()
  return Math.max(0, Math.min(last, Math.round(((e.clientX - box.left) / box.width) * last)))
}

export default memo(function ComputeCharts({ points }: { points: Point[] }) {
  const [hover, setHover] = useState<number>()
  const [pinnedAt, pin] = useState<number>()
  const rows = useMemo(() => metrics.map((metric) => series(points, metric)), [points])
  const events = useMemo(() => points.filter((p) => p.oom || p.restart), [points])
  const last = points.length - 1
  const latest = useMemo(
    () => points.findLastIndex((p) => metrics.some((m) => p[m.key] !== undefined)),
    [points]
  )
  const first = points[0]
  if (!first) return <p>No samples for this period</p>
  // Longer ranges slide by less than one bucket on refresh.
  const pinned =
    pinnedAt === undefined || pinnedAt < first.at ? -1 : points.findIndex((p) => p.at >= pinnedAt)
  const active = pinned >= 0 ? pinned : hover
  const index = active ?? (latest >= 0 ? latest : last)
  const point = points[index]!
  const date = timestamp(point)
  const x = `${(index / last) * 100}cqw`
  const cursor = { point, x, date, inspecting: active !== undefined, flip: index > last / 2 }
  function reset() {
    pin(undefined)
    setHover(undefined)
  }

  return (
    <div className="metrics-palette tabular-nums">
      <div className="flex h-11 items-start justify-between gap-1 border-b text-xs">
        <div className="flex h-7 items-center gap-2">
          <span className="grid size-3.5 place-items-center">
            {pinned >= 0 ? (
              <Pin className="size-3.5" />
            ) : (
              latest >= 0 && (
                <span
                  className={cn(
                    "size-2 rounded-full bg-chart-4 ring-3 ring-chart-4/15",
                    active !== undefined && "bg-chart-2 ring-chart-2/15"
                  )}
                />
              )
            )}
          </span>
          <span className="hidden min-w-11 text-muted-foreground @sm:inline">
            {pinned >= 0
              ? "Pinned"
              : active !== undefined
                ? "Reading"
                : latest >= 0
                  ? "Latest"
                  : "Window end"}
          </span>
          <time className="font-medium">{date}</time>
          {pinned >= 0 && (
            <button
              aria-label="Return to latest reading"
              onClick={reset}
              className="rounded p-1 hover:bg-muted"
            >
              <X className="size-3.5" />
            </button>
          )}
        </div>
        <Events events={events} pin={pin} />
      </div>
      <div className="relative grid grid-cols-[7rem_minmax(0,1fr)] pr-4 @lg:grid-cols-[clamp(137px,18%,190px)_minmax(0,1fr)_clamp(110px,14%,155px)] @lg:pr-0">
        {rows.map((row) => (
          <MetricRow key={row.metric.key} row={row} points={points} cursor={cursor} />
        ))}
        <div
          role="slider"
          aria-label="Inspect resource usage"
          tabIndex={0}
          aria-valuemin={0}
          aria-valuemax={last}
          aria-valuenow={index}
          aria-valuetext={date}
          className="@container absolute inset-0 bottom-7 z-20 col-start-2 col-end-3 cursor-crosshair touch-pan-y focus-visible:ring-2 focus-visible:ring-ring"
          onPointerMove={(e) => {
            if (pinned < 0) setHover(locationInPlot(e, last))
          }}
          onPointerLeave={() => setHover(undefined)}
          onClick={(e) => {
            const i = locationInPlot(e, last)
            setHover(undefined)
            pin(i === pinned ? undefined : points[i]?.at)
          }}
          onKeyDown={(e) => {
            const positions: Record<string, number> = {
              ArrowLeft: index - 1,
              ArrowDown: index - 1,
              ArrowRight: index + 1,
              ArrowUp: index + 1,
              Home: 0,
              End: last,
            }
            const next = positions[e.key]
            if (e.key === "Escape") reset()
            if (next === undefined) return
            e.preventDefault()
            pin(points[Math.max(0, Math.min(last, next))]?.at)
          }}
        >
          {events.map((event) => (
            <span
              key={event.at}
              className="absolute inset-y-0 border-l border-dashed border-chart-3"
              style={{
                left: `${((event.at - first.at) / (points[last]!.at - first.at)) * 100}%`,
              }}
            />
          ))}
          <span
            className="absolute inset-y-0 border-l border-dashed border-muted-foreground/60"
            style={{ transform: `translateX(${x})` }}
          />
        </div>
        <div className="col-start-2 flex h-7 justify-between pt-3 text-[11px] text-muted-foreground">
          {Array.from({ length: 7 }, (_, i) => (
            <span key={i} className="relative flex w-0 justify-center even:hidden @2xl:even:flex">
              {dayjs.unix(points[Math.round((last * i) / 6)]!.at).format("HH:mm")}
            </span>
          ))}
        </div>
      </div>
    </div>
  )
})
