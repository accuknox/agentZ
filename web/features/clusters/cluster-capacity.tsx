import { Bot, Cpu, MemoryStick, SquareTerminal, type LucideIcon } from "lucide-react"
import { Progress } from "@/components/interior/progress-bar"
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
        <div className="border-b">
          <Table pageGutters aria-label="Workflow step capacity" className="w-full tabular-nums">
            <TableHeader>
              <TableRow>
                <TableHead>Resource</TableHead>
                <TableHead className="text-right">Reserved</TableHead>
                <TableHead className="text-right">Limit</TableHead>
                <TableHead className="text-right @lg:w-2/5 @lg:text-left">Allocation</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody className="metrics-palette">
              <Resource
                label="CPU"
                icon={Cpu}
                color="text-chart-2"
                usage={steps.cpu}
                connected={connected}
              />
              <Resource
                label="Memory"
                icon={MemoryStick}
                color="text-chart-4"
                usage={steps.memory}
                connected={connected}
                memory
              />
              <Resource
                label="Sub-agents"
                icon={Bot}
                color="text-chart-1"
                usage={steps.subagents}
                connected={connected}
              />
              <Resource
                label="Scripts"
                icon={SquareTerminal}
                color="text-chart-5"
                usage={steps.scripts}
                connected={connected}
              />
            </TableBody>
          </Table>
        </div>
      </div>
    </section>
  )
}

function Resource({
  label,
  icon: Icon,
  color,
  usage: { used, limit },
  connected,
  memory,
}: {
  label: string
  icon: LucideIcon
  color: string
  usage: ClusterUsage
  connected: boolean
  memory?: boolean
}) {
  function format(value: number) {
    if (!memory) return number.format(value)
    const reading = formatBinary(value, number)
    return reading.number + " " + reading.unit
  }
  const full = connected && used >= limit
  return (
    <TableRow>
      <TableCell className="font-medium">
        <span className="flex items-center gap-1.5">
          <Icon
            aria-hidden
            className={cn("size-4 shrink-0", connected ? color : "text-muted-foreground")}
          />
          {label}
        </span>
      </TableCell>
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
