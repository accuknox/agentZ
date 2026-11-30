"use client"

import * as React from "react"
import dynamic from "next/dynamic"
import { AnimatePresence, motion, useReducedMotion } from "motion/react"
import { useTheme } from "next-themes"
import {
  BotIcon,
  ChevronRightIcon,
  FolderIcon,
  MessageSquareIcon,
  RotateCcwIcon,
  SquareTerminalIcon,
  XIcon,
} from "lucide-react"
import {
  applyRunUpdates,
  createRunState,
  projectRun,
  type BatchView,
  type RunState,
  type RunUpdate,
  type RunView,
  type StageView,
  type StepRow,
  type StepView,
} from "@/components/blocks/workflow/run-view"
import { RunElapsed } from "@/components/blocks/workflow/run-elapsed"
import { Shimmer } from "@/components/ai-elements/shimmer"
import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import { SegmentedControl } from "@/components/interior/segmented-control"
import { ValueFlash } from "@/components/interior/value-flash"
import { Status, statuses } from "@/components/status"
import { Button } from "@/components/ui/button"
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { dayjs, formatCompactNumber, formatDurationSeconds } from "@/lib/format"
import { cn } from "@/lib/utils"
import { createSimulation, workflow, type Simulation } from "./simulation"

const RunGraph = dynamic(() => import("./run-graph"), {
  ssr: false,
  loading: () => <p className="p-6 text-sm text-muted-foreground">Loading graph…</p>,
})

type Layout = "a" | "graph"

type Settings = { layout: Layout; fanout: number; speed: number; finished: boolean }

function readSettings(): Settings {
  const params = new URLSearchParams(window.location.search)
  return {
    layout: params.get("layout") === "graph" ? "graph" : "a",
    fanout: Number(params.get("fanout") ?? 60),
    speed: Number(params.get("speed") ?? 1),
    finished: params.get("finished") === "1",
  }
}

export default function RunPrototype() {
  const [settings, setSettings] = React.useState(readSettings)
  const [generation, setGeneration] = React.useState(0)
  const update = (patch: Partial<Settings>) => {
    const next = { ...settings, ...patch }
    const params = new URLSearchParams({
      layout: next.layout,
      fanout: String(next.fanout),
      speed: String(next.speed),
      ...(next.finished ? { finished: "1" } : {}),
    })
    window.history.replaceState(null, "", `?${params}`)
    setSettings(next)
    setGeneration((value) => value + 1)
  }
  const { resolvedTheme, setTheme } = useTheme()

  return (
    <div className="flex h-svh w-full flex-col">
      <div className="flex flex-wrap items-center gap-3 border-b border-dashed bg-muted/40 px-4 py-2 text-xs text-muted-foreground">
        <span className="font-medium text-foreground">Prototype · simulated run stream</span>
        <SegmentedControl
          label="Layout"
          options={[
            { value: "a", label: "A · spine" },
            { value: "graph", label: "A + graph" },
          ]}
          value={settings.layout}
          onValueChange={(layout) => {
            setSettings({ ...settings, layout })
            const params = new URLSearchParams(window.location.search)
            params.set("layout", layout)
            window.history.replaceState(null, "", `?${params}`)
          }}
        />
        <SegmentedControl
          label="Fan-out"
          options={[12, 60, 300].map((value) => ({
            value: String(value),
            label: `${value} steps`,
          }))}
          value={String(settings.fanout)}
          onValueChange={(value) => update({ fanout: Number(value), finished: false })}
        />
        <SegmentedControl
          label="Speed"
          options={[1, 2, 4].map((value) => ({ value: String(value), label: `${value}×` }))}
          value={String(settings.speed)}
          onValueChange={(value) => update({ speed: Number(value) })}
        />
        <Button size="sm" variant="outline" onClick={() => update({ finished: false })}>
          Restart live
        </Button>
        <Button size="sm" variant="outline" onClick={() => update({ finished: true })}>
          Load finished run
        </Button>
        <Button
          size="sm"
          variant="ghost"
          onClick={() => setTheme(resolvedTheme === "dark" ? "light" : "dark")}
        >
          {resolvedTheme === "dark" ? "Light" : "Dark"}
        </Button>
      </div>
      <SimulatedRun key={generation} settings={settings} />
    </div>
  )
}

