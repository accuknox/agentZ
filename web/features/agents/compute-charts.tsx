import { memo, useId, useMemo, useState, type MouseEvent } from "react"
import {
  ArrowDownToLine,
  ArrowUpFromLine,
  Cpu,
  HardDrive,
  MemoryStick,
  OctagonAlert,
  PinOff,
} from "lucide-react"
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
type MetricKey = Metric["key"]

const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"]
const reading = new Intl.NumberFormat("en", { maximumSignificantDigits: 4, useGrouping: false })
const axis = new Intl.NumberFormat("en", { maximumSignificantDigits: 3, useGrouping: false })
const percent = new Intl.NumberFormat("en", { style: "percent", maximumSignificantDigits: 3 })

function format(value: number | undefined, metric: Metric, formatter = reading) {
  if (value === undefined) return { number: "—", unit: "" }
  let index = 0
  while (metric.key !== "cpu" && value >= 1024 && index < units.length - 1) {
    value /= 1024
    index++
  }
  const number = value > 0 && value < 0.001 ? "~0" : formatter.format(value)
  if (metric.key === "cpu") return { number, unit: value === 1 ? "core" : "cores" }
  return { number, unit: metric.limit ? units[index] : `${units[index]}/s` }
}

function timestamp(point: Point) {
  return dayjs.unix(point.at).format("MMM D, HH:mm:ss")
}

function sleepBaseline(point: Point | undefined, key: MetricKey) {
  return (
    point?.sleeping && key !== "disk" && !point.restart && !point.oom && point[key] === undefined
  )
}

function chartValue(point: Point | undefined, key: MetricKey) {
  return sleepBaseline(point, key) ? 0 : point?.[key]
}

function timeline(points: Point[]) {
  const events: { at: number; index: number; label: string }[] = []
  let latest = points.length - 1
  let sleep = ""
  let sleepStart: number | undefined
  let lines = ""
  let after: string | undefined
  const reasons = points.map((point, index) => {
    const running =
      point.cpu !== undefined ||
      point.memory !== undefined ||
      point.received !== undefined ||
      point.sent !== undefined
    if (running || point.sleeping) latest = index
    const asleep = point.sleeping && !running && !point.oom && !point.restart
    if (asleep) sleepStart ??= index - 0.5
    if (sleepStart !== undefined && (!asleep || index === points.length - 1)) {
      const end = asleep ? index + 0.5 : index - 0.5
      sleep += `M${sleepStart} 0H${end}V1H${sleepStart}Z`
      sleepStart = undefined
    }
    if (point.oom || point.restart) {
      const label = point.oom ? "OOM killed" : "Restarted"
      events.push({ at: point.at, index, label: `${label} at ${timestamp(point)}` })
      lines += `M${index} 0v1`
      after = point.oom ? "After OOM kill" : "After restart"
      return label
    }
    if (point.sleeping || running) after = undefined
    if (asleep) return "Sleeping"
    return point.sleeping ? "Sleep transition" : after
  })
  const times = Array.from({ length: 7 }, (_, i) => {
    const point = points[Math.round(((points.length - 1) * i) / 6)]
    return point && dayjs.unix(point.at).format("HH:mm")
  })
  const markers = (
    <svg
      aria-hidden
      className="absolute inset-0 size-full"
      viewBox={`0 0 ${points.length - 1} 1`}
      preserveAspectRatio="none"
    >
      <path d={sleep} className="fill-muted-foreground/10" />
      <path
        d={lines}
        className="stroke-amber-500"
        strokeDasharray="3 2"
        vectorEffect="non-scaling-stroke"
      />
    </svg>
  )
  return { reasons, events, markers, latest, times }
}

function series(points: Point[], metric: Metric) {
  const { key, limit } = metric
  let peak: number | undefined
  let ceiling = 0
  for (const point of points) {
    const value = chartValue(point, key)
    if (value !== undefined) peak = Math.max(peak ?? 0, value)
    if (limit) ceiling = Math.max(ceiling, point[limit] ?? 0)
  }
  const maximum = Math.max(ceiling, peak ?? 0) || 1
  const top = limit ? maximum : 2 ** Math.ceil(Math.log2(maximum))
  const ticks = [top, top / 2, 0].map((value) => {
    if (value && !ceiling && !peak) return ""
    const { number, unit } = format(value, metric, axis)
    return value ? `${number} ${unit}` : "0"
  })
  const trace = peak === undefined ? undefined : tracePaths(points, key, top)
  return { metric, peak, top, ticks, trace }
}

function measuredY(point: Point | undefined, key: MetricKey, top: number) {
  if (!point || point.sleeping || point.restart || point.oom) return
  const value = point[key]
  return value === undefined ? undefined : 100 * (1 - value / top)
}

