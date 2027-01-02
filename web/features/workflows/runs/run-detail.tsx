"use client"

import * as React from "react"
import type { Route } from "next"
import dynamic from "next/dynamic"
import Link from "next/link"
import { useSearchParams } from "next/navigation"
import {
  ChevronRightIcon,
  MaximizeIcon,
  MessageSquareIcon,
  MinimizeIcon,
  XIcon,
} from "lucide-react"
import { toast } from "sonner"
import {
  active,
  deliveryLabels,
  projectRun,
  type RunView,
  type StageView,
} from "@/features/workflows/run-view"
import { RunElapsed } from "@/features/workflows/run-elapsed"
import { useLiveRun } from "@/features/workflows/use-live-run"
import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import { ValueFlash } from "@/components/interior/value-flash"
import { RelativeDateTime } from "@/components/relative-date-time"
import { Status, statuses } from "@/components/status"
import { UserAvatar } from "@/components/ui/avatar"
import { Button } from "@/components/ui/button"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Skeleton } from "@/components/ui/skeleton"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import type {
  Error,
  GetStepsResponse,
  RunStep,
  Workflow,
  WorkflowRunDetail,
  WorkflowRunNodePhase,
} from "@/lib/gateway/client"
import { useIsMobile } from "@/hooks/use-media-query"
import { formatCompactNumber, formatDurationSeconds } from "@/lib/format"
import { cn } from "@/lib/utils"
import { triggerIcons } from "./runs-table"
import { GraphSkeleton } from "../graph-skeleton"
import { RunFiles, type StepSource } from "./run-files"
import { shortRevision } from "../publication"
import { KindIcon, StageSpine, stageStatus, stepStatus, useSettled } from "./run-steps"
import { definitions, panel, RunTime, StepPanels, stepTabLabels, stepTabs } from "./step-inspector"

const graphLoading = (
  <div className="relative h-full min-h-[32rem]">
    <GraphSkeleton run />
  </div>
)

const RunGraph = dynamic(() => import("./run-graph"), { ssr: false, loading: () => graphLoading })

const headerFrame = "flex flex-col gap-2 border-b px-4 py-3 md:px-6"
const titleRow = "flex flex-wrap items-center gap-x-3 gap-y-2"
const factList =
  "flex flex-wrap gap-x-5 gap-y-1 text-xs text-muted-foreground [&_dd]:text-foreground [&>div]:flex [&>div]:min-w-0 [&>div]:items-center [&>div]:gap-1.5"

type RunDetailProps = {
  workspacePath: string
  workspaceId: string
  workflow: Workflow
  initialRun: WorkflowRunDetail
  initialSteps: GetStepsResponse
  stepsUnavailable: boolean
  trigger?: string
  cancelRunAction: () => Promise<Error | undefined>
}

const stageTabs = ["overview", "instructions"] as const

const stopNotices = {
  cancel: "Cancellation requested. The run may continue until its cluster confirms it.",
  delete: "Deletion requested. The run may continue until its cluster confirms it.",
} satisfies Record<NonNullable<WorkflowRunDetail["stop_requested"]>, string>

