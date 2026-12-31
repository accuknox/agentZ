"use client"

import dynamic from "next/dynamic"
import { useQuery } from "@tanstack/react-query"
import { ArrowLeftIcon, RotateCcwIcon } from "lucide-react"
import { CodeBlock } from "@/components/ai-elements/code-block"
import { isBundledLanguage } from "@/components/ai-elements/message"
import { useUnsupported } from "@/components/cluster-features"
import { CopyButton } from "@/components/interior/copy-button"
import { Skeleton } from "@/components/ui/skeleton"
import { TabsContent } from "@/components/ui/tabs"
import { useLocalTime } from "@/features/preferences/use-local-time"
import { useNow } from "@/features/workflows/run-elapsed"
import type { StepsView } from "@/features/workflows/run-view"
import type { RunStep, StepInput, StepKind } from "@/lib/gateway/client"
import { getStepsOptions } from "@/lib/gateway/client/@tanstack/react-query.gen"
import { elapsedSeconds, formatDurationSeconds } from "@/lib/format"
import { cn } from "@/lib/utils"
import { Note, StepFiles, StepLog, TranscriptSkeleton, type StepSource } from "./run-files"

const StepTranscript = dynamic(
  () => import("./step-transcript").then((module) => module.StepTranscript),
  { loading: () => <TranscriptSkeleton /> }
)

export const stepTabs = {
  script: ["overview", "script", "logs", "files"],
  subagent: ["overview", "prompt", "transcript", "files"],
} as const satisfies Record<StepKind, readonly string[]>

export const stepTabLabels = {
  overview: "Overview",
  script: "Script",
  prompt: "Prompt",
  transcript: "Transcript",
  logs: "Logs",
  files: "Files",
}

export const panel = "flex flex-col gap-4 border-t px-4 py-4 text-sm"

export const definitions =
  "grid grid-cols-[6.5rem_1fr] gap-x-3 gap-y-1.5 text-xs [&_dt]:text-muted-foreground"

export function RunTime({ value, format = "LTS" }: { value?: string; format?: "LTS" | "lll" }) {
  const localTime = useLocalTime()
  if (!value) return "—"
  const date = localTime(value)
  return (
    <time dateTime={value} title={date.format("LLL")}>
      {date.format(format)}
    </time>
  )
}

/** StepLinks resolves the attempts a step refers to by id. */
type StepLinks = Pick<StepsView, "steps" | "supersededBy" | "batches">

type StepProps = {
  source: StepSource
  view: StepLinks
  step: RunStep
  onSelectStep: (step: string) => void
}

/** StepPanels holds the inspector tabs of one attempt. Each tab loads only once opened. */
export function StepPanels({ source, view, step, onSelectStep }: StepProps) {
  const reason = useUnsupported("StepFiles")
  const unavailable = reason ? <Note>{reason}</Note> : null
  return (
    <>
      <StepOverview view={view} step={step} onSelectStep={onSelectStep} />
      <TabsContent value={step.kind === "script" ? "script" : "prompt"} className={panel}>
        <StepDefinition source={source} step={step} />
      </TabsContent>
      <TabsContent value="transcript" className={panel}>
        {unavailable ?? <StepTranscript source={source} step={step} />}
      </TabsContent>
      <TabsContent value="logs" className={panel}>
        {unavailable ?? <StepLog source={source} step={step} />}
      </TabsContent>
      <TabsContent value="files" className={panel}>
        <StepFiles source={source} step={step} />
      </TabsContent>
    </>
  )
}

const span = (from?: string, to?: number) =>
  from && to ? formatDurationSeconds(elapsedSeconds(to - Date.parse(from))) : "—"

const instant = (value?: string) => (value ? Date.parse(value) : undefined)

