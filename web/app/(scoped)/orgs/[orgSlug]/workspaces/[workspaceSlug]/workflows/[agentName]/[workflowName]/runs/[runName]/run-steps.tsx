"use client"

import * as React from "react"
import { AnimatePresence, motion, useReducedMotion } from "motion/react"
import {
  BotIcon,
  ChevronRightIcon,
  RotateCcwIcon,
  SquareTerminalIcon,
  type LucideIcon,
} from "lucide-react"
import { toast } from "sonner"
import type { BatchView, StageView, StepRow } from "@/components/blocks/workflow/run-view"
import { Shimmer } from "@/components/ai-elements/shimmer"
import { Status, statuses } from "@/components/status"
import { Button } from "@/components/ui/button"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import type { Error, RunStep, StepKind, StepStatus } from "@/lib/gateway/client"
import { formatDurationSeconds } from "@/lib/format"
import { cn } from "@/lib/utils"

export type CancelBatchAction = (batchId: string) => Promise<Error | undefined>

const stepKinds = {
  script: { icon: SquareTerminalIcon, label: "Script" },
  subagent: { icon: BotIcon, label: "Sub-agent" },
} satisfies Record<StepKind, { icon: LucideIcon; label: string }>

export function KindIcon({ kind }: { kind: StepKind }) {
  const { icon: Icon, label } = stepKinds[kind]
  return <Icon role="img" aria-label={label} className="size-3.5 shrink-0 text-muted-foreground" />
}

const clock = { now: Date.now(), timer: 0, listeners: new Set<() => void>() }

function subscribeClock(listener: () => void) {
  clock.listeners.add(listener)
  if (clock.listeners.size === 1) {
    clock.now = Date.now()
    clock.timer = window.setInterval(() => {
      clock.now = Date.now()
      for (const notify of clock.listeners) notify()
    }, 1000)
  }
  return () => {
    clock.listeners.delete(listener)
    if (!clock.listeners.size) window.clearInterval(clock.timer)
  }
}

const idle = () => () => {}

// One shared interval drives every live duration; finished rows never subscribe.
function useNow(live: boolean) {
  return React.useSyncExternalStore(
    live ? subscribeClock : idle,
    () => clock.now,
    () => 0
  )
}

/** useSettled shows a new value only once it held for showDelay, then keeps it for minVisible. */
export function useSettled<T>(value: T, showDelay = 300, minVisible = 500) {
  const [shown, setShown] = React.useState(value)
  const [since, setSince] = React.useState(0)
  React.useEffect(() => {
    if (Object.is(value, shown)) return
    const timer = window.setTimeout(
      () => {
        setShown(value)
        setSince(Date.now())
      },
      Math.max(showDelay, minVisible - (Date.now() - since))
    )
    return () => window.clearTimeout(timer)
  }, [value, shown, since, showDelay, minVisible])
  return shown
}

type SpineProps = {
  entering: ReadonlySet<string>
  changed: ReadonlySet<string>
  supersededBy: ReadonlyMap<string, string>
  selectedStage?: string
  selectedStep?: string
  onSelectStage: (stage: string) => void
  onSelectStep: (step: string) => void
  cancelBatchAction: CancelBatchAction
}

/** StageSpine lists the run's stages in definition order with their batches and steps. */
export function StageSpine({ stages, ...props }: SpineProps & { stages: StageView[] }) {
  const [toggled, setToggled] = React.useState<Record<string, boolean>>({})
  return (
    <ol className="relative px-2 py-3 md:px-4" data-testid="stages">
      {stages.map((stage) => (
        <Stage
          key={stage.node.name}
          {...props}
          stage={stage}
          open={
            toggled[stage.node.name] ??
            (stage.status?.phase !== "Succeeded" || props.selectedStage === stage.node.name)
          }
          onToggle={(open) => setToggled({ ...toggled, [stage.node.name]: open })}
        />
      ))}
    </ol>
  )
}

const notStarted = { status: "pending", label: "Not started" } as const