/** RunDetail shows a run live: a header over its stages, batches and steps, with the selection in an inspector. */
export function RunDetail({
  workspacePath,
  workspaceId,
  workflow,
  initialRun,
  initialSteps,
  stepsUnavailable,
  trigger,
  cancelRunAction,
}: RunDetailProps) {
  const { state, entering, changed, reconnecting } = useLiveRun(
    initialRun,
    initialSteps,
    workspaceId
  )
  const view = React.useMemo(() => projectRun(workflow, state), [workflow, state])
  const { run } = view
  // A run that was already over when the page opened lands on its first failure.
  // Phones only mark it. Their inspector is a full-height sheet that would hide
  // the steps, and the failed stage already shows its error inline.
  const [firstFailure] = React.useState(() => (active(run) ? undefined : view.firstFailure))
  const mobile = useIsMobile()
  const searchParams = useSearchParams()
  const stageParam = searchParams.get("stage")
  const stepParam = searchParams.get("step")
  const fallback = stageParam === null && stepParam === null ? firstFailure : undefined
  const step = view.steps.get(stepParam ?? fallback?.step ?? "")
  const stage = view.stages.find(
    (stage) => stage.node.name === (step?.node_name ?? stageParam ?? fallback?.stage)
  )
  const graph = searchParams.get("view") === "graph"
  const navigate = (edit: (params: URLSearchParams) => void) => {
    const params = new URLSearchParams(window.location.search)
    edit(params)
    window.history.pushState(null, "", `?${params}`)
  }
  const selectStage = (name: string) =>
    navigate((params) => {
      params.set("stage", name)
      params.delete("step")
    })
  const selectStep = (id: string) =>
    navigate((params) => {
      params.set("stage", view.steps.get(id)?.node_name ?? "")
      params.set("step", id)
    })

  const files: StepSource = {
    workspaceId,
    path: { agentName: run.agent_name, scope: "workflow", scopeId: run.name },
  }
  // Long transcripts and logs read better with the inspector over the steps.
  const [expanded, setExpanded] = React.useState(false)
  const covered = expanded && stage !== undefined && !mobile

  const stepId = step?.id
  React.useEffect(() => {
    if (stepId)
      document.querySelector(`[data-step="${stepId}"]`)?.scrollIntoView({ block: "nearest" })
  }, [stepId])

  return (
    <div className="flex min-h-0 flex-1 flex-col border-t">
      <RunHeader
        view={view}
        reconnecting={reconnecting}
        stepsUnavailable={stepsUnavailable && state.steps.size === 0}
        trigger={trigger}
        sessionHref={
          run.session_id
            ? (`${workspacePath}/agents/${encodeURIComponent(run.agent_name)}/sessions/${encodeURIComponent(run.session_id)}` as Route)
            : undefined
        }
        cancelRunAction={cancelRunAction}
        files={<RunFiles source={files} view={view} />}
      />
      <div className="flex min-h-0 flex-1">
        <Tabs
          value={graph ? "graph" : "steps"}
          onValueChange={(value) =>
            navigate((params) =>
              value === "graph" ? params.set("view", value) : params.delete("view")
            )
          }
          className={cn("min-w-0 flex-1 gap-0", covered && "hidden")}
        >
          <div className="shrink-0 border-b px-2 md:px-4">
            <TabsList variant="plain" className="h-9">
              <TabsTrigger value="steps">Steps</TabsTrigger>
              <TabsTrigger value="graph">Graph</TabsTrigger>
            </TabsList>
          </div>
          <TabsContent value="graph" className="min-h-0 text-base">
            <RunGraph
              view={view}
              edges={workflow.edges}
              entering={entering}
              selectedStage={stage?.node.name}
              selectedStep={step?.id}
              onSelectStage={selectStage}
              onSelectStep={selectStep}
            />
          </TabsContent>
          <TabsContent value="steps" className="min-h-0 overflow-y-auto text-base">
            <StageSpine
              stages={view.stages}
              timeoutSeconds={run.timeout_seconds}
              selectedStage={stage?.node.name}
              selectedStep={step?.id}
              supersededBy={view.supersededBy}
              entering={entering}
              changed={changed}
              onSelectStage={selectStage}
              onSelectStep={selectStep}
            />
          </TabsContent>
        </Tabs>
        <Inspector
          mobile={mobile}
          expanded={covered}
          onExpand={setExpanded}
          files={files}
          view={view}
          stage={mobile && fallback ? undefined : stage}
          step={step}
          tab={searchParams.get("tab")}
          onTabChange={(tab) =>
            navigate((params) =>
              tab === "overview" ? params.delete("tab") : params.set("tab", tab)
            )
          }
          onSelectStep={selectStep}
          onClose={() => {
            setExpanded(false)
            navigate((params) => {
              params.set("stage", "")
              params.delete("step")
            })
          }}
        />
      </div>
    </div>
  )
}