function StepOverview({ view, step, onSelectStep }: Omit<StepProps, "source">) {
  const batchOf = (id: string) => {
    const batchId = view.steps.get(id)?.batch_id
    return view.batches.find(({ batch }) => batch.id === batchId)
  }
  const batch = batchOf(step.id)
  const supersededBy = view.supersededBy.get(step.id)
  // While a step waits or runs, its open span counts up on the shared clock.
  const now = useNow(step.status === "Queued" || step.status === "Running") || undefined
  const link = (id: string, label: string) => {
    const linked = batchOf(id)
    return (
      <button
        key={id}
        type="button"
        className="inline-flex items-center gap-1.5 text-left text-xs hover:underline"
        onClick={() => onSelectStep(id)}
      >
        <RotateCcwIcon className="size-3 shrink-0" />
        {label} <span className="font-mono">{view.steps.get(id)?.name ?? id}</span>
        {linked ? <span className="text-muted-foreground">in batch {linked.number}</span> : null}
      </button>
    )
  }

  return (
    <TabsContent value="overview" className={panel}>
      {step.reason && step.status !== "Queued" ? (
        <p
          className={cn(
            "text-pretty whitespace-pre-line",
            step.status === "Failed" &&
              !step.disposition &&
              "border-l-2 border-destructive pl-3 text-destructive"
          )}
        >
          {step.reason}
        </p>
      ) : null}
      {step.retry_of || step.retried_by?.length || supersededBy ? (
        <div className="flex flex-col items-start gap-1">
          {step.retry_of ? link(step.retry_of, "Redo of") : null}
          {step.retried_by?.map((id) => link(id, "Redone by"))}
          {supersededBy && !step.retried_by?.includes(supersededBy)
            ? link(supersededBy, "Superseded by")
            : null}
        </div>
      ) : null}
      <dl className={definitions}>
        <dt>Batch</dt>
        <dd className="text-pretty">
          {batch ? `${batch.number} · ${batch.batch.rationale}` : step.batch_id}
        </dd>
        <dt>Attempt</dt>
        <dd className="font-mono break-all">{step.id}</dd>
        {step.status === "Queued" ? (
          <>
            <dt>Waiting</dt>
            <dd>
              {step.queue_position ? `#${step.queue_position} in queue` : (step.reason ?? "—")}
            </dd>
          </>
        ) : null}
        <dt>Waited for</dt>
        <dd className="tabular-nums">
          {span(step.created_at, instant(step.started_at) ?? now ?? instant(step.completed_at))}
        </dd>
        <dt>Ran for</dt>
        <dd className="tabular-nums">
          {span(
            step.started_at,
            instant(step.completed_at) ?? (step.status === "Running" ? now : undefined)
          )}
        </dd>
        <dt>Started</dt>
        <dd className="tabular-nums">
          <RunTime value={step.started_at} />
        </dd>
        <dt>Completed</dt>
        <dd className="tabular-nums">
          <RunTime value={step.completed_at} />
        </dd>
        {step.exit_code !== undefined ? (
          <>
            <dt>Exit code</dt>
            <dd className="font-mono">{step.exit_code}</dd>
          </>
        ) : null}
        {step.tokens !== undefined ? (
          <>
            <dt>Tokens</dt>
            <dd className="tabular-nums">{step.tokens.toLocaleString("en-US")}</dd>
          </>
        ) : null}
        {step.model ? (
          <>
            <dt>Model</dt>
            <dd className="font-mono break-all">{step.model}</dd>
          </>
        ) : null}
        <dt>Timeout</dt>
        <dd className="tabular-nums">{formatDurationSeconds(step.timeout_seconds)}</dd>
        {step.depends_on.length ? (
          <>
            <dt>Depends on</dt>
            <dd className="font-mono">{step.depends_on.join(", ")}</dd>
          </>
        ) : null}
        {step.inputs?.length ? (
          <>
            <dt>Inputs</dt>
            <dd className="flex min-w-0 flex-col items-start gap-0.5">
              {step.inputs.map((input) => (
                <InputLine key={input.name} input={input} view={view} onSelect={onSelectStep} />
              ))}
            </dd>
          </>
        ) : null}
        {step.outputs.length ? (
          <>
            <dt>Outputs</dt>
            <dd className="font-mono">{step.outputs.map((output) => output.name).join(", ")}</dd>
          </>
        ) : null}
        {step.delivered !== undefined ? (
          <>
            <dt>Reported</dt>
            <dd>{step.delivered ? "Delivered to the agent" : "Not yet delivered"}</dd>
          </>
        ) : null}
      </dl>
      {step.result ? (
        <div className="flex flex-col gap-1">
          <p className="text-xs text-muted-foreground">Result</p>
          <pre className="max-h-96 overflow-auto rounded-md bg-muted/60 p-3 font-mono text-xs whitespace-pre-wrap">
            {step.result}
          </pre>
        </div>
      ) : null}
    </TabsContent>
  )
}