export function stageStatus(stage: StageView) {
  return stage.status ? statuses.node[stage.status.phase] : notStarted
}

function stageDuration({ status }: StageView) {
  return status?.started_at && status.completed_at
    ? formatDurationSeconds(
        Math.ceil((Date.parse(status.completed_at) - Date.parse(status.started_at)) / 1000)
      )
    : undefined
}

function Stage({
  stage,
  open,
  onToggle,
  ...props
}: SpineProps & { stage: StageView; open: boolean; onToggle: (open: boolean) => void }) {
  const reduced = useReducedMotion()
  const planning = useSettled(stage.planning)
  const status = stageStatus(stage)
  const message = stage.status?.message
  const failed = stage.status?.phase === "Failed"
  const selected = props.selectedStage === stage.node.name && !props.selectedStep
  const steps = stage.batches.reduce(
    (sum, { rows }) =>
      sum + rows.reduce((n, row) => n + (row.type === "step" ? 1 : row.steps.length), 0),
    0
  )
  const expandable = Boolean(message) || steps > 0 || planning

  return (
    <li
      className="group/stage relative before:absolute before:top-0 before:bottom-0 before:left-[1.05rem] before:w-px before:bg-border first:before:top-4 last:before:bottom-auto last:before:h-4"
      data-stage={stage.node.name}
      data-selected={selected || undefined}
    >
      <div
        className={cn(
          "flex min-h-10 items-center gap-2 rounded-md pr-2",
          selected ? "bg-muted/70" : "hover:bg-muted/40"
        )}
      >
        <button
          type="button"
          className="flex min-w-0 flex-1 items-center gap-3 rounded-md py-2 pl-2.5 text-left outline-hidden focus-visible:ring-2 focus-visible:ring-ring/60"
          aria-current={selected || undefined}
          onClick={() => props.onSelectStage(stage.node.name)}
        >
          <span className="relative z-10 w-24 shrink-0 sm:w-28 [&_svg]:rounded-full [&_svg]:bg-background">
            <Status {...status} />
          </span>
          <span
            className={cn(
              "shrink-0 text-sm font-semibold",
              (status.status === "skipped" || status.status === "pending") &&
                "text-muted-foreground"
            )}
          >
            {stage.node.name}
          </span>
          <span className="hidden min-w-0 truncate text-xs text-muted-foreground sm:block">
            {stage.node.goal}
          </span>
        </button>
        <span className="shrink-0 text-xs text-muted-foreground tabular-nums">
          {steps ? `${steps} ${steps === 1 ? "step" : "steps"}` : stageDuration(stage)}
        </span>
        {expandable ? (
          <Button
            size="icon-xs"
            variant="ghost"
            aria-label={open ? `Collapse ${stage.node.name}` : `Expand ${stage.node.name}`}
            aria-expanded={open}
            onClick={() => onToggle(!open)}
          >
            <ChevronRightIcon className={cn("transition-transform", open && "rotate-90")} />
          </Button>
        ) : null}
      </div>
      <AnimatePresence initial={false}>
        {open && expandable ? (
          <motion.div
            key="body"
            className="overflow-hidden"
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: "auto", opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            transition={{ duration: reduced ? 0 : 0.2, ease: "easeOut" }}
          >
            <div className="mr-1 mb-2 ml-8 flex flex-col gap-3 sm:ml-[8.375rem]">
              {message ? (
                <p
                  className={cn(
                    "text-sm text-pretty whitespace-pre-line",
                    failed
                      ? "border-l-2 border-destructive pl-3 text-destructive"
                      : "text-muted-foreground"
                  )}
                >
                  {message}
                </p>
              ) : null}
              {stage.batches.map((batch) => (
                <Batch key={batch.batch.id} {...props} batch={batch} />
              ))}
              {planning ? (
                <p className="py-1 text-sm" data-testid="planning">
                  <Shimmer>Planning next batch…</Shimmer>
                </p>
              ) : null}
            </div>
          </motion.div>
        ) : null}
      </AnimatePresence>
    </li>
  )
}