function RunHeader({
  view: { run, stages, counts, redone, tokens, activity, detail },
  reconnecting,
  stepsUnavailable,
  trigger,
  sessionHref,
  cancelRunAction,
  files,
}: {
  view: RunView
  reconnecting: boolean
  stepsUnavailable: boolean
  trigger?: string
  sessionHref?: Route
  cancelRunAction: () => Promise<Error | undefined>
  files: React.ReactNode
}) {
  const [canceling, startCancel] = React.useTransition()
  const shownDetail = useSettled(detail)
  const waiting = useSettled(activity === "waiting-for-capacity")
  const TriggerIcon = triggerIcons[run.trigger_type]
  const phases = Map.groupBy(stages, (stage) => stage.status?.phase)
  const stagesIn = (phase: WorkflowRunNodePhase) => phases.get(phase)?.length ?? 0
  const steps = Object.values(counts).reduce((sum, count) => sum + count, 0)
  const finished = !active(run)

  return (
    <header className={headerFrame}>
      <div className={titleRow}>
        <h2 className="min-w-0 truncate font-mono text-base font-semibold">{run.name}</h2>
        <span className="inline-flex items-center gap-1.5 text-sm">
          <Status {...statuses.run[run.status]} className="text-sm" />
          {shownDetail ? (
            <span
              className="text-muted-foreground"
              title={
                waiting
                  ? `Every remaining step is waiting for your organization's step quota.${run.timeout_seconds ? ` Queue time doesn't count toward the ${formatDurationSeconds(run.timeout_seconds)} timeout.` : ""}`
                  : undefined
              }
            >
              · {shownDetail}
            </span>
          ) : null}
        </span>
        <div className="ml-auto flex items-center gap-1">
          {finished ? null : <LiveIndicator reconnecting={reconnecting} />}
          {files}
          {sessionHref ? (
            <Button asChild size="sm" variant="ghost">
              <Link href={sessionHref}>
                <MessageSquareIcon /> Session
              </Link>
            </Button>
          ) : null}
          {finished || run.stop_requested ? null : (
            <HoldToConfirm
              size="sm"
              variant="outline"
              pending={canceling}
              pendingLabel="Canceling..."
              onConfirm={() =>
                startCancel(async () => {
                  const error = await cancelRunAction()
                  if (error) toast.error("Could not cancel run", { description: error.message })
                })
              }
            >
              Hold to cancel run
            </HoldToConfirm>
          )}
        </div>
      </div>
      {run.stop_requested || run.observed_at || stepsUnavailable ? (
        <p role="status" className="text-xs text-muted-foreground">
          {run.stop_requested ? stopNotices[run.stop_requested] : null}{" "}
          {run.observed_at ? (
            <>
              This cluster cannot be reached. Showing the run as last confirmed{" "}
              <RelativeDateTime value={run.observed_at} className="inline" />.{" "}
            </>
          ) : null}
          {stepsUnavailable ? "Its steps are kept on the cluster and could not be loaded." : null}
        </p>
      ) : null}
      <dl className={factList}>
        <div>
          <dt>Trigger</dt>
          <dd className="flex min-w-0 items-center gap-1">
            <TriggerIcon aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
            <span className="truncate">{trigger ?? run.trigger_type}</span>
          </dd>
        </div>
        {run.revision ? (
          <div>
            <dt>Version</dt>
            <dd>
              <code title={run.revision}>{shortRevision(run.revision)}</code>
            </dd>
          </div>
        ) : null}
        {run.scheduled_for ? (
          <div>
            <dt>Scheduled for</dt>
            <dd>
              <RunTime value={run.scheduled_for} format="lll" />
            </dd>
          </div>
        ) : null}
        <div>
          <dt>Started</dt>
          <dd>
            {run.started_at ? <RunTime value={run.started_at} format="lll" /> : "Not started"}
          </dd>
        </div>
        <div>
          <dt>Elapsed</dt>
          <dd>
            <RunElapsed {...run} />
          </dd>
        </div>
        {finished && run.delivery_status ? (
          <div>
            <dt>Result</dt>
            <dd>{deliveryLabels[run.delivery_status]}</dd>
          </div>
        ) : null}
        {run.canceled_by ? (
          <div>
            <dt>Canceled by</dt>
            <dd className="flex min-w-0 items-center gap-1.5">
              <UserAvatar {...run.canceled_by} className="size-5" />
              <span className="truncate">
                {run.canceled_by.name ?? run.canceled_by.email ?? run.canceled_by.id}
              </span>
              {run.completed_at ? <RelativeDateTime value={run.completed_at} /> : null}
            </dd>
          </div>
        ) : null}
        <div>
          <dt>Stages</dt>
          <dd className="tabular-nums">
            <ValueFlash value={stagesIn("Succeeded") + stagesIn("Skipped")} />/{stages.length}
            <Tally count={stagesIn("Failed")} label="failed" className="text-destructive" />
            <Tally count={stagesIn("Skipped")} label="skipped" />
            <Tally count={stagesIn("Unacked")} label="unacked" />
          </dd>
        </div>
        {steps ? (
          <div title="Each step counts once, by its latest attempt">
            <dt>Steps</dt>
            <dd className="tabular-nums">
              <ValueFlash value={counts.Succeeded} />/{steps}
              <Tally count={counts.Failed} label="failed" className="text-destructive" />
              <Tally count={counts.Canceled} label="canceled" />
              <Tally count={redone} label="redone" />
            </dd>
          </div>
        ) : null}
        {tokens.total ? (
          <div>
            <dt>Tokens</dt>
            <dd className="tabular-nums" title={tokens.total.toLocaleString("en-US")}>
              <ValueFlash value={tokens.total}>{formatCompactNumber(tokens.total)}</ValueFlash>
              {tokens.orchestrator === undefined ? (
                <span
                  className="text-muted-foreground"
                  title={
                    run.orchestrator_tokens_pending
                      ? "The orchestrator's tokens are added shortly after the run ends"
                      : undefined
                  }
                >
                  {" "}
                  · steps only
                </span>
              ) : tokens.steps ? (
                <span className="text-muted-foreground">
                  {" "}
                  · {formatCompactNumber(tokens.orchestrator)} orchestrator ·{" "}
                  {formatCompactNumber(tokens.steps)} steps
                </span>
              ) : null}
            </dd>
          </div>
        ) : null}
        <div>
          <dt>Timeout</dt>
          <dd className="tabular-nums">
            {run.timeout_seconds ? formatDurationSeconds(run.timeout_seconds) : "None"}
          </dd>
        </div>
      </dl>
      <Inputs inputs={run.inputs} />
      {finished && run.message && run.message !== run.status && !run.canceled_by ? (
        <p
          className={cn(
            "text-sm text-pretty",
            run.status === "Failed" &&
              run.reason !== "Canceled" &&
              "border-l-2 border-destructive pl-3 text-destructive"
          )}
        >
          {run.message}
        </p>
      ) : null}
    </header>
  )
}