// Equally spaced buckets give PCHIP a harmonic mean inside a run and a one-sided slope at its ends.
function pchipSlope(delta: number, adjacent: number | undefined, opposite: number | undefined) {
  if (adjacent !== undefined) {
    return delta * adjacent <= 0 ? 0 : (2 * delta * adjacent) / (delta + adjacent)
  }
  if (opposite === undefined) return delta
  const slope = (3 * delta - opposite) / 2
  if (slope * delta <= 0) return 0
  return Math.sign(delta) * Math.min(Math.abs(slope), 3 * Math.abs(delta))
}

function pchipTo(points: Point[], key: MetricKey, i: number, y: number, top: number) {
  const x = i - 1
  const from = measuredY(points[x], key, top)
  if (from === undefined || from === y) return `L${i} ${y}`
  const before = measuredY(points[x - 1], key, top)
  const after = measuredY(points[i + 1], key, top)
  const left = before === undefined ? undefined : from - before
  const right = after === undefined ? undefined : after - y
  const delta = y - from
  const start = pchipSlope(delta, left, right)
  const end = pchipSlope(delta, right, left)
  if (start === delta && end === delta) return `L${i} ${y}`

  // Keep compact SVG controls inside the measured range even after rounding.
  const low = Math.min(from, y)
  const high = Math.max(from, y)
  const first = Math.max(low, Math.min(high, Math.round((from + start / 3) * 1000) / 1000))
  const second = Math.max(low, Math.min(high, Math.round((y - end / 3) * 1000) / 1000))
  return `C${x}.333 ${first} ${x}.667 ${second} ${i} ${y}`
}

function tracePaths(points: Point[], key: MetricKey, top: number) {
  const rate = key === "cpu" || key === "received" || key === "sent"
  // Memory needs one scrape, while a rate needs two. Never bridge a missing scrape interval.
  const scraped = (point: Point) => point.memory !== undefined || sleepBaseline(point, key)
  const hints: (number | "Sleep time unknown" | "Wake time unknown")[] = []
  let line = ""
  let fill = ""
  let dots = ""
  let segment = ""
  let start = 0
  let previous = -1
  for (let i = 0; i < points.length; i++) {
    const point = points[i]!
    const interrupted = point.restart || point.oom
    const asleep = sleepBaseline(point, key)
    const value = chartValue(point, key)
    if (value === undefined) {
      if (interrupted) previous = -1
      continue
    }
    const y = 100 * (1 - value / top)
    const x = asleep ? Math.max(0, i - 0.5) : i
    if (!segment && previous >= 0 && !interrupted) {
      const previousValue = chartValue(points[previous], key)!
      const wasAsleep = sleepBaseline(points[previous], key)
      const previousY = 100 * (1 - previousValue / top)
      const bridge =
        rate &&
        !(wasAsleep && asleep) &&
        point.at - points[previous + 1]!.at <= 60 &&
        points.slice(previous, i + 1).every(scraped)
      if (bridge) {
        // Interpolate to the edge of the shaded sleep interval, keeping its full width at zero.
        const fromX = wasAsleep ? previous + 0.5 : previous
        const span = `M${fromX} ${previousY}L${x} ${y}`
        line += span
        fill += `${span}V100H${fromX}Z`
        for (let j = previous + 1; j < i; j++) {
          hints[j] = previousValue + (value - previousValue) * ((j - fromX) / (x - fromX))
        }
      } else if (asleep && previousY < 100) {
        line += `M${previous} ${previousY}V100`
        hints[previous] = "Sleep time unknown"
      } else if (wasAsleep && value > 0) {
        line += `M${i} ${y}V100`
        hints[i] = "Wake time unknown"
      }
    }

    // Draw the full width of a sleeping run, even when it spans a single bucket.
    if (asleep) {
      while (sleepBaseline(points[i + 1], key)) i++
    }
    const end = chartValue(points[i + 1], key) === undefined
    if (end) previous = interrupted ? -1 : i
    if (!segment) {
      if (end && !asleep) {
        dots += `M${i} ${y}h0`
        continue
      }
      start = x
      segment = `M${x} ${y}`
    } else if (key === "disk") {
      segment += `H${x}V${y}`
    } else if (point.sleeping || interrupted) {
      segment += `L${x} ${y}`
    } else {
      segment += pchipTo(points, key, i, y, top)
    }
    if (asleep) segment += `H${Math.min(points.length - 1, i + 0.5)}`
    if (end) {
      line += segment
      fill += `${segment}V100H${start}Z`
      segment = ""
    }
  }
  return { last: points.length - 1, line, fill, dots, hints }
}