const entrance =
  "duration-180 motion-safe:animate-in motion-safe:fade-in motion-safe:slide-in-from-bottom-1"

// Stepped so finished bars only rescale when the batch outgrows its bucket.
const timeScales = [10, 20, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200, 21600, 86400].map(
  (seconds) => seconds * 1000
)

const finished = (step: RunStep) => step.status !== "Queued" && step.status !== "Running"

function stepEnd(step: RunStep, now: number) {
  const end =
    step.completed_at ?? (finished(step) ? (step.started_at ?? step.created_at) : undefined)
  return end ? Date.parse(end) : now
}

function Batch({
  batch,
  supersededBy,
  selectedStep,
  entering,
  changed,
  onSelectStep,
  cancelBatchAction,
}: SpineProps & { batch: BatchView }) {
  const outstanding = batch.queued + batch.running > 0
  const now = useNow(outstanding)
  const origin = Date.parse(batch.batch.created_at)
  const steps = batch.rows.flatMap((row) => (row.type === "step" ? [row.step] : row.steps))
  const end = Math.max(origin, ...steps.map((step) => stepEnd(step, now)))
  const span = timeScales.find((span) => span >= end - origin) ?? end - origin
  // Live bar ends read --now, so the shared clock re-renders the batch, never its rows.
  const style: React.CSSProperties & { "--now": number } = {
    "--now": Math.min(100, Math.max(0, ((now - origin) / span) * 100)),
  }
  const [expanded, setExpanded] = React.useState<ReadonlySet<string>>(
    () => new Set(selectedStep ? [selectedStep] : [])
  )
  const line = (step: RunStep, nested = false) => (
    <StepLine
      key={step.id}
      step={step}
      supersededBy={supersededBy.get(step.id)}
      nested={nested}
      selected={selectedStep === step.id}
      entering={entering.has(step.id)}
      changed={changed.has(step.id)}
      origin={origin}
      span={span}
      onSelect={onSelectStep}
    />
  )

  return (
    <section className={cn(entering.has(batch.batch.id) && entrance)} data-batch={batch.batch.id}>
      <div className="flex min-h-7 items-center gap-2 pb-1 text-xs">
        <span className="shrink-0 font-medium text-muted-foreground">Batch {batch.number}</span>
        <span className="min-w-0 truncate text-foreground/80" title={batch.batch.rationale}>
          {batch.batch.rationale}
        </span>
        <span className="ml-auto flex shrink-0 items-center gap-2 text-muted-foreground tabular-nums">
          {outstanding ? (
            <>
              <span className="max-sm:hidden">
                {batch.queued} queued · {batch.running} running
              </span>
              <CancelBatch batch={batch} cancelBatchAction={cancelBatchAction} />
            </>
          ) : (
            <Status {...statuses.step[batch.status]} />
          )}
        </span>
      </div>
      <div className="divide-y divide-border/60 border-y border-border/60" style={style}>
        {batch.rows.flatMap((row) => {
          if (row.type === "step") return [line(row.step)]
          const open = row.steps.some((step) => expanded.has(step.id))
          return [
            <GroupLine
              key={`group:${row.id}`}
              row={row}
              open={open}
              entering={entering.has(row.id)}
              changed={changed.has(row.id)}
              origin={origin}
              span={span}
              onToggle={() => {
                const next = new Set(expanded)
                for (const step of row.steps) {
                  if (open) next.delete(step.id)
                  else next.add(step.id)
                }
                setExpanded(next)
              }}
            />,
            ...(open ? row.steps.map((step) => line(step, true)) : []),
          ]
        })}
      </div>
    </section>
  )
}

