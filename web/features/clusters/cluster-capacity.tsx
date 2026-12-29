import { Bot, Cpu, MemoryStick, SquareTerminal, type LucideIcon } from "lucide-react"
import { Progress } from "@/components/interior/progress-bar"
import { Skeleton } from "@/components/ui/skeleton"
import { ClusterLimits } from "@/components/cluster-limits"
import { SegmentedMeter } from "@/components/interior/segmented-meter"
import { formatBinary } from "@/lib/format"
import {
  RelativeDateTime,
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table"
import type { ClusterCapacity as Capacity, ClusterUsage } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"

const number = new Intl.NumberFormat("en", { maximumFractionDigits: 3 })

export function ClusterCapacity({
  capacity,
  connected,
}: {
  capacity?: Capacity
  connected: boolean
}) {
  if (!capacity)
    return (
      <section className="border-t px-4 py-5 md:px-6">
        <h2 className="text-lg font-medium">Capacity</h2>
        <p className="text-sm text-muted-foreground">Not reported yet</p>
      </section>
    )
  const { agents, steps, exhausted } = capacity
  const free = Math.max(0, agents.limit - agents.allocated)
  const slots = [
    { label: "Awake", value: agents.awake, colorClass: connected ? "bg-primary" : "bg-foreground" },
    {
      label: "Other allocated",
      value: agents.allocated - agents.awake,
      colorClass: connected ? "bg-chart-4" : "bg-muted-foreground dark:bg-foreground/50",
    },
    { label: "Free", value: free, colorClass: "bg-foreground/15" },
  ]
  return (
    <section aria-labelledby="cluster-capacity" className="flex flex-col gap-5 border-t py-5">
      <header className="flex flex-wrap items-center justify-between gap-2 px-4 md:px-6">
        <h2 className="text-lg font-medium" id="cluster-capacity">
          Capacity
        </h2>
        <span className="text-xs text-muted-foreground">
          {connected ? "Updated" : "Last confirmed"}{" "}
          <RelativeDateTime value={capacity.observed_at} />
        </span>
      </header>
      <ClusterLimits
        exhausted={exhausted}
        title={connected ? "Limits reached" : "Limits reached at last report"}
      />
      <div className="space-y-3 px-4 text-sm tabular-nums md:px-6">
        <div className="flex items-baseline justify-between gap-2">
          <h3 className="font-medium">Agent slots</h3>
          <span className="text-muted-foreground">
            <strong className="font-semibold text-foreground">
              {number.format(agents.allocated)}
            </strong>{" "}
            of {number.format(agents.limit)} allocated
          </span>
        </div>
        <SegmentedMeter segments={slots} format={number.format} />
      </div>
      <div className="space-y-3 pt-2">
        <div className="flex flex-wrap items-baseline justify-between gap-2 px-4 text-sm md:px-6">
          <h3 className="font-medium">Workflow steps</h3>
          <span className="text-muted-foreground tabular-nums">
            <strong className="font-semibold text-foreground">
              {number.format(steps.running)}
            </strong>{" "}
            running ·{" "}
            <strong className="font-semibold text-foreground">{number.format(steps.queued)}</strong>{" "}
            queued
          </span>
        </div>
        <StepCapacityTable steps={steps} connected={connected} />
      </div>
    </section>
  )
}

export function ClusterCapacitySkeleton() {
  return (
    <div className="flex flex-col gap-5 border-t py-5">
      <div className="flex h-7 items-center justify-between gap-2 px-4 md:px-6">
        <Skeleton className="h-5 w-20" />
        <Skeleton className="h-3 w-32" />
      </div>
      <div className="space-y-3 px-4 md:px-6">
        <div className="flex h-5 items-center justify-between gap-2">
          <Skeleton className="h-3.5 w-20" />
          <Skeleton className="h-3.5 w-28" />
        </div>
        <Skeleton className="h-1.5 rounded-full" />
        <Skeleton className="h-4 w-64 max-w-full" />
      </div>
      <div className="space-y-3 pt-2">
        <div className="flex h-5 items-center justify-between gap-2 px-4 md:px-6">
          <Skeleton className="h-3.5 w-28" />
          <Skeleton className="h-3.5 w-36" />
        </div>
        <StepCapacityTable connected={false} />
      </div>
    </div>
  )
}

function StepCapacityTable({
  steps,
  connected,
}: {
  steps?: Capacity["steps"]
  connected: boolean
}) {
  return (
    <div className="border-b">
      <Table pageGutters aria-label="Workflow step capacity" className="w-full tabular-nums">
        <TableHeader>
          <TableRow>
            <TableHead className="w-1/3 @lg:w-auto">Resource</TableHead>
            <TableHead className="w-2/9 text-right @lg:w-1/6">Reserved</TableHead>
            <TableHead className="w-1/5 text-right @lg:w-1/6">Limit</TableHead>
            <TableHead className="text-right @lg:w-2/5 @lg:text-left">Allocation</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody className="metrics-palette">
          {(
            [
              ["CPU", Cpu, "text-chart-2", steps?.cpu],
              ["Memory", MemoryStick, "text-chart-4", steps?.memory],
              ["Sub-agents", Bot, "text-chart-1", steps?.subagents],
              ["Scripts", SquareTerminal, "text-chart-5", steps?.scripts],
            ] as const
          ).map(([label, icon, color, usage]) => (
            <Resource
              key={label}
              label={label}
              icon={icon}
              color={color}
              usage={usage}
              connected={connected}
            />
          ))}
        </TableBody>
      </Table>
    </div>
  )
}

function Resource({
  label,
  icon: Icon,
  color,
  usage,
  connected,
}: {
  label: string
  icon: LucideIcon
  color: string
  usage?: ClusterUsage
  connected: boolean
}) {
  const resource = (
    <TableCell className="font-medium">
      <span className="flex items-center gap-1.5">
        <Icon
          aria-hidden
          className={cn("size-4 shrink-0", connected ? color : "text-muted-foreground")}
        />
        {label}
      </span>
    </TableCell>
  )
  if (!usage)
    return (
      <TableRow>
        {resource}
        <TableCell>
          <Skeleton className="ml-auto h-4 w-12" />
        </TableCell>
        <TableCell>
          <Skeleton className="ml-auto h-4 w-10" />
        </TableCell>
        <TableCell>
          <Skeleton className="ml-auto h-4 w-10 @lg:w-full" />
        </TableCell>
      </TableRow>
    )
  const { used, limit } = usage
  function format(value: number) {
    if (label !== "Memory") return number.format(value)
    const reading = formatBinary(value, number)
    return reading.number + " " + reading.unit
  }
  const full = connected && used >= limit
  return (
    <TableRow>
      {resource}
      <TableCell className="text-right">{format(used)}</TableCell>
      <TableCell className="text-right text-muted-foreground">
        {limit ? format(limit) : "Off"}
      </TableCell>
      <TableCell className="text-right">
        {limit ? (
          <div className="flex items-center justify-end gap-3">
            <Progress
              aria-label={label}
              aria-valuetext={`${format(used)} of ${format(limit)}`}
              className={cn("hidden @lg:flex", progressColor(full, connected, color))}
              value={used}
              max={Math.max(limit, used)}
            />
            <span
              className={cn(
                "min-w-10 text-right text-xs",
                full && "font-medium text-warning-foreground"
              )}
            >
              {Math.round((used / limit) * 100)}%
            </span>
          </div>
        ) : null}
      </TableCell>
    </TableRow>
  )
}

export function progressColor(full: boolean, connected = true, color?: string) {
  if (!connected) return "h-1.5 [&>[data-slot=progress-indicator]]:bg-muted-foreground"
  if (full) return "h-1.5 [&>[data-slot=progress-indicator]]:bg-warning-foreground"
  return cn("h-1.5", color && [color, "[&>[data-slot=progress-indicator]]:bg-current"])
}
