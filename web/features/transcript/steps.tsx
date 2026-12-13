"use client"

import { useMemo, useState, type ReactNode } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { ChevronRightIcon, InboxIcon, ListTreeIcon, type LucideIcon } from "lucide-react"
import { Shimmer } from "@/components/ai-elements/shimmer"
import { Status, statuses } from "@/components/status"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { useNow } from "@/features/workflows/run-elapsed"
import { finished, projectSteps, type StepsView } from "@/features/workflows/run-view"
import type { StepSource } from "@/features/workflows/runs/run-files"
import { Batch, KindIcon, stepStatus } from "@/features/workflows/runs/run-steps"
import { StepPanels, stepTabLabels, stepTabs } from "@/features/workflows/runs/step-inspector"
import type { GetStepsError, StepStatus } from "@/lib/gateway/client"
import { getStepsOptions } from "@/lib/gateway/client/@tanstack/react-query.gen"
import { elapsedSeconds, formatCompactNumber, formatDurationSeconds } from "@/lib/format"
import { cn } from "@/lib/utils"
import type { StepCall, ToolCall } from "./timeline"

const pollMs = 2_000
// The gateway reads at most this many attempts by id.
const maxAttempts = 500
const none: ReadonlySet<string> = new Set()

const plural = (count: number) => `${count} ${count === 1 ? "step" : "steps"}`

const attemptsOptions = (source: StepSource, step_id: string[]) =>
  getStepsOptions({
    headers: { "X-AgentZ-Workspace-ID": source.workspaceId },
    path: source.path,
    query: { step_id, limit: step_id.length },
  })

/** StepsCall shows the steps a run_steps call submitted, live, from submission to their results. */
export function StepsCall({
  call,
  steps,
  agentName,
  workspaceId,
  active,
  scope,
}: {
  call: ToolCall
  steps: StepCall
  agentName: string
  workspaceId: string
  active: boolean
  scope: string
}) {
  const source: StepSource | undefined =
    steps.scope && steps.scopeId
      ? { workspaceId, path: { agentName, scope: steps.scope, scopeId: steps.scopeId } }
      : undefined
  const submitted = steps.steps ?? []
  const reused = submitted.filter((step) => step.reused).length
  const started = submitted.length - reused
  let label = `Submitting ${plural(steps.names.length)}`
  if (started) label = `Started ${plural(started)}${reused ? ` · ${reused} reused` : ""}`
  else if (reused) label = `Reused ${plural(reused)}`
  const failure = call.status === "error" ? call.output : undefined
  const props = {
    icon: ListTreeIcon,
    label:
      !submitted.length && call.status === "running" && active ? <Shimmer>{label}</Shimmer> : label,
    scope: `${scope}:${call.key}`,
    note: failure ? (
      <p className="text-xs whitespace-pre-wrap text-destructive">{failure}</p>
    ) : !submitted.length && steps.names.length ? (
      <p className="font-mono text-xs text-muted-foreground">{steps.names.join(", ")}</p>
    ) : null,
  }
  if (!source || !submitted.length) return <Attempts {...props} />
  return <LiveAttempts {...props} source={source} ids={submitted.map((step) => step.id)} />
}

/** StepResults shows the attempts a step-result continuation delivered to the conversation. */
export function StepResults({
  source,
  ids,
  scope,
}: {
  source: StepSource
  ids: string[]
  scope: string
}) {
  const label = `Results of ${plural(ids.length)}`
  return <LiveAttempts icon={InboxIcon} label={label} source={source} ids={ids} scope={scope} />
}

type AttemptsProps = { icon: LucideIcon; label: ReactNode; scope: string; note?: ReactNode }

/** LiveAttempts follows the listed attempts until every one has finished. */
function LiveAttempts({
  source,
  ids,
  ...props
}: AttemptsProps & { source: StepSource; ids: readonly string[] }) {
  const { data, error } = useQuery({
    ...attemptsOptions(source, ids.slice(0, maxAttempts)),
    refetchInterval: ({ state }) =>
      state.status === "error" || state.data?.steps.every(finished) ? false : pollMs,
  })
  const view = useMemo(
    () =>
      data &&
      projectSteps({
        batches: new Map(data.batches.map((batch) => [batch.id, batch])),
        steps: new Map(data.steps.map((step) => [step.id, step])),
      }),
    [data]
  )
  const missing = view ? ids.filter((id) => !view.steps.has(id)).length : 0
  return <Attempts {...props} source={source} view={view} error={error} missing={missing} />
}

