"use client"

import { useMemo, useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { ListTreeIcon } from "lucide-react"
import { Shimmer } from "@/components/ai-elements/shimmer"
import { Status, statuses } from "@/components/status"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { useNow } from "@/features/workflows/run-elapsed"
import { finished, projectSteps, type StepsView } from "@/features/workflows/run-view"
import type { StepSource } from "@/features/workflows/runs/run-files"
import { KindIcon, StepRows, stepStatus } from "@/features/workflows/runs/run-steps"
import { StepPanels, stepTabLabels, stepTabs } from "@/features/workflows/runs/step-inspector"
import type { StepStatus } from "@/lib/gateway/client"
import { getStepsOptions } from "@/lib/gateway/client/@tanstack/react-query.gen"
import { elapsedSeconds, formatDurationSeconds } from "@/lib/format"
import { ActivityEntry } from "./activity-entry"
import type { StepCall, ToolCall } from "./timeline"

const pollMs = 2_000
// The gateway reads at most this many attempts by id.
const maxAttempts = 500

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
  const entry = `${scope}:${call.key}`
  const failure = call.status === "error" ? call.output || "Step submission failed" : undefined
  if (!source || !submitted.length) {
    const label = `Submitting ${plural(steps.names.length)}`
    return (
      <ActivityEntry
        scope={entry}
        label="Steps"
        summary={
          failure ? (
            <StepError />
          ) : (
            <>
              <ListTreeIcon aria-hidden className="size-4 shrink-0" />
              <span className="flex-1 truncate">
                {active && call.status === "running" ? <Shimmer>{label}</Shimmer> : label}
              </span>
            </>
          )
        }
      >
        {failure ? (
          <p className="text-xs whitespace-pre-wrap text-destructive">{failure}</p>
        ) : steps.names.length ? (
          <p className="font-mono text-xs text-muted-foreground">{steps.names.join(", ")}</p>
        ) : null}
      </ActivityEntry>
    )
  }
  return (
    <StepResults
      source={source}
      ids={submitted.map((step) => step.id)}
      scope={entry}
      submission={{ failure, reused: submitted.filter((step) => step.reused).length }}
    />
  )
}

function StepError({ label = "Step submission failed" }: { label?: string }) {
  return <Status status="failed" label={label} className="me-auto text-sm" />
}

export function StepResults({
  source,
  ids,
  scope,
  submission,
}: {
  source: StepSource
  ids: string[]
  scope: string
  submission?: { failure?: string; reused: number }
}) {
  const [selected, setSelected] = useState<string>()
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
  const label = submission ? plural(ids.length) : `Results of ${plural(ids.length)}`
  let summary = <span className="flex-1">{label}</span>
  if (submission?.failure) summary = <StepError />
  else if (error) summary = <StepError label="Could not load steps" />
  else if (missing) summary = <StepError label={`${plural(missing)} unavailable`} />
  else if (view) summary = <Progress view={view} label={label} reused={submission?.reused} />
  return (
    <ActivityEntry label="Steps" scope={scope} summary={summary}>
      {view || error || submission?.failure ? (
        <>
          {submission?.failure ? (
            <p className="text-xs whitespace-pre-wrap text-destructive">{submission.failure}</p>
          ) : null}
          {error ? <p className="text-xs text-destructive">{error.message}</p> : null}
          {missing ? (
            <p className="text-xs text-muted-foreground">
              {plural(missing)} no longer stored, so {missing === 1 ? "it" : "they"} cannot be
              inspected.
            </p>
          ) : null}
          {view?.batches.map(({ batch, rows }) => (
            <StepRows
              key={batch.id}
              rows={rows}
              supersededBy={view.supersededBy}
              selectedStep={selected}
              onSelectStep={setSelected}
            />
          ))}
          {view ? (
            <StepSheet
              source={source}
              view={view}
              id={selected}
              onSelect={setSelected}
              onClose={() => setSelected(undefined)}
            />
          ) : null}
        </>
      ) : null}
    </ActivityEntry>
  )
}

const outcomes: StepStatus[] = ["Failed", "Running", "Queued", "Canceled"]

function Progress({ view, label, reused }: { view: StepsView; label: string; reused?: number }) {
  const { counts, steps, redone } = view
  const live = counts.Queued + counts.Running > 0
  const now = useNow(live)
  const times = [...steps.values()]
  const start = Math.min(...times.map((step) => Date.parse(step.created_at)))
  const end = live
    ? now
    : Math.max(...times.map((step) => Date.parse(step.completed_at ?? step.created_at)))
  const skipped = times.filter(
    (step) => step.disposition === "omitted" && !view.supersededBy.has(step.id)
  ).length
  const failed = counts.Failed - skipped
  const details = [
    failed && `${failed} failed`,
    skipped && `${skipped} skipped`,
    counts.Canceled && `${counts.Canceled} canceled`,
    counts.Running && `${counts.Running} running`,
    counts.Queued && `${counts.Queued} queued`,
    reused && `${reused} reused`,
    redone && `${redone} redone`,
  ].filter(Boolean)
  const status = outcomes.find((value) => counts[value]) ?? "Succeeded"
  const completed = reused !== undefined && status === "Succeeded" && !redone
  const summary = [completed ? `${label} completed` : label, ...details].join(" · ")
  return (
    <>
      <Status
        {...statuses.step[status]}
        label={summary}
        className="me-auto min-w-0 shrink text-sm font-normal whitespace-normal"
      />
      {end > start ? (
        <span className="shrink-0 text-xs tabular-nums">
          {formatDurationSeconds(elapsedSeconds(end - start))}
        </span>
      ) : null}
    </>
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
            <TabsList variant="plain" className="h-10 shrink-0 px-4">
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
            {attempt.error ? `Could not load step: ${attempt.error.message}` : "Loading step..."}
          </p>
        )}
      </SheetContent>
    </Sheet>
  )
}