/** RunDetailSkeleton holds the run header's rows, view tabs and the selected view's body. */
export function RunDetailSkeleton({ graph }: { graph: boolean }) {
  return (
    <div role="status" aria-label="Loading run" className="flex min-h-0 flex-1 flex-col border-t">
      <div className={headerFrame}>
        <div className={titleRow}>
          <Skeleton className="my-1 h-4 w-44" />
          <Skeleton className="h-4 w-24" />
          <Skeleton className="ml-auto h-7 w-20 rounded-md" />
        </div>
        <dl className={factList}>
          {(
            [
              ["Trigger", "w-16"],
              ["Started", "w-28"],
              ["Elapsed", "w-6"],
              ["Stages", "w-20"],
              ["Timeout", "w-8"],
            ] as const
          ).map(([label, width]) => (
            <div key={label}>
              <dt>{label}</dt>
              <dd className="flex min-w-0 items-center gap-1">
                {label === "Trigger" ? <Skeleton className="size-3.5 shrink-0" /> : null}
                <Skeleton className={cn("h-3", width)} />
              </dd>
            </div>
          ))}
        </dl>
        <div className="flex items-center gap-1.5">
          <Skeleton className="size-3.5 shrink-0" />
          <Skeleton className="h-4 w-10" />
          <Skeleton className="h-4 w-32" />
        </div>
      </div>
      <div className="flex min-h-0 flex-1">
        <div className="flex min-w-0 flex-1 flex-col">
          <div className="shrink-0 border-b px-2 md:px-4">
            <div className="flex h-9 items-center gap-4 px-2.5">
              <Skeleton className="h-4 w-10" />
              <Skeleton className="h-4 w-10" />
            </div>
          </div>
          {graph ? (
            <div className="min-h-0 flex-1">{graphLoading}</div>
          ) : (
            <div className="min-h-0 flex-1 overflow-y-auto">
              <div className="relative px-2 py-3 md:px-4">
                {Array.from({ length: 5 }, (_, index) => (
                  <div
                    key={index}
                    className="relative flex min-h-10 items-center gap-3 py-2 pr-2 pl-2.5 before:absolute before:inset-y-0 before:left-[1.05rem] before:w-px before:bg-border first:before:top-4 last:before:bottom-auto last:before:h-4"
                  >
                    <div className="relative flex w-24 shrink-0 items-center gap-1.5 sm:w-28">
                      <Skeleton className="size-3.5 rounded-full" />
                      <Skeleton className="h-3 w-16" />
                    </div>
                    <Skeleton className="h-4 w-40 max-w-1/3" />
                    <Skeleton className="hidden h-3 max-w-64 flex-1 sm:block" />
                    <Skeleton className="ml-auto h-3 w-12 shrink-0" />
                    <Skeleton className="size-3 shrink-0" />
                  </div>
                ))}
              </div>
            </div>
          )}
        </div>
      </div>
    </div>
  )
}

