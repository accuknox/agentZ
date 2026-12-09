"use client"

import * as React from "react"
import { AnimatePresence, motion, useReducedMotion } from "motion/react"
import {
  BotIcon,
  ChevronRightIcon,
  PanelRightOpenIcon,
  RotateCcwIcon,
  SquareTerminalIcon,
  type LucideIcon,
} from "lucide-react"
import { toast } from "sonner"
import {
  finished,
  type BatchView,
  type StageView,
  type StepRow,
} from "@/components/blocks/workflow/run-view"
import { useNow } from "@/components/blocks/workflow/run-elapsed"
import { Shimmer } from "@/components/ai-elements/shimmer"
import { Status, statuses } from "@/components/status"
import { Button } from "@/components/ui/button"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import type { Error, RunStep, StepKind, StepStatus } from "@/lib/gateway/client"
import { elapsedSeconds, formatDurationSeconds } from "@/lib/format"
import { cn } from "@/lib/utils"
import { maxRunTimeoutSeconds } from "@/data/workflow-schedule.schema"

export type CancelBatchAction = (batchId: string) => Promise<Error | undefined>

const stepKinds = {
  script: { icon: SquareTerminalIcon, label: "Script" },
  subagent: { icon: BotIcon, label: "Sub-agent" },
} satisfies Record<StepKind, { icon: LucideIcon; label: string }>