function CancelBatch({
  batch,
  cancelBatchAction,
}: {
  batch: BatchView
  cancelBatchAction: CancelBatchAction
}) {
  const [open, setOpen] = React.useState(false)
  const [canceling, startCancel] = React.useTransition()
  const { queued, running } = batch
  const total = queued + running
  const stopping = [queued ? `${queued} queued` : "", running ? `${running} running` : ""]
    .filter(Boolean)
    .join(" and ")
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button size="xs" variant="ghost" disabled={canceling}>
          {canceling ? "Canceling…" : "Cancel batch"}
        </Button>
      </PopoverTrigger>
      <PopoverContent align="end" className="w-72 text-sm" data-testid="cancel-batch">
        <p className="text-pretty">
          Stop {stopping} {total === 1 ? "step" : "steps"}? Finished steps keep their results.
        </p>
        <div className="mt-3 flex justify-end gap-2">
          <Button size="sm" variant="ghost" onClick={() => setOpen(false)}>
            Keep running
          </Button>
          <Button
            size="sm"
            variant="destructive"
            onClick={() => {
              setOpen(false)
              startCancel(async () => {
                const error = await cancelBatchAction(batch.batch.id)
                if (error) toast.error("Could not cancel batch", { description: error.message })
              })
            }}
          >
            Stop {total} {total === 1 ? "step" : "steps"}
          </Button>
        </div>
      </PopoverContent>
    </Popover>
  )
}

const rowGrid =
  "grid h-9 grid-cols-[1rem_minmax(0,1fr)_5.5rem_5rem] items-center gap-2 px-2 md:gap-3 [contain-intrinsic-size:auto_2.25rem] [content-visibility:auto] md:grid-cols-[1rem_minmax(8rem,2fr)_6.5rem_6rem_minmax(3rem,1fr)]"

function GroupLine({
  row,
  open,
  entering,
  changed,
  origin,
  span,
  onToggle,
}: {
  row: Extract<StepRow, { type: "group" }>
  open: boolean
  entering: boolean
  changed: boolean
  origin: number
  span: number
  onToggle: () => void
}) {
  return (
    <button
      type="button"
      aria-expanded={open}
      onClick={onToggle}
      className={cn(rowGrid, "w-full text-left hover:bg-muted/40", entering && entrance)}
      data-group={row.id}
    >
      <ChevronRightIcon
        className={cn("size-3.5 text-muted-foreground transition-transform", open && "rotate-90")}
      />
      <span className="flex min-w-0 items-center gap-2">
        <KindIcon kind={row.kind} />
        <span className="truncate font-mono text-[13px]">{row.label}</span>
        <span className="text-xs text-muted-foreground tabular-nums">×{row.steps.length}</span>
      </span>
      <StatusCell status={row.status} changed={changed} />
      <span className="truncate text-right text-xs text-muted-foreground tabular-nums">
        {groupTiming(row.steps)}
      </span>
      <DurationBar steps={row.steps} status={row.status} origin={origin} span={span} />
    </button>
  )
}

const duration = (ms: number) => formatDurationSeconds(Math.max(0, Math.round(ms / 1000)))

function groupTiming(steps: RunStep[]) {
  const positions = steps.flatMap((step) => step.queue_position ?? [])
  if (positions.length) return `#${Math.min(...positions)}–${Math.max(...positions)} in queue`
  const durations = steps.flatMap((step) =>
    step.started_at && step.completed_at
      ? [Date.parse(step.completed_at) - Date.parse(step.started_at)]
      : []
  )
  if (!durations.length) return null
  return `avg ${duration(durations.reduce((a, b) => a + b, 0) / durations.length)}`
}