function Tally({ count, label, className }: { count: number; label: string; className?: string }) {
  if (!count) return null
  return (
    <span className={className ?? "text-muted-foreground"}>
      {" "}
      · {count} {label}
    </span>
  )
}

function Inputs({ inputs }: Pick<WorkflowRunDetail, "inputs">) {
  if (inputs === null) return null
  const compact = JSON.stringify(inputs)
  return (
    <details className="group text-xs">
      <summary className="flex cursor-pointer list-none items-center gap-1.5 text-muted-foreground [&::-webkit-details-marker]:hidden">
        <ChevronRightIcon className="size-3.5 shrink-0 transition-transform group-open:rotate-90" />
        Inputs
        <code className="min-w-0 truncate font-mono text-foreground group-open:hidden">
          {compact}
        </code>
      </summary>
      <pre className="mt-1.5 max-h-72 overflow-auto rounded-md bg-muted/60 p-3 font-mono">
        {JSON.stringify(inputs, null, 2)}
      </pre>
    </details>
  )
}

function LiveIndicator({ reconnecting }: { reconnecting: boolean }) {
  return (
    <span className="inline-flex items-center gap-1.5 text-xs text-muted-foreground" role="status">
      <span
        aria-hidden
        className={cn(
          "size-1.5 rounded-full",
          reconnecting
            ? "bg-warning"
            : "bg-success motion-safe:animate-[pulse_2.4s_ease-in-out_infinite]"
        )}
      />
      {reconnecting ? "Reconnecting..." : "Live"}
    </span>
  )
}

type InspectorProps = {
  files: StepSource
  view: RunView
  stage?: StageView
  step?: RunStep
  tab: string | null
  onTabChange: (tab: string) => void
  onSelectStep: (step: string) => void
}