// An input names the exact attempt or upload it was resolved to when submitted.
function InputLine({
  input: { name, from },
  view,
  onSelect,
}: {
  input: StepInput
  view: StepLinks
  onSelect: (step: string) => void
}) {
  const file = from.log ? "log" : from.output
  let origin = <span className="font-mono">{from.step ? `${from.step}/${file}` : file}</span>
  if (from.upload)
    origin = (
      <span className="font-mono" title={from.upload}>
        upload {from.upload.slice(0, 12)}
      </span>
    )
  const producer = from.step_id
  if (producer)
    origin = (
      <button
        type="button"
        className="min-w-0 truncate text-left font-mono hover:underline"
        title={producer}
        onClick={() => onSelect(producer)}
      >
        {view.steps.get(producer)?.name ?? from.step ?? producer}/{file}
      </button>
    )
  return (
    <span className="flex max-w-full min-w-0 items-center gap-1.5">
      <span className="shrink-0 font-mono">{name}</span>
      <ArrowLeftIcon
        role="img"
        aria-label="from"
        className="size-[1em] shrink-0 text-muted-foreground"
      />
      {origin}
    </span>
  )
}

function scriptLanguage(interpreter: string) {
  const name = interpreter.slice(interpreter.lastIndexOf("/") + 1).replace(/[\d.]+$/, "")
  return isBundledLanguage(name) ? name : "shellscript"
}

/** StepDefinition shows the exact script or prompt an attempt ran, loaded on demand. */
function StepDefinition({ source, step }: { source: StepSource; step: RunStep }) {
  const detail = useQuery({
    ...getStepsOptions({
      headers: { "X-AgentZ-Workspace-ID": source.workspaceId },
      path: source.path,
      query: { step_id: [step.id], detail: true },
    }),
    select: (data) => data.steps.find((attempt) => attempt.id === step.id),
    // An attempt's definition never changes.
    staleTime: Infinity,
  })
  if (detail.isPending)
    return (
      <div role="status" aria-label="Loading definition" className="flex flex-col gap-3">
        <Skeleton className="h-3 w-40" />
        <Skeleton className="h-24 w-full" />
      </div>
    )
  if (detail.isError)
    return (
      <p className="text-sm text-destructive">
        Could not load the definition: {detail.error.message}
      </p>
    )
  const { script, subagent, environment } = detail.data ?? {}
  if (!script && !subagent) return <Note>The definition of this attempt is no longer stored.</Note>
  const text = script?.source ?? subagent?.prompt ?? ""
  return (
    <>
      <dl className={definitions}>
        {script ? (
          <>
            <dt>Interpreter</dt>
            <dd className="font-mono">{script.interpreter}</dd>
          </>
        ) : null}
        {subagent ? (
          <>
            <dt>Model</dt>
            <dd className="font-mono break-all">
              {subagent.model ?? step.model ?? "Sandbox default"}
            </dd>
          </>
        ) : null}
        {environment ? (
          <>
            <dt>Environment</dt>
            <dd className="font-mono break-all">{environment}</dd>
          </>
        ) : null}
      </dl>
      <div className="relative">
        <span className="absolute top-1.5 right-1.5 z-10">
          <CopyButton content={text} label={script ? "Copy script" : "Copy prompt"} />
        </span>
        {script ? (
          <CodeBlock code={script.source} language={scriptLanguage(script.interpreter)} />
        ) : (
          <pre className="overflow-x-auto rounded-md bg-muted/60 p-3 pr-10 font-mono text-xs leading-5 wrap-break-word whitespace-pre-wrap">
            {text}
          </pre>
        )}
      </div>
    </>
  )
}