function StepLine({
  step,
  supersededBy,
  nested,
  selected,
  entering,
  changed,
  origin,
  span,
  onSelect,
}: {
  step: RunStep
  supersededBy?: string
  nested: boolean
  selected: boolean
  entering: boolean
  changed: boolean
  origin: number
  span: number
  onSelect: (step: string) => void
}) {
  return (
    <div
      className={cn(
        rowGrid,
        "cursor-pointer hover:bg-muted/40",
        nested && "pl-7",
        selected && "bg-muted/70 hover:bg-muted/70",
        supersededBy && "text-muted-foreground opacity-60",
        entering && entrance
      )}
      data-step={step.id}
      data-selected={selected || undefined}
      onClick={() => onSelect(step.id)}
    >
      <KindIcon kind={step.kind} />
      <span className="flex min-w-0 items-center gap-2 overflow-hidden">
        <button
          type="button"
          className="max-w-full shrink-0 truncate font-mono text-[13px] outline-hidden focus-visible:underline"
          aria-current={selected || undefined}
          onClick={(event) => {
            event.stopPropagation()
            onSelect(step.id)
          }}
        >
          {step.name}
        </button>
        {step.retry_of ? (
          <LineageLink step={step.retry_of} onSelect={onSelect}>
            <RotateCcwIcon className="size-3" /> redo
          </LineageLink>
        ) : null}
        {supersededBy ? (
          <LineageLink step={supersededBy} onSelect={onSelect}>
            superseded
          </LineageLink>
        ) : null}
      </span>
      <StatusCell status={step.status} changed={changed} message={step.reason} />
      <StepTiming step={step} />
      <DurationBar steps={[step]} status={step.status} origin={origin} span={span} />
    </div>
  )
}

function LineageLink({
  step,
  onSelect,
  children,
}: {
  step: string
  onSelect: (step: string) => void
  children: React.ReactNode
}) {
  return (
    <button
      type="button"
      className="inline-flex min-w-0 items-center gap-1 overflow-hidden text-xs whitespace-nowrap text-muted-foreground underline-offset-2 hover:text-foreground hover:underline [&_svg]:shrink-0"
      data-lineage={step}
      onClick={(event) => {
        event.stopPropagation()
        onSelect(step)
      }}
    >
      {children}
    </button>
  )
}

function StatusCell({
  status,
  changed,
  message,
}: {
  status: StepStatus
  changed: boolean
  message?: string
}) {
  return (
    <span
      key={status}
      className={cn(
        "flex",
        changed && "duration-150 motion-safe:animate-in motion-safe:zoom-in-90 motion-safe:fade-in"
      )}
    >
      <Status {...statuses.step[status]} message={message} />
    </span>
  )
}

function StepTiming({ step }: { step: RunStep }) {
  const now = useNow(step.status === "Running")
  let text: string | undefined
  if (step.status === "Queued") {
    text = step.queue_position ? `#${step.queue_position} in queue` : step.reason
  } else if (step.started_at) {
    text = duration(stepEnd(step, now) - Date.parse(step.started_at))
  }
  return (
    <span className="truncate text-right text-xs text-muted-foreground tabular-nums" title={text}>
      {text}
    </span>
  )
}

function DurationBar({
  steps,
  status,
  origin,
  span,
}: {
  steps: RunStep[]
  status: StepStatus
  origin: number
  span: number
}) {
  const at = (time: number) => `${Math.min(100, Math.max(0, ((time - origin) / span) * 100))}%`
  const times = (pick: (step: RunStep) => string | undefined) =>
    steps.flatMap((step) => {
      const time = pick(step)
      return time ? [Date.parse(time)] : []
    })
  const created = at(Math.min(...times((step) => step.created_at)))
  const starts = times((step) => step.started_at)
  const ends = steps.filter(finished).map((step) => stepEnd(step, 0))
  const started = starts.length ? at(Math.min(...starts)) : undefined
  const end = ends.length === steps.length ? at(Math.max(...ends)) : "calc(var(--now) * 1%)"
  return (
    <span
      aria-hidden
      className="relative h-1.5 overflow-hidden rounded-full bg-muted [contain:strict] max-md:hidden"
    >
      <span
        className="absolute inset-y-0 bg-[repeating-linear-gradient(135deg,var(--muted-foreground)_0_1.5px,transparent_1.5px_4px)] opacity-50"
        style={{ left: created, width: `calc(${started ?? end} - ${created})` }}
      />
      {started !== undefined ? (
        <span
          className={cn(
            "absolute inset-y-0 rounded-full",
            status === "Running" && "bg-primary",
            status === "Succeeded" && "bg-foreground/45",
            status === "Failed" && "bg-destructive",
            status === "Canceled" && "bg-muted-foreground/40"
          )}
          style={{ left: started, width: `max(1%, calc(${end} - ${started}))` }}
        />
      ) : null}
    </span>
  )
}