function Attempts({
  icon: Icon,
  label,
  scope,
  note,
  source,
  view,
  error,
  missing = 0,
}: AttemptsProps & {
  source?: StepSource
  view?: StepsView
  error?: GetStepsError | null
  missing?: number
}) {
  const queryClient = useQueryClient()
  const key = ["chatActivityEntry", scope]
  const [expanded, setExpanded] = useState(() => queryClient.getQueryData<boolean>(key) ?? false)
  const [selected, setSelected] = useState<string>()
  const expandable = Boolean(note || view?.batches.length || error || missing)
  return (
    <section aria-label="Steps" className="py-1 text-sm">
      <button
        type="button"
        aria-expanded={expandable ? expanded : undefined}
        disabled={!expandable}
        onClick={() => {
          setExpanded(!expanded)
          queryClient.setQueryData(key, !expanded)
        }}
        className="flex min-h-6 w-full min-w-0 items-center gap-1.5 rounded-md text-left text-muted-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background enabled:hover:text-foreground"
      >
        <Icon aria-hidden="true" className="size-4 shrink-0" />
        <span className="min-w-0 flex-1 truncate">{label}</span>
        {view ? <Progress view={view} /> : null}
        {expandable ? (
          <ChevronRightIcon
            aria-hidden="true"
            className={cn(
              "size-3 shrink-0 transition-transform duration-150 motion-reduce:transition-none",
              expanded && "rotate-90"
            )}
          />
        ) : null}
      </button>
      {expanded && expandable ? (
        <div className="ms-2 mt-2 flex flex-col gap-3 border-s ps-4">
          {note}
          {error ? (
            <p className="text-xs text-destructive">Could not load steps: {error.message}</p>
          ) : null}
          {missing ? (
            <p className="text-xs text-muted-foreground">
              {plural(missing)} no longer stored, so {missing === 1 ? "it" : "they"} cannot be
              inspected.
            </p>
          ) : null}
          {source && view ? (
            <>
              <Totals view={view} />
              {view.batches.map((batch) => (
                <Batch
                  key={batch.batch.id}
                  batch={batch}
                  timeoutSeconds={0}
                  entering={none}
                  changed={none}
                  supersededBy={view.supersededBy}
                  selectedStep={selected}
                  onSelectStep={setSelected}
                />
              ))}
              <StepSheet
                source={source}
                view={view}
                id={selected}
                onSelect={setSelected}
                onClose={() => setSelected(undefined)}
              />
            </>
          ) : null}
        </div>
      ) : null}
    </section>
  )
}

const outcomes: StepStatus[] = ["Failed", "Canceled", "Succeeded"]

// Outstanding work reads as counts, settled work as its worst outcome.
function Progress({ view: { counts, steps } }: { view: StepsView }) {
  const live = counts.Queued + counts.Running > 0
  const now = useNow(live)
  if (!steps.size) return <span className="shrink-0 text-xs">No longer stored</span>
  const times = [...steps.values()]
  const start = Math.min(...times.map((step) => Date.parse(step.created_at)))
  const end = live
    ? now
    : Math.max(...times.map((step) => Date.parse(step.completed_at ?? step.created_at)))
  const positions = times.flatMap((step) => step.queue_position ?? [])
  return (
    <span className="flex shrink-0 items-center gap-2 text-xs tabular-nums">
      {live ? (
        <span>
          {counts.Running} running · {counts.Queued} queued
          {positions.length ? ` · next #${Math.min(...positions)}` : ""}
        </span>
      ) : (
        <Status {...statuses.step[outcomes.find((status) => counts[status] > 0) ?? "Succeeded"]} />
      )}
      {end > start ? <span>{formatDurationSeconds(elapsedSeconds(end - start))}</span> : null}
    </span>
  )
}

function Totals({ view: { counts, redone, tokens } }: { view: StepsView }) {
  const total = Object.values(counts).reduce((sum, count) => sum + count, 0)
  const tallies = [
    counts.Failed && `${counts.Failed} failed`,
    counts.Canceled && `${counts.Canceled} canceled`,
    redone && `${redone} redone`,
    tokens && `${formatCompactNumber(tokens)} tokens`,
  ].filter(Boolean)
  return (
    <p
      className="text-xs text-muted-foreground tabular-nums"
      title="Each step counts once, by its latest attempt"
    >
      <span className="text-foreground">
        {counts.Succeeded}/{total}
      </span>{" "}
      succeeded
      {tallies.map((tally) => ` · ${tally}`)}
    </p>
  )
}

// After the row stops polling, only the open attempt needs delivery and retry updates.
function StepSheet({
  source,
  view,
  id,
  onSelect,
  onClose,
}: {
  source: StepSource
  view: StepsView
  id?: string
  onSelect: (id: string) => void
  onClose: () => void
}) {
  const [tab, setTab] = useState<string>("overview")
  const inView = id ? view.steps.get(id) : undefined
  const follow = id !== undefined && (!inView || view.steps.values().every(finished))
  const attempt = useQuery({
    ...attemptsOptions(source, id ? [id] : []),
    enabled: follow,
    staleTime: 0,
    refetchInterval: ({ state }) => (state.status === "error" ? false : pollMs),
  })
  const step = follow ? (attempt.data?.steps[0] ?? inView) : inView
  const tabs = step ? stepTabs[step.kind] : []
  return (
    <Sheet
      open={id !== undefined}
      onOpenChange={(open) => {
        if (!open) onClose()
      }}
    >
      <SheetContent size="md" className="gap-0 p-0">
        <SheetHeader>
          <SheetTitle className="flex min-w-0 items-center gap-2 text-sm">
            {step ? <KindIcon kind={step.kind} /> : null}
            <span className="truncate font-mono">{step?.name ?? id}</span>
          </SheetTitle>
          {step ? <Status {...stepStatus(step)} message={step.reason} /> : null}
        </SheetHeader>
        {step ? (
          <Tabs
            value={tabs.find((name) => name === tab) ?? "overview"}
            onValueChange={setTab}
            className="min-h-0 flex-1 gap-0 overflow-y-auto"
          >
            <TabsList variant="line" className="h-10 shrink-0 px-4">
              {tabs.map((name) => (
                <TabsTrigger key={name} value={name}>
                  {stepTabLabels[name]}
                </TabsTrigger>
              ))}
            </TabsList>
            <StepPanels source={source} view={view} step={step} onSelectStep={onSelect} />
          </Tabs>
        ) : (
          <p className="p-4 text-sm text-muted-foreground">
            {attempt.error ? `Could not load step: ${attempt.error.message}` : "Loading step…"}
          </p>
        )}
      </SheetContent>
    </Sheet>
  )
}