function Inspector({
  mobile,
  expanded,
  onExpand,
  onClose,
  ...props
}: InspectorProps & {
  mobile: boolean
  expanded: boolean
  onExpand: (expanded: boolean) => void
  onClose: () => void
}) {
  const { stage, step } = props
  const title = step ? (
    <span className="flex min-w-0 items-center gap-2">
      <KindIcon kind={step.kind} />
      <span className="truncate font-mono">{step.name}</span>
    </span>
  ) : (
    <span className="truncate font-mono">{stage?.node.name}</span>
  )
  let status = stage ? <Status {...stageStatus(stage)} /> : null
  if (step) {
    status = (
      <span className="flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground">
        <Status {...stepStatus(step)} />
        {step.node_name ? <span className="truncate">· {step.node_name}</span> : null}
      </span>
    )
  }

  if (mobile) {
    return (
      <Sheet
        open={stage !== undefined}
        onOpenChange={(open) => {
          if (!open) onClose()
        }}
      >
        <SheetContent side="bottom" className="gap-0 p-0 data-[side=bottom]:h-svh">
          {stage ? (
            <>
              <SheetHeader>
                <SheetTitle className="text-sm">{title}</SheetTitle>
                {status}
              </SheetHeader>
              <InspectorTabs {...props} />
            </>
          ) : null}
        </SheetContent>
      </Sheet>
    )
  }

  return stage ? (
    <aside
      className={cn(
        "flex shrink-0 animate-in flex-col overflow-y-auto bg-background duration-150 ease-out fade-in-0 slide-in-from-right-3 max-md:hidden",
        expanded ? "flex-1" : "w-[26rem] border-l"
      )}
    >
      <div className="flex items-start gap-2 border-b px-4 py-3">
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <h3 className="flex min-w-0 text-sm font-semibold">{title}</h3>
          {status}
        </div>
        <Button
          size="icon-sm"
          variant="ghost"
          aria-label={expanded ? "Shrink inspector" : "Expand inspector"}
          aria-pressed={expanded}
          onClick={() => onExpand(!expanded)}
        >
          {expanded ? <MinimizeIcon /> : <MaximizeIcon />}
        </Button>
        <Button size="icon-sm" variant="ghost" aria-label="Close inspector" onClick={onClose}>
          <XIcon />
        </Button>
      </div>
      <InspectorTabs {...props} />
    </aside>
  ) : null
}

const tabLabels = { ...stepTabLabels, instructions: "Instructions" }

function InspectorTabs({
  files,
  view,
  stage,
  step,
  tab,
  onTabChange,
  onSelectStep,
}: InspectorProps) {
  const tabs = step ? stepTabs[step.kind] : stageTabs
  let content = stage ? <StageTabs stage={stage} /> : null
  if (step) {
    content = <StepPanels source={files} view={view} step={step} onSelectStep={onSelectStep} />
  }
  return (
    <Tabs
      value={tabs.find((name) => name === tab) ?? "overview"}
      onValueChange={onTabChange}
      className="min-h-0 flex-1 gap-0 overflow-y-auto"
    >
      <TabsList variant="plain" className="h-10 shrink-0 px-4">
        {tabs.map((name) => (
          <TabsTrigger key={name} value={name}>
            {tabLabels[name]}
          </TabsTrigger>
        ))}
      </TabsList>
      {content}
    </Tabs>
  )
}

function StageTabs({ stage: { node, status } }: { stage: StageView }) {
  return (
    <>
      <TabsContent value="overview" className={panel}>
        {status?.message ? (
          <p
            className={cn(
              "text-pretty whitespace-pre-line",
              status.phase === "Failed" && "border-l-2 border-destructive pl-3 text-destructive"
            )}
          >
            {status.message}
          </p>
        ) : null}
        <dl className={definitions}>
          <dt>Started</dt>
          <dd className="tabular-nums">
            <RunTime value={status?.started_at} />
          </dd>
          <dt>Completed</dt>
          <dd className="tabular-nums">
            <RunTime value={status?.completed_at} />
          </dd>
          <dt>Goal</dt>
          <dd className="text-pretty">{node.goal}</dd>
          <dt>Done when</dt>
          <dd className="text-pretty">{node.done_criteria}</dd>
        </dl>
      </TabsContent>
      <TabsContent value="instructions" className={panel}>
        <p className="text-pretty whitespace-pre-wrap">{node.instructions}</p>
        {node.preferred_skills?.length || node.preferred_tools?.length ? (
          <dl className={definitions}>
            {node.preferred_skills?.length ? (
              <>
                <dt>Skills</dt>
                <dd className="font-mono">{node.preferred_skills.join(", ")}</dd>
              </>
            ) : null}
            {node.preferred_tools?.length ? (
              <>
                <dt>Tools</dt>
                <dd className="font-mono">{node.preferred_tools.join(", ")}</dd>
              </>
            ) : null}
          </dl>
        ) : null}
      </TabsContent>
    </>
  )
}