const Trace = memo(function Trace({ trace }: { trace: ReturnType<typeof tracePaths> }) {
  const gradient = useId()
  const { last, line, fill, dots } = trace
  return (
    <svg
      aria-hidden
      className="absolute inset-0 size-full overflow-visible bg-[linear-gradient(to_right,var(--border)_1px,transparent_1px)] bg-size-[16.6667%_100%]"
      viewBox={`0 0 ${last} 100`}
      preserveAspectRatio="none"
    >
      <defs>
        <linearGradient id={gradient} x2="0" y2="100%">
          <stop stopColor="currentColor" stopOpacity=".23" />
          <stop offset="1" stopColor="currentColor" stopOpacity=".015" />
        </linearGradient>
      </defs>
      <path
        d={`M0 0H${last}M0 50H${last}M0 100H${last}`}
        stroke="var(--border)"
        vectorEffect="non-scaling-stroke"
      />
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
  cursor,
  row,
  markers,
}: {
  cursor: {
    point: Point
    index: number
    x: string
    date: string
    inspecting: boolean
    flip: boolean
    reason?: string
    lane: MetricKey
  }
  row: ReturnType<typeof series>
  markers: React.ReactNode
}) {
  const { metric, peak, top, ticks, trace } = row
  const { point, x, date, inspecting, flip, lane, reason } = cursor
  const { key, title, icon: Icon, color, limit } = metric
  const hint = trace?.hints[cursor.index]
  const estimated = typeof hint === "number"
  const value = estimated ? hint : chartValue(point, key)
  const ceiling = limit ? point[limit] : peak
  const { number, unit } = format(value, metric)
  const reference = format(ceiling, metric)
  const ratio =
    limit && ceiling && value !== undefined ? percent.format(value / ceiling) : undefined
  let note: string | undefined = estimated ? "Estimated" : hint
  if (!note && lane === key) note = reason ?? (value === undefined ? "No sample" : undefined)
  return (
    <section
      aria-label={title}
      className="col-span-full -mx-4 grid h-32 grid-cols-subgrid items-center border-b px-4 pb-3 md:-mx-6 md:px-6 @lg:h-[108px] @lg:pb-0"
    >
      <div className="col-span-full flex items-center justify-between gap-1 @lg:col-span-1 @lg:block">
        <h3 className="flex items-center gap-1.5 text-[13px] font-medium">
          <Icon size={16} color={color} />
          {title}
        </h3>
        <div className="text-right text-lg leading-tight font-semibold tracking-tight @lg:mt-1 @lg:text-left @lg:text-2xl">
          {estimated && number !== "~0" && "≈"}
          {number}{" "}
          <span className="text-xs font-normal tracking-normal text-muted-foreground">
            {unit}
            {value !== undefined && ceiling !== undefined && (
              <span className="inline-block whitespace-nowrap">
                &nbsp;/ {reference.number} {reference.unit}
                {!limit && " peak"}
              </span>
            )}
            {ratio && <span className="@[40rem]:hidden"> · {ratio}</span>}
          </span>
        </div>
      </div>
      <div
        aria-hidden
        className="col-start-2 flex h-[70px] flex-col justify-between pr-2 text-right text-[10px] leading-none whitespace-nowrap text-muted-foreground @lg:pr-3 @lg:text-[11px]"
      >
        {trace &&
          ticks.map((tick, i) => (
            <span key={i} className="h-0 -translate-y-[0.5em]">
              {tick}
            </span>
          ))}
      </div>
      <div className="[container-type:size] relative h-[70px]" style={{ color }}>
        {!trace ? (
          <p className="grid h-full place-items-center text-center text-xs text-muted-foreground">
            {key === "disk"
              ? "No volume statistics available for this period."
              : "No samples for this period"}
          </p>
        ) : (
          <>
            <Trace trace={trace} />
            {value !== undefined && (
              <span
                className="absolute top-0 left-0 size-2.5 -translate-1/2 rounded-full border-2 border-background bg-current shadow-xs"
                style={{ transform: `translate(${x},${100 * (1 - value / top)}cqh)` }}
              />
            )}
          </>
        )}
        {markers}
        <span
          className="absolute inset-y-0 border-l border-dashed border-muted-foreground/60"
          style={{ transform: `translateX(${x})` }}
        />
        {inspecting && (value !== undefined || note) && (
          <div
            role="tooltip"
            className={cn(
              "absolute top-1/2 z-10 -translate-y-1/2 rounded-md border bg-popover px-2 py-1 text-xs whitespace-nowrap text-popover-foreground shadow-sm",
              note && lane === key
                ? "@max-[18rem]:left-1/2 @max-[18rem]:-translate-x-1/2 @max-[18rem]:transform-none!"
                : "hidden @min-[18rem]:block",
              flip ? "@min-[18rem]:-translate-x-[calc(100%+0.75rem)]" : "@min-[18rem]:translate-x-3"
            )}
            style={{ transform: `translateX(${x})` }}
          >
            <span className="sr-only">{date} </span>
            {note && <div className="font-medium">{note}</div>}
            {value !== undefined && (
              <div className="hidden @min-[18rem]:block">
                {metric.label}{" "}
                <strong>
                  {number} {unit}
                </strong>
                {ratio && (
                  <div className="text-muted-foreground">
                    {ratio} of {limit === "capacity" ? "capacity" : "limit"}
                  </div>
                )}
              </div>
            )}
          </div>
        )}
      </div>
    </section>
  )
}

function locationInPlot(e: MouseEvent<HTMLDivElement>, last: number) {
  const box = e.currentTarget.getBoundingClientRect()
  const x = (e.clientX - box.left) / box.width
  const y = (e.clientY - box.top) / box.height
  const index = Math.max(0, Math.min(last, Math.round(x * last)))
  const lane = metrics[Math.floor(y * metrics.length)]?.key ?? "memory"
  return { index, lane }
}

export default memo(function ComputeCharts({ points }: { points: Point[] }) {
  const [hover, setHover] = useState<number>()
  const [pinnedAt, pin] = useState<number>()
  const rows = useMemo(() => metrics.map((metric) => series(points, metric)), [points])
  const { reasons, events, markers, latest, times } = useMemo(() => timeline(points), [points])
  const [lane, setLane] = useState<MetricKey>("memory")
  const last = points.length - 1
  const first = points[0]
  if (!first) return <p>No samples for this period</p>
  // Longer ranges slide by less than one bucket on refresh.
  const pinned =
    pinnedAt === undefined || pinnedAt < first.at ? -1 : points.findIndex((p) => p.at >= pinnedAt)
  const active = pinned >= 0 ? pinned : hover
  const index = active ?? latest
  const point = points[index]!
  const date = timestamp(point)
  const x = `${(index / last) * 100}cqw`
  const reason = reasons[index]
  const cursor = {
    point,
    index,
    x,
    date,
    reason,
    lane: point.oom || point.restart ? "memory" : lane,
    inspecting: active !== undefined,
    flip: index > last / 2,
  }
  function reset() {
    pin(undefined)
    setHover(undefined)
  }

  return (
    <div className="metrics-palette tabular-nums">
      <div className="relative -mx-4 grid grid-cols-[0_4.5rem_minmax(0,1fr)_1rem] border-t px-4 md:-mx-6 md:px-6 @lg:grid-cols-[clamp(186px,24%,236px)_5.5rem_minmax(0,1fr)_1rem]">
        {rows.map((row) => (
          <MetricRow key={row.metric.key} row={row} cursor={cursor} markers={markers} />
        ))}
        <div
          role="slider"
          aria-label="Inspect resource usage"
          tabIndex={0}
          aria-valuemin={0}
          aria-valuemax={last}
          aria-valuenow={index}
          aria-valuetext={reason ? `${date}, ${reason}` : date}
          className="@container absolute inset-0 bottom-8 z-20 col-start-3 col-end-4 cursor-crosshair touch-pan-y focus-visible:ring-2 focus-visible:ring-ring"
          onPointerMove={(e) => {
            if (pinned >= 0) return
            const { index, lane } = locationInPlot(e, last)
            setHover(index)
            setLane(lane)
          }}
          onPointerLeave={() => setHover(undefined)}
          onClick={(e) => {
            const { index, lane } = locationInPlot(e, last)
            setLane(lane)
            setHover(undefined)
            pin(index === pinned ? undefined : points[index]?.at)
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
            setLane("memory")
            pin(points[Math.max(0, Math.min(last, next))]?.at)
          }}
        />
        <div className="col-span-2 flex h-8 items-end">
          {pinned >= 0 && (
            <button
              aria-label="Return to latest reading"
              onClick={reset}
              className="flex items-center gap-1 rounded px-1.5 py-1 text-xs text-muted-foreground hover:bg-muted"
            >
              <PinOff className="size-3.5" /> Unpin
            </button>
          )}
        </div>
        <div className="relative col-start-3 flex h-8 justify-between pt-3 text-[11px] text-muted-foreground">
          {events.map(({ at, label, index }) => (
            <button
              key={at}
              aria-label={label}
              className="absolute -top-3 z-30 grid size-6 -translate-x-1/2 place-items-center text-amber-600 dark:text-amber-400"
              style={{ left: `${(index / last) * 100}%` }}
              onPointerEnter={() => setHover(index)}
              onPointerLeave={() => setHover(undefined)}
              onClick={() => pin(at)}
            >
              <OctagonAlert className="size-4 bg-background" />
            </button>
          ))}
          {times.map((time, i) => (
            <span
              key={i}
              className={cn("relative flex w-0 justify-center", i % 2 !== 0 && "hidden @2xl:flex")}
            >
              {time}
            </span>
          ))}
        </div>
      </div>
    </div>
  )
})