function SimulatedRun({ settings }: { settings: Settings }) {
  const [sim] = React.useState(() => {
    const { fanout, speed, finished } = settings
    if (!finished) return createSimulation({ fanout, speed })
    const start = Date.now() - 20 * 60_000
    const done = createSimulation({ fanout, speed: 1, start })
    for (let now = start; !done.finished; now += 100) done.advance(now)
    return done
  })
  React.useEffect(() => {
    if (settings.finished) return
    const timer = window.setInterval(() => sim.advance(Date.now()), 100)
    return () => window.clearInterval(timer)
  }, [sim, settings.finished])
  const stream = useRunStream(sim)

  return (
    <RunPage
      {...stream}
      layout={settings.layout}
      firstLoadFinished={settings.finished}
      onCancelRun={() => sim.cancelRun(Date.now())}
      onCancelBatch={(batch) => sim.cancelBatch(batch, Date.now())}
    />
  )
}

type Store = { state: RunState; entering: ReadonlySet<string>; changed: ReadonlySet<string> }

// Bigger arrivals land without entrance motion so fan-outs don't strobe.
const maxAnimatedArrivals = 8

function commit(store: Store, updates: readonly RunUpdate[]): Store {
  const state = applyRunUpdates(store.state, updates)
  const added: string[] = []
  const changed = new Set<string>()
  for (const [id, { value }] of state.steps) {
    const previous = store.state.steps.get(id)?.value
    if (!previous) added.push(id)
    else if (previous.status !== value.status) changed.add(id)
  }
  for (const id of state.batches.keys()) if (!store.state.batches.has(id)) added.push(id)
  return {
    state,
    entering: new Set(added.length <= maxAnimatedArrivals ? added : []),
    changed,
  }
}

const reconnectingAfterMs = 1500
const outageMs = 4000

function useRunStream(sim: Simulation) {
  const [store, setStore] = React.useState((): Store => ({
    state: createRunState(sim.snapshot()),
    entering: new Set(),
    changed: new Set(),
  }))
  const [connection, setConnection] = React.useState<"live" | "dropped" | "reconnecting">("live")
  const dropped = React.useRef(false)
  const replay = React.useRef<RunUpdate[]>([])

  React.useEffect(() => {
    let buffer: RunUpdate[] = []
    let frame = 0
    const unsubscribe = sim.subscribe((updates) => {
      if (dropped.current) return
      replay.current = [...replay.current, ...updates].slice(-200)
      buffer.push(...updates)
      frame ||= requestAnimationFrame(() => {
        frame = 0
        const pending = buffer
        buffer = []
        setStore((store) => commit(store, pending))
      })
    })
    return () => {
      unsubscribe()
      cancelAnimationFrame(frame)
    }
  }, [sim])

  const drop = () => {
    dropped.current = true
    setConnection("dropped")
    window.setTimeout(() => {
      if (dropped.current) setConnection("reconnecting")
    }, reconnectingAfterMs)
    window.setTimeout(() => {
      dropped.current = false
      // Stale and duplicated events after the snapshot must not roll anything back.
      setStore((store) =>
        commit(store, [{ type: "snapshot", ...sim.snapshot() }, ...replay.current])
      )
      setConnection("live")
    }, outageMs)
  }

  const view = React.useMemo(() => projectRun(workflow, store.state), [store.state])
  return { view, entering: store.entering, changed: store.changed, connection, drop }
}

const clock = { now: Date.now(), timer: 0, listeners: new Set<() => void>() }