export function KindIcon({ kind }: { kind: StepKind }) {
  const { icon: Icon, label } = stepKinds[kind]
  return <Icon role="img" aria-label={label} className="size-3.5 shrink-0 text-muted-foreground" />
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
  timeoutSeconds: number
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
    <ol className="relative px-2 py-3 md:px-4">
      {stages.map((stage) => (
        <Stage
          key={stage.node.name}
          {...props}
          stage={stage}
          open={
            toggled[stage.node.name] ??
            (stage.status?.phase !== "Succeeded" || props.selectedStage === stage.node.name)
          }
          onToggle={(open) => setToggled((current) => ({ ...current, [stage.node.name]: open }))}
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
        elapsedSeconds(Date.parse(status.completed_at) - Date.parse(status.started_at))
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
  const { steps } = stage
  const expandable = Boolean(message) || steps > 0 || planning
  const inspect = () => props.onSelectStage(stage.node.name)

  return (
    <li
      className="group/stage relative before:absolute before:top-0 before:bottom-0 before:left-[1.05rem] before:w-px before:bg-border first:before:top-4 last:before:bottom-auto last:before:h-4"
      data-selected={selected || undefined}
    >
      <div
        className={cn(
          "flex items-center rounded-md",
          selected ? "bg-muted/70" : "hover:bg-muted/40"
        )}
      >
        <button
          type="button"
          className="flex min-h-10 min-w-0 flex-1 cursor-pointer items-center gap-3 rounded-md py-2 pr-2 pl-2.5 text-left outline-hidden focus-visible:ring-2 focus-visible:ring-ring/60"
          aria-current={(selected && !expandable) || undefined}
          aria-expanded={expandable ? open : undefined}
          onClick={expandable ? () => onToggle(!open) : inspect}
        >
          <span className="relative z-10 w-24 shrink-0 sm:w-28 [&_svg]:rounded-full [&_svg]:bg-background">
            <Status {...status} />
          </span>
          <span
            className={cn(
              "min-w-0 truncate text-sm font-semibold",
              (status.status === "skipped" || status.status === "pending") &&
                "text-muted-foreground"
            )}
          >
            {stage.node.name}
          </span>
          <span className="hidden min-w-0 flex-1 truncate text-xs text-muted-foreground sm:block">
            {stage.node.goal}
          </span>
          <span className="ml-auto shrink-0 text-xs text-muted-foreground tabular-nums">
            {steps ? `${steps} ${steps === 1 ? "step" : "steps"}` : stageDuration(stage)}
          </span>
          {expandable ? (
            <ChevronRightIcon
              aria-hidden
              className={cn("size-3 shrink-0 transition-transform", open && "rotate-90")}
            />
          ) : null}
        </button>
        {expandable ? (
          <Button
            type="button"
            size="icon-xs"
            variant="ghost"
            className="mr-2"
            aria-current={selected || undefined}
            aria-label={`Inspect ${stage.node.name}`}
            title="Inspect stage"
            onClick={inspect}
          >
            <PanelRightOpenIcon />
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
                <p className="py-1 text-sm">
                  <Shimmer>Planning next batch...</Shimmer>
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

// Bars place time since their batch's first step started on a log scale that
// ends at the run's timeout, or the longest timeout for a run without one. The
// scale is fixed, so finished bars keep their length and running bars only
// grow, more slowly as they near its end.
const scaleStart = 30_000
// The browser keeps hundredths of a percent when it serializes CSS, so server and client agree.
const position = (elapsed: number, horizon: number) =>
  Math.min(
    100,
    Math.round(
      (10_000 * Math.log1p(Math.max(0, elapsed) / scaleStart)) / Math.log1p(horizon / scaleStart)
    ) / 100
  )

const tickSeconds = [30, 60, 300, 900, 3600, 3 * 3600, 6 * 3600, 86_400]
const compact = (seconds: number) => formatDurationSeconds(seconds).replace(/ 0[ms]$/, "")

/** Ruler labels the batch's time scale under its bars, from its start to the scale's end. */
function Ruler({ timeoutSeconds }: { timeoutSeconds: number }) {
  const end = timeoutSeconds || maxRunTimeoutSeconds
  const horizon = end * 1000
  // Ticks keep clear of each other and of the labels at either end.
  const ticks: { label: string; at: number }[] = []
  for (const seconds of tickSeconds) {
    const at = position(seconds * 1000, horizon)
    if (at - (ticks.at(-1)?.at ?? 0) >= 9 && at <= 90) ticks.push({ label: compact(seconds), at })
  }
  return (
    <div
      aria-hidden
      className={cn(rowGrid, "h-5 [content-visibility:visible] max-md:hidden")}
      title={`Time since the batch's first step started, on a scale that ends at ${timeoutSeconds ? `the run's ${compact(end)} timeout` : `${compact(end)}, as the run has no timeout`}`}
    >
      <span className="relative col-start-5 h-full text-[10px] leading-5 text-muted-foreground/80 tabular-nums">
        <span className="absolute left-0">0</span>
        {ticks.map(({ label, at }) => (
          <span key={label} className="absolute -translate-x-1/2" style={{ left: `${at}%` }}>
            {label}
          </span>
        ))}
        <span className="absolute right-0">{compact(end)}</span>
      </span>
    </div>
  )
}

const reportDelay = 30_000

const stepEnd = (step: RunStep) => step.completed_at ?? step.started_at ?? step.created_at

function Batch({
  batch,
  timeoutSeconds,
  supersededBy,
  selectedStep,
  entering,
  changed,
  onSelectStep,
  cancelBatchAction,
}: SpineProps & { batch: BatchView }) {
  const outstanding = batch.queued + batch.running > 0
  const now = useNow(outstanding)
  // Time before the first step starts is the batch waiting to be scheduled, not
  // its steps queueing behind each other, so it stays off the scale.
  const origin = Math.min(
    ...batch.rows
      .flatMap((row) => (row.type === "step" ? [row.step] : row.steps))
      .flatMap((step) => (step.started_at ? [Date.parse(step.started_at)] : []))
  )
  const at = (time: number) =>
    position(time - origin, (timeoutSeconds || maxRunTimeoutSeconds) * 1000)
  // Live bar ends read --now, so the shared clock re-renders the batch, never its rows.
  const style: React.CSSProperties & { "--now": number } = { "--now": at(now) }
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
      at={at}
      onSelect={onSelectStep}
    />
  )

  return (
    <section className={cn(entering.has(batch.batch.id) && entrance)}>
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
      <Ruler timeoutSeconds={timeoutSeconds} />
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
              at={at}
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
          {canceling ? "Canceling..." : "Cancel batch"}
        </Button>
      </PopoverTrigger>
      <PopoverContent align="end" className="w-72 text-sm">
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
  at,
  onToggle,
}: {
  row: Extract<StepRow, { type: "group" }>
  open: boolean
  entering: boolean
  changed: boolean
  at: (time: number) => number
  onToggle: () => void
}) {
  return (
    <button
      type="button"
      aria-expanded={open}
      onClick={onToggle}
      className={cn(rowGrid, "w-full text-left hover:bg-muted/40", entering && entrance)}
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
      <DurationBar steps={row.steps} status={row.status} at={at} />
    </button>
  )
}

const duration = (ms: number) => formatDurationSeconds(elapsedSeconds(ms))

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
  at,
  onSelect,
}: {
  step: RunStep
  supersededBy?: string
  nested: boolean
  selected: boolean
  entering: boolean
  changed: boolean
  at: (time: number) => number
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
      <DurationBar steps={[step]} status={step.status} at={at} />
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
  const text = stepTiming(step, now)
  return (
    <span className="truncate text-right text-xs text-muted-foreground tabular-nums" title={text}>
      {text}
    </span>
  )
}

function stepTiming(step: RunStep, now: number) {
  if (step.status === "Queued") {
    return step.queue_position ? `#${step.queue_position} in queue` : step.reason
  }
  if (!step.started_at || (!now && step.status === "Running")) return
  return duration((finished(step) ? Date.parse(stepEnd(step)) : now) - Date.parse(step.started_at))
}

function DurationBar({
  steps,
  status,
  at,
}: {
  steps: RunStep[]
  status: StepStatus
  at: (time: number) => number
}) {
  const times = (pick: (step: RunStep) => string | undefined) =>
    steps.flatMap((step) => pick(step) ?? []).map(Date.parse)
  const starts = times((step) => step.started_at)
  const started = starts.length ? at(Math.min(...starts)) : undefined
  const live = !steps.every(finished)
  // A finish reaches the page seconds after it happens. A bar seen running keeps
  // the length the clock gave it, within that delay, instead of shrinking.
  const [seenUntil, setSeenUntil] = React.useState(0)
  React.useEffect(() => (live ? () => setSeenUntil(Date.now()) : undefined), [live])
  const reported = Math.max(...times(stepEnd))
  const end = at(Math.max(reported, Math.min(seenUntil, reported + reportDelay)))
  // Until a step starts, a hairline shows how long it has queued behind the batch's others.
  const from = started ?? at(Math.min(...times((step) => step.created_at)))
  return (
    <span aria-hidden className="relative h-1.5 [contain:strict] max-md:hidden">
      {started !== undefined || live || end > from ? (
        // A bar moves when a start replaces the queue's hairline or a group gains an
        // earlier step. Its new key makes it a new element, so its growth never
        // animates across the move.
        <span
          key={`${started === undefined ? "queued" : "bar"}:${from}`}
          className={cn(
            "absolute origin-left",
            started === undefined
              ? "inset-y-[2.5px] bg-muted-foreground/35"
              : "inset-y-0 rounded-full",
            live && "transition-transform duration-1000 ease-linear motion-reduce:transition-none",
            status === "Running" && "bg-primary",
            status === "Succeeded" && "bg-foreground/30",
            status === "Failed" && "bg-destructive/80",
            status === "Canceled" && "bg-muted-foreground/25"
          )}
          style={
            live
              ? {
                  left: `${from}%`,
                  right: 0,
                  // Grows with the batch's clock through a CSS transform, so a tick
                  // never re-renders the row.
                  transform: `scaleX(max(0, (var(--now) - ${from}) / ${Math.max(100 - from, 1)}))`,
                }
              : { left: `${from}%`, width: `max(2px, ${end - from}%)` }
          }
        />
      ) : null}
    </span>
  )
}