function subscribeClock(listener: () => void) {
  clock.listeners.add(listener)
  if (clock.listeners.size === 1) {
    clock.now = Date.now()
    clock.timer = window.setInterval(() => {
      clock.now = Date.now()
      for (const notify of clock.listeners) notify()
    }, 250)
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

// A derived state must hold for showDelay before it appears, then stays for minVisible.
function useSettled<T>(value: T, showDelay = 300, minVisible = 500) {
  const [shown, setShown] = React.useState(value)
  const [since, setSince] = React.useState(0)
  React.useEffect(() => {
    if (Object.is(value, shown)) return
    const wait = Math.max(showDelay, minVisible - (Date.now() - since))
    const timer = window.setTimeout(() => {
      setShown(value)
      setSince(Date.now())
    }, wait)
    return () => window.clearTimeout(timer)
  }, [value, shown, since, showDelay, minVisible])
  return shown
}

type RunPageProps = ReturnType<typeof useRunStream> & {
  layout: Layout
  firstLoadFinished: boolean
  onCancelRun: () => void
  onCancelBatch: (batch: string) => void
}

function RunPage(props: RunPageProps) {
  const { view, layout, firstLoadFinished } = props
  const [selected, setSelected] = React.useState(() =>
    firstLoadFinished ? view.firstFailure?.step : undefined
  )
  const [tab, setTab] = React.useState("steps")
  const step = selected ? view.steps.get(selected) : undefined
  const batchNumbers = new Map(
    view.stages
      .flatMap((stage) => stage.batches.map(({ batch }) => batch))
      .sort((a, b) => a.created_at.localeCompare(b.created_at))
      .map((batch, index) => [batch.id, index + 1])
  )

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <RunHeader {...props} />
      {layout === "graph" ? (
        <Tabs value={tab} onValueChange={setTab} className="gap-0 border-b px-6">
          <TabsList variant="line" className="h-10">
            <TabsTrigger value="steps">Steps</TabsTrigger>
            <TabsTrigger value="graph">Graph</TabsTrigger>
          </TabsList>
        </Tabs>
      ) : null}
      <div className="flex min-h-0 flex-1">
        <main className="min-w-0 flex-1 overflow-y-auto" data-testid="run-body">
          {layout === "graph" && tab === "graph" ? (
            <RunGraph
              view={view}
              entering={props.entering}
              selected={selected}
              onSelect={setSelected}
            />
          ) : (
            <StageSpine
              {...props}
              batchNumbers={batchNumbers}
              selected={selected}
              onSelect={setSelected}
            />
          )}
        </main>
        <AnimatePresence initial={false}>
          {step ? (
            <Inspector
              key="inspector"
              step={step}
              view={view}
              onSelect={setSelected}
              onClose={() => setSelected(undefined)}
            />
          ) : null}
        </AnimatePresence>
      </div>
    </div>
  )
}

function RunHeader({ view, connection, drop, onCancelRun }: RunPageProps) {
  const { run, counts } = view
  const detail = useSettled(view.detail)
  const waiting = useSettled(view.activity === "waiting-for-capacity")
  const current =
    counts.Queued + counts.Running + counts.Succeeded + counts.Failed + counts.Canceled
  const finished = counts.Succeeded + counts.Failed + counts.Canceled
  const running = run.status === "Running"

  return (
    <header className="border-b px-6 pt-3 pb-4">
      <nav className="text-xs text-muted-foreground" aria-label="Breadcrumb">
        Workflows / {workflow.title} / Runs
      </nav>
      <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-2">
        <h1 className="font-mono text-lg font-semibold tracking-tight">{run.name}</h1>
        <span className="inline-flex items-center gap-1.5 text-sm" data-testid="run-status">
          <Status {...statuses.run[run.status]} className="text-sm" />
          {detail ? <span className="text-muted-foreground">· {detail}</span> : null}
        </span>
        {running ? <LiveIndicator connection={connection} /> : null}
        <div className="ml-auto flex items-center gap-1">
          {running ? (
            <Button size="sm" variant="ghost" onClick={drop} disabled={connection !== "live"}>
              Drop connection
            </Button>
          ) : null}
          <Button size="sm" variant="ghost">
            <FolderIcon /> Files
          </Button>
          <Button size="sm" variant="ghost">
            <MessageSquareIcon /> Session
          </Button>
          {running ? (
            <HoldToConfirm
              size="sm"
              variant="outline"
              pending={false}
              onConfirm={onCancelRun}
              duration={1200}
            >
              Cancel run
            </HoldToConfirm>
          ) : null}
        </div>
      </div>
      <dl className="mt-2 flex flex-wrap gap-x-5 gap-y-1 text-xs text-muted-foreground [&_dd]:text-foreground [&>div]:flex [&>div]:gap-1.5">
        <div>
          <dt>Trigger</dt>
          <dd>Schedule · {run.schedule_name}</dd>
        </div>
        <div>
          <dt>Started</dt>
          <dd>{dayjs(run.started_at).format("LTS")}</dd>
        </div>
        <div>
          <dt>Elapsed</dt>
          <dd>
            <RunElapsed {...run} />
          </dd>
        </div>
        <div>
          <dt>Steps</dt>
          <dd className="tabular-nums">
            <ValueFlash value={finished} />/{current}
            {counts.Failed ? (
              <span className="text-destructive"> · {counts.Failed} failed</span>
            ) : null}
          </dd>
        </div>
        <div>
          <dt>Tokens</dt>
          <dd className="tabular-nums">
            <ValueFlash value={view.tokens}>{formatCompactNumber(view.tokens)}</ValueFlash>
          </dd>
        </div>
        <div>
          <dt>Inputs</dt>
          <dd className="font-mono">{JSON.stringify(run.inputs)}</dd>
        </div>
      </dl>
      {waiting ? (
        <p className="mt-2 text-xs text-muted-foreground">
          Every outstanding step is queued for your workspace&apos;s quota. Queue time does not
          count toward the {formatDurationSeconds(run.timeout_seconds)} timeout.
        </p>
      ) : null}
      {run.message && !running ? <p className="mt-2 text-sm">{run.message}</p> : null}
    </header>
  )
}

function LiveIndicator({ connection }: { connection: "live" | "dropped" | "reconnecting" }) {
  const reconnecting = connection === "reconnecting"
  return (
    <span
      className="inline-flex items-center gap-1.5 text-xs text-muted-foreground"
      data-testid="live"
    >
      <span
        className={cn(
          "size-1.5 rounded-full",
          reconnecting
            ? "bg-warning"
            : "bg-success motion-safe:animate-[pulse_2.4s_ease-in-out_infinite]"
        )}
      />
      {reconnecting ? "Reconnecting…" : "Live"}
    </span>
  )
}

type SpineProps = RunPageProps & {
  batchNumbers: ReadonlyMap<string, number>
  selected?: string
  onSelect: (step: string) => void
}

function StageSpine(props: SpineProps) {
  const [toggled, setToggled] = React.useState<Record<string, boolean>>({})
  return (
    <ol className="relative px-6 py-4">
      <span aria-hidden className="absolute top-7 bottom-7 left-[1.95rem] w-px bg-border" />
      {props.view.stages.map((stage) => (
        <Stage
          key={stage.node.name}
          {...props}
          stage={stage}
          open={toggled[stage.node.name] ?? stage.status?.phase !== "Succeeded"}
          onToggle={(open) => setToggled({ ...toggled, [stage.node.name]: open })}
        />
      ))}
    </ol>
  )
}

function Stage({
  stage,
  open,
  onToggle,
  ...props
}: SpineProps & { stage: StageView; open: boolean; onToggle: (open: boolean) => void }) {
  const reduced = useReducedMotion()
  const planning = useSettled(stage.planning)
  const steps = stage.batches.reduce(
    (sum, batch) =>
      sum +
      batch.rows.reduce((count, row) => count + (row.type === "step" ? 1 : row.steps.length), 0),
    0
  )
  const status = stage.status
    ? statuses.node[stage.status.phase]
    : ({ status: "pending", label: "Not started" } as const)
  const expandable = stage.batches.length > 0 || planning

  return (
    <li className="relative" data-stage={stage.node.name}>
      <button
        type="button"
        className="flex w-full items-center gap-3 rounded-md py-2 text-left disabled:cursor-default"
        disabled={!expandable}
        aria-expanded={expandable ? open : undefined}
        onClick={() => onToggle(!open)}
      >
        <span className="relative z-10 w-28 shrink-0 py-0.5 [&_svg]:bg-background">
          <Status {...status} message={stage.status?.message} className="text-[13px]" />
        </span>
        <span
          className={cn(
            "text-sm font-semibold",
            status.status === "skipped" || status.status === "pending"
              ? "text-muted-foreground"
              : ""
          )}
        >
          {stage.node.name}
        </span>
        <span className="min-w-0 truncate text-xs text-muted-foreground">{stage.node.goal}</span>
        {expandable ? (
          <span className="ml-auto flex shrink-0 items-center gap-2 text-xs text-muted-foreground tabular-nums">
            {stage.batches.length} {stage.batches.length === 1 ? "batch" : "batches"} · {steps}{" "}
            steps
            <ChevronRightIcon
              className={cn("size-3.5 transition-transform duration-200", open && "rotate-90")}
            />
          </span>
        ) : null}
      </button>
      <AnimatePresence initial={false}>
        {open && expandable ? (
          <motion.div
            key="body"
            className="overflow-hidden pl-7"
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: "auto", opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            transition={{ duration: reduced ? 0 : 0.2, ease: "easeOut" }}
          >
            {stage.batches.map((batch) => (
              <Batch key={batch.batch.id} {...props} batch={batch} />
            ))}
            {planning ? (
              <p className="py-3 pl-2 text-sm" data-testid="planning">
                <Shimmer>Planning next batch…</Shimmer>
              </p>
            ) : null}
          </motion.div>
        ) : null}
      </AnimatePresence>
    </li>
  )
}

// ?expand=1 opens every group, the worst case for row count.
const expandGroups = new URLSearchParams(window.location.search).has("expand")

const niceSpans = [10, 20, 30, 60, 120, 300, 600, 1200, 1800, 3600, 7200, 21600].map(
  (seconds) => seconds * 1000
)

function Batch({
  batch,
  batchNumbers,
  entering,
  onCancelBatch,
  ...props
}: SpineProps & { batch: BatchView }) {
  const outstanding = batch.queued + batch.running > 0
  const now = useNow(outstanding)
  const origin = Date.parse(batch.batch.created_at)
  const steps = batch.rows.flatMap((row) => (row.type === "step" ? [row.step] : row.steps))
  const end = Math.max(
    ...steps.map((step) => (step.completed_at ? Date.parse(step.completed_at) : now))
  )
  // Stepped so finished bars only rescale when the batch outgrows its bucket.
  const span = niceSpans.find((span) => span >= end - origin) ?? end - origin
  const at = (time: number) => Math.min(100, Math.max(0, ((time - origin) / span) * 100))
  const nowStyle: React.CSSProperties & { "--now": number } = { "--now": at(now) }
  const [expanded, setExpanded] = React.useState(
    () => new Set(expandGroups ? steps.map((step) => step.id) : [])
  )
  // Rows take only primitives and stable step views, so untouched rows skip rendering.
  const line = (step: StepView, nested = false) => (
    <StepLine
      key={step.id}
      step={step}
      original={step.retry_of ? props.view.steps.get(step.retry_of) : undefined}
      nested={nested}
      selected={props.selected === step.id}
      entering={entering.has(step.id)}
      changed={props.changed.has(step.id)}
      origin={origin}
      span={span}
      onSelect={props.onSelect}
    />
  )

  return (
    <section
      className={cn(
        "pt-3",
        entering.has(batch.batch.id) &&
          "duration-180 motion-safe:animate-in motion-safe:fade-in motion-safe:slide-in-from-bottom-1"
      )}
      data-batch={batch.batch.id}
    >
      <div className="flex items-baseline gap-2 pb-1.5 pl-2 text-xs">
        <span className="shrink-0 font-medium text-muted-foreground">
          Batch {batchNumbers.get(batch.batch.id)}
        </span>
        <span className="min-w-0 text-pretty text-foreground/80">{batch.batch.rationale}</span>
        <span className="ml-auto flex shrink-0 items-center gap-2 text-muted-foreground tabular-nums">
          {outstanding ? `${batch.queued} queued · ${batch.running} running` : null}
          {outstanding ? (
            <CancelBatch batch={batch} onConfirm={() => onCancelBatch(batch.batch.id)} />
          ) : (
            <Status {...statuses.step[batch.status]} />
          )}
        </span>
      </div>
      <div className="divide-y divide-border/60 border-y border-border/60" style={nowStyle}>
        {batch.rows.flatMap((row) => {
          if (row.type === "step") return [line(row.step)]
          const open = row.steps.some((step) => expanded.has(step.id))
          return [
            <GroupLine
              key={`group:${row.id}`}
              row={row}
              open={open}
              entering={entering.has(row.id)}
              changed={props.changed.has(row.id)}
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

function CancelBatch({ batch, onConfirm }: { batch: BatchView; onConfirm: () => void }) {
  const [open, setOpen] = React.useState(false)
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger asChild>
        <Button size="xs" variant="ghost">
          Cancel batch
        </Button>
      </PopoverTrigger>
      <PopoverContent align="end" className="w-72 text-sm">
        <p>
          Stop {batch.queued} queued and {batch.running} running{" "}
          {batch.queued + batch.running === 1 ? "step" : "steps"}? Finished steps keep their
          results.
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
              onConfirm()
            }}
          >
            Cancel batch
          </Button>
        </div>
      </PopoverContent>
    </Popover>
  )
}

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
      className={cn(
        rowGrid,
        "w-full text-left hover:bg-muted/40",
        entering &&
          "duration-180 motion-safe:animate-in motion-safe:fade-in motion-safe:slide-in-from-bottom-1"
      )}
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
      <span className="text-right text-xs text-muted-foreground tabular-nums">
        {groupTiming(row.steps)}
      </span>
      <DurationBar steps={row.steps} status={row.status} origin={origin} span={span} />
    </button>
  )
}

const rowGrid =
  "grid h-9 grid-cols-[1rem_minmax(0,1fr)_6.5rem_6.5rem_9rem] items-center gap-3 px-2 [content-visibility:auto] [contain-intrinsic-size:auto_2.25rem]"

function groupTiming(steps: StepView[]) {
  const positions = steps.flatMap((step) => step.queue_position ?? [])
  if (positions.length) return `#${Math.min(...positions)}–#${Math.max(...positions)} in queue`
  const durations = steps.flatMap((step) =>
    step.started_at && step.completed_at
      ? [Date.parse(step.completed_at) - Date.parse(step.started_at)]
      : []
  )
  if (!durations.length) return null
  return `avg ${(durations.reduce((a, b) => a + b, 0) / durations.length / 1000).toFixed(1)}s`
}

function StepLine({
  step,
  original,
  nested,
  selected,
  entering,
  changed,
  origin,
  span,
  onSelect,
}: {
  step: StepView
  original?: StepView
  nested: boolean
  selected: boolean
  entering: boolean
  changed: boolean
  origin: number
  span: number
  onSelect: (step: string) => void
}) {
  const superseded = step.retriedBy.length > 0
  return (
    <div
      className={cn(
        rowGrid,
        "cursor-pointer hover:bg-muted/40",
        nested && "pl-7",
        selected && "bg-muted/70 hover:bg-muted/70",
        superseded && "text-muted-foreground opacity-60",
        entering &&
          "duration-180 motion-safe:animate-in motion-safe:fade-in motion-safe:slide-in-from-bottom-1"
      )}
      data-step={step.id}
      onClick={() => onSelect(step.id)}
    >
      <KindIcon kind={step.kind} />
      <span className="flex min-w-0 items-center gap-2">
        <button
          type="button"
          className="truncate font-mono text-[13px] outline-hidden focus-visible:underline"
          onClick={() => onSelect(step.id)}
        >
          {step.name}
        </button>
        {original ? (
          <button
            type="button"
            className="inline-flex shrink-0 items-center gap-1 text-xs text-muted-foreground hover:text-foreground"
            onClick={(event) => {
              event.stopPropagation()
              onSelect(original.id)
            }}
          >
            <RotateCcwIcon className="size-3" /> redo of {original.batch_id.split("-")[0]}
          </button>
        ) : null}
        {superseded ? <span className="shrink-0 text-xs">superseded</span> : null}
      </span>
      <StatusCell status={step.status} changed={changed} message={step.reason} />
      <StepTiming step={step} />
      <DurationBar steps={[step]} status={step.status} origin={origin} span={span} />
    </div>
  )
}

function StatusCell({
  status,
  changed,
  message,
}: {
  status: StepView["status"]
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

function StepTiming({ step }: { step: StepView }) {
  const now = useNow(step.status === "Running")
  let text: string | null = null
  if (step.status === "Queued") {
    text = step.queue_position
      ? `#${step.queue_position} in queue`
      : step.depends_on.length
        ? `after ${step.depends_on.join(", ")}`
        : null
  } else if (step.started_at) {
    const end = step.completed_at ? Date.parse(step.completed_at) : now
    text = `${Math.max(0, (end - Date.parse(step.started_at)) / 1000).toFixed(1)}s`
  }
  return (
    <span className="truncate text-right text-xs text-muted-foreground tabular-nums">{text}</span>
  )
}

// Live ends read the batch's --now, so the shared clock never re-renders rows.
function DurationBar({
  steps,
  status,
  origin,
  span,
}: {
  steps: StepView[]
  status: StepView["status"]
  origin: number
  span: number
}) {
  const at = (time: number) => `${Math.min(100, Math.max(0, ((time - origin) / span) * 100))}%`
  const times = (pick: (step: StepView) => string | undefined) =>
    steps.flatMap((step) => {
      const time = pick(step)
      return time ? [Date.parse(time)] : []
    })
  const created = at(Math.min(...times((step) => step.created_at)))
  const starts = times((step) => step.started_at)
  const ends = times((step) => step.completed_at)
  const started = starts.length ? at(Math.min(...starts)) : undefined
  const end = ends.length === steps.length ? at(Math.max(...ends)) : "calc(var(--now) * 1%)"
  return (
    <span
      aria-hidden
      className="relative h-1.5 overflow-hidden rounded-full bg-muted [contain:strict]"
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

function KindIcon({ kind }: { kind: StepView["kind"] }) {
  const Icon = kind === "subagent" ? BotIcon : SquareTerminalIcon
  return (
    <Icon
      className="size-3.5 shrink-0 text-muted-foreground"
      aria-label={kind === "subagent" ? "Sub-agent" : "Script"}
    />
  )
}

function Inspector({
  step,
  view,
  onSelect,
  onClose,
}: {
  step: StepView
  view: RunView
  onSelect: (step: string) => void
  onClose: () => void
}) {
  const reduced = useReducedMotion()
  const batch = view.stages
    .flatMap((stage) => stage.batches)
    .find((batch) => batch.batch.id === step.batch_id)
  const seconds = (from?: string, to?: string) =>
    from && to ? `${((Date.parse(to) - Date.parse(from)) / 1000).toFixed(1)}s` : "—"

  return (
    <motion.aside
      className="flex w-[27rem] shrink-0 flex-col overflow-y-auto border-l bg-background"
      initial={reduced ? false : { opacity: 0, x: 12 }}
      animate={{ opacity: 1, x: 0 }}
      exit={reduced ? { opacity: 0, transition: { duration: 0 } } : { opacity: 0, x: 12 }}
      transition={{ duration: reduced ? 0 : 0.16, ease: "easeOut" }}
      data-testid="inspector"
    >
      <div className="flex items-start gap-2 border-b px-4 py-3">
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-2">
            <KindIcon kind={step.kind} />
            <h2 className="truncate font-mono text-sm font-semibold">{step.name}</h2>
          </div>
          <div className="mt-1 flex items-center gap-2 text-xs text-muted-foreground">
            <Status {...statuses.step[step.status]} />
            <span>· {step.node_name}</span>
          </div>
        </div>
        <Button size="icon-sm" variant="ghost" aria-label="Close inspector" onClick={onClose}>
          <XIcon />
        </Button>
      </div>
      <Tabs defaultValue="overview" className="gap-0">
        <TabsList variant="line" className="h-10 px-4">
          <TabsTrigger value="overview">Overview</TabsTrigger>
          <TabsTrigger value="output">
            {step.kind === "subagent" ? "Transcript" : "Logs"}
          </TabsTrigger>
          <TabsTrigger value="files">Files</TabsTrigger>
        </TabsList>
        <TabsContent value="overview" className="flex flex-col gap-4 border-t px-4 py-4 text-sm">
          {step.status === "Failed" && step.reason ? (
            <p className="border-l-2 border-destructive pl-3 text-destructive">{step.reason}</p>
          ) : null}
          <Lineage step={step} view={view} onSelect={onSelect} />
          <dl className="grid grid-cols-[7rem_1fr] gap-x-3 gap-y-1.5 text-xs [&_dt]:text-muted-foreground">
            <dt>Batch</dt>
            <dd>{batch?.batch.rationale}</dd>
            <dt>Queued for</dt>
            <dd className="tabular-nums">{seconds(step.created_at, step.started_at)}</dd>
            <dt>Ran for</dt>
            <dd className="tabular-nums">{seconds(step.started_at, step.completed_at)}</dd>
            {step.model ? (
              <>
                <dt>Model</dt>
                <dd className="font-mono">{step.model}</dd>
              </>
            ) : null}
            {step.tokens ? (
              <>
                <dt>Tokens</dt>
                <dd className="tabular-nums">{step.tokens.toLocaleString()}</dd>
              </>
            ) : null}
          </dl>
          {step.result !== undefined ? (
            <div className="flex flex-col gap-1">
              <p className="text-xs text-muted-foreground">Result</p>
              <pre className="overflow-x-auto rounded-md bg-muted/60 p-3 font-mono text-xs">
                {JSON.stringify(step.result, null, 2)}
              </pre>
            </div>
          ) : null}
        </TabsContent>
        <TabsContent value="output" className="border-t px-4 py-4 font-mono text-xs leading-5">
          {step.kind === "subagent" ? (
            <>
              <p className="text-muted-foreground">user</p>
              <p className="mb-3">Summarize {step.name} in under 200 words.</p>
              <p className="text-muted-foreground">assistant</p>
              <p>{step.status === "Running" ? "…" : "Here are the key points…"}</p>
            </>
          ) : (
            <>
              <p>$ python3 {step.name}.py</p>
              <p className="text-muted-foreground">fetched 12 feeds in 0.8s</p>
            </>
          )}
        </TabsContent>
        <TabsContent value="files" className="border-t px-4 py-4 text-sm">
          {step.status === "Succeeded" ? (
            <ul className="divide-y text-xs">
              <li className="flex justify-between py-2 font-mono">
                out/{step.name}.md <span className="text-muted-foreground">4.1 KB</span>
              </li>
            </ul>
          ) : (
            <p className="text-xs text-muted-foreground">No files yet.</p>
          )}
        </TabsContent>
      </Tabs>
    </motion.aside>
  )
}

function Lineage({
  step,
  view,
  onSelect,
}: {
  step: StepView
  view: RunView
  onSelect: (step: string) => void
}) {
  const link = (id: string, label: string) => (
    <button
      key={id}
      type="button"
      className="inline-flex items-center gap-1 text-xs hover:underline"
      onClick={() => onSelect(id)}
    >
      <RotateCcwIcon className="size-3" />
      {label} <span className="font-mono">{view.steps.get(id)?.batch_id.split("-")[0]}</span>
    </button>
  )
  if (!step.retry_of && !step.retriedBy.length) return null
  return (
    <div className="flex flex-col items-start gap-1">
      {step.retry_of ? link(step.retry_of, "Redo of the attempt in") : null}
      {step.retriedBy.map((id) => link(id, "Superseded by the redo in"))}
    </div>
  )
}
