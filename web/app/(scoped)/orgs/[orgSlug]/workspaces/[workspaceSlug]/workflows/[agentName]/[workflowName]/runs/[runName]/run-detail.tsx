"use client"

import * as React from "react"
import type { Route } from "next"
import Link from "next/link"
import { useSearchParams } from "next/navigation"
import { AnimatePresence, motion, useReducedMotion } from "motion/react"
import { ChevronRightIcon, MessageSquareIcon, XIcon } from "lucide-react"
import { toast } from "sonner"
import { createRunState, projectRun, type StageView } from "@/components/blocks/workflow/run-view"
import { RunElapsed } from "@/components/blocks/workflow/run-elapsed"
import { HoldToConfirm } from "@/components/interior/hold-to-confirm"
import { Status, statuses } from "@/components/status"
import { Button } from "@/components/ui/button"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import {
  watchWorkflowRuns,
  type Error,
  type Workflow,
  type WorkflowRunDetail,
} from "@/lib/gateway/client"
import { getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import { useIsMobile } from "@/hooks/use-mobile"
import { dayjs, formatDurationSeconds } from "@/lib/format"
import { cn } from "@/lib/utils"
import { triggerIcons } from "../runs-table"

type RunDetailProps = {
  workspacePath: string
  workspaceId: string
  workflow: Workflow
  initialRun: WorkflowRunDetail
  trigger?: string
  cancelRunAction: () => Promise<Error | undefined>
}

const inspectorTabs = ["overview", "instructions"] as const
type InspectorTab = (typeof inspectorTabs)[number]

const active = (run: WorkflowRunDetail) => run.status === "Pending" || run.status === "Running"

/** Run detail: a header over the stage spine, with the selected stage in an inspector. */
export function RunDetail({
  workspacePath,
  workspaceId,
  workflow,
  initialRun,
  trigger,
  cancelRunAction,
}: RunDetailProps) {
  const { run, reconnecting } = useLiveRun(initialRun, workspaceId)
  const view = React.useMemo(
    () => projectRun(workflow, createRunState({ revision: 0, run, batches: [], steps: [] })),
    [workflow, run]
  )
  // A run that was already over when the page opened lands on its first failure.
  // Phones skip it: their inspector is a full-height sheet, and the failed stage
  // already shows its error inline.
  const [firstFailure] = React.useState(() => (active(initialRun) ? undefined : view.firstFailure))
  const mobile = useIsMobile()
  const searchParams = useSearchParams()
  const selected = searchParams.get("stage") ?? (mobile ? undefined : firstFailure?.stage)
  const tab = inspectorTabs.find((tab) => tab === searchParams.get("tab")) ?? "overview"
  const stage = view.stages.find((stage) => stage.node.name === selected)
  const navigate = (next: { stage?: string; tab?: InspectorTab }) => {
    const params = new URLSearchParams(window.location.search)
    params.set("stage", next.stage ?? "")
    if (next.tab && next.tab !== "overview") params.set("tab", next.tab)
    else params.delete("tab")
    window.history.pushState(null, "", `?${params}`)
  }

  return (
    <div className="flex min-h-0 flex-1 flex-col border-t">
      <RunHeader
        run={run}
        detail={view.detail}
        reconnecting={reconnecting}
        trigger={trigger}
        sessionHref={
          run.session_id
            ? (`${workspacePath}/agents/${encodeURIComponent(run.agent_name)}/sessions/${encodeURIComponent(run.session_id)}` as Route)
            : undefined
        }
        cancelRunAction={cancelRunAction}
      />
      <div className="flex min-h-0 flex-1">
        <StageSpine
          stages={view.stages}
          selected={stage?.node.name}
          onSelect={(name) => navigate({ stage: name, tab })}
        />
        <Inspector
          mobile={mobile}
          stage={stage}
          tab={tab}
          onTabChange={(tab) => navigate({ stage: stage?.node.name, tab })}
          onClose={() => navigate({})}
        />
      </div>
    </div>
  )
}

// A dropped stream retries quietly; the indicator changes only when it stays down.
const reconnectingAfterMs = 3000

function useLiveRun(initialRun: WorkflowRunDetail, workspaceId: string) {
  const [run, setRun] = React.useState(initialRun)
  const [reconnecting, setReconnecting] = React.useState(false)
  const live = active(run)

  React.useEffect(() => {
    if (!live) return
    const controller = new AbortController()
    let lost: number | undefined
    let failures = 0
    const connected = () => {
      window.clearTimeout(lost)
      lost = undefined
      failures = 0
      setReconnecting(false)
    }
    void (async () => {
      const baseUrl = await getGatewayBaseURL()
      while (!controller.signal.aborted) {
        // Every connection starts with the run's current state, so a reconnect resyncs.
        const { stream } = await watchWorkflowRuns({
          baseUrl,
          body: { run_names: [initialRun.name] },
          headers: { "X-AgentZ-Workspace-ID": workspaceId },
          path: { agentName: initialRun.agent_name, workflowName: initialRun.workflow_name },
          signal: controller.signal,
          onSseEvent: connected,
          sseMaxRetryAttempts: 1,
        })
        for await (const event of stream) {
          const next = event.workflow_runs.find((item) => item.name === initialRun.name)
          if (next) setRun(next)
        }
        lost ??= window.setTimeout(() => setReconnecting(true), reconnectingAfterMs)
        // The SDK's own backoff never resets, so retries are paced here instead.
        await new Promise((resolve) =>
          window.setTimeout(resolve, Math.min(1000 * 1.5 ** failures++, 10_000))
        )
      }
    })()
    return () => {
      controller.abort()
      window.clearTimeout(lost)
    }
  }, [live, initialRun.name, initialRun.agent_name, initialRun.workflow_name, workspaceId])

  return { run, reconnecting: live && reconnecting }
}

function RunHeader({
  run,
  detail,
  reconnecting,
  trigger,
  sessionHref,
  cancelRunAction,
}: {
  run: WorkflowRunDetail
  detail?: string
  reconnecting: boolean
  trigger?: string
  sessionHref?: Route
  cancelRunAction: () => Promise<Error | undefined>
}) {
  const [canceling, startCancel] = React.useTransition()
  const TriggerIcon = triggerIcons[run.trigger_type]
  const { total, succeeded, failed } = run.step_counts
  const finished = !active(run)

  return (
    <header className="flex flex-col gap-2 border-b px-4 py-3 md:px-6">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <h2 className="min-w-0 truncate font-mono text-base font-semibold">{run.name}</h2>
        <span className="inline-flex items-center gap-1.5 text-sm" data-testid="run-status">
          <Status {...statuses.run[run.status]} className="text-sm" />
          {detail ? <span className="text-muted-foreground">· {detail}</span> : null}
        </span>
        {finished ? null : <LiveIndicator reconnecting={reconnecting} />}
        <div className="ml-auto flex items-center gap-1">
          {sessionHref ? (
            <Button asChild size="sm" variant="ghost">
              <Link href={sessionHref}>
                <MessageSquareIcon /> Session
              </Link>
            </Button>
          ) : null}
          {finished ? null : (
            <HoldToConfirm
              size="sm"
              variant="outline"
              pending={canceling}
              pendingLabel="Canceling…"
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
      <dl className="flex flex-wrap gap-x-5 gap-y-1 text-xs text-muted-foreground [&_dd]:text-foreground [&>div]:flex [&>div]:min-w-0 [&>div]:items-center [&>div]:gap-1.5">
        <div>
          <dt>Trigger</dt>
          <dd className="flex min-w-0 items-center gap-1">
            <TriggerIcon aria-hidden className="size-3.5 shrink-0 text-muted-foreground" />
            <span className="truncate">{trigger ?? run.trigger_type}</span>
          </dd>
        </div>
        <div>
          <dt>Started</dt>
          <dd>
            {run.started_at ? (
              <time dateTime={run.started_at} title={dayjs(run.started_at).format("LLL")}>
                {dayjs(run.started_at).format("lll")}
              </time>
            ) : (
              "Not started"
            )}
          </dd>
        </div>
        <div>
          <dt>Elapsed</dt>
          <dd>
            <RunElapsed {...run} />
          </dd>
        </div>
        {total ? (
          <div>
            <dt>Steps</dt>
            <dd className="tabular-nums">
              {succeeded}/{total}
              {failed ? <span className="text-destructive"> · {failed} failed</span> : null}
            </dd>
          </div>
        ) : null}
        <div>
          <dt>Timeout</dt>
          <dd className="tabular-nums">{formatDurationSeconds(run.timeout_seconds)}</dd>
        </div>
      </dl>
      <Inputs inputs={run.inputs} />
      {finished && run.message ? (
        <p
          className={cn(
            "text-sm text-pretty",
            run.status === "Failed" &&
              run.reason !== "Canceled" &&
              "border-l-2 border-destructive pl-3 text-destructive"
          )}
          data-testid="run-message"
        >
          {run.message}
        </p>
      ) : null}
    </header>
  )
}

function Inputs({ inputs }: Pick<WorkflowRunDetail, "inputs">) {
  if (inputs === null) return null
  const compact = JSON.stringify(inputs)
  return (
    <details className="group text-xs" data-testid="run-inputs">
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
    <span
      className="inline-flex items-center gap-1.5 text-xs text-muted-foreground"
      data-testid="live"
      role="status"
    >
      <span
        aria-hidden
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

function StageSpine({
  stages,
  selected,
  onSelect,
}: {
  stages: StageView[]
  selected?: string
  onSelect: (stage: string) => void
}) {
  const [toggled, setToggled] = React.useState<Record<string, boolean>>({})
  return (
    <ol className="relative min-w-0 flex-1 overflow-y-auto px-2 py-3 md:px-4" data-testid="stages">
      {stages.map((stage) => (
        <StageRow
          key={stage.node.name}
          stage={stage}
          selected={stage.node.name === selected}
          open={toggled[stage.node.name] ?? stage.status?.phase !== "Succeeded"}
          onToggle={(open) => setToggled({ ...toggled, [stage.node.name]: open })}
          onSelect={onSelect}
        />
      ))}
    </ol>
  )
}

const notStarted = { status: "pending", label: "Not started" } as const

function stageStatus(stage: StageView) {
  return stage.status ? statuses.node[stage.status.phase] : notStarted
}

function stageDuration({ status }: StageView) {
  return status?.started_at && status.completed_at
    ? formatDurationSeconds(
        Math.ceil((Date.parse(status.completed_at) - Date.parse(status.started_at)) / 1000)
      )
    : undefined
}

function StageRow({
  stage,
  selected,
  open,
  onToggle,
  onSelect,
}: {
  stage: StageView
  selected: boolean
  open: boolean
  onToggle: (open: boolean) => void
  onSelect: (stage: string) => void
}) {
  const reduced = useReducedMotion()
  const status = stageStatus(stage)
  const message = stage.status?.message
  const failed = stage.status?.phase === "Failed"

  return (
    <li
      className={cn(
        "group/stage relative rounded-md before:absolute before:top-0 before:bottom-0 before:left-[1.05rem] before:w-px before:bg-border first:before:top-4 last:before:bottom-auto last:before:h-4",
        selected ? "bg-muted/70" : "hover:bg-muted/40"
      )}
      data-stage={stage.node.name}
      data-selected={selected || undefined}
    >
      <div className="flex min-h-10 items-center gap-2 pr-2">
        <button
          type="button"
          className="flex min-w-0 flex-1 items-center gap-3 rounded-md py-2 pl-2.5 text-left outline-hidden focus-visible:ring-2 focus-visible:ring-ring/60"
          aria-current={selected || undefined}
          onClick={() => onSelect(stage.node.name)}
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
          {stageDuration(stage)}
        </span>
        {message ? (
          <Button
            size="icon-xs"
            variant="ghost"
            aria-label={
              open ? `Hide ${stage.node.name} details` : `Show ${stage.node.name} details`
            }
            aria-expanded={open}
            onClick={() => onToggle(!open)}
          >
            <ChevronRightIcon className={cn("transition-transform", open && "rotate-90")} />
          </Button>
        ) : null}
      </div>
      <AnimatePresence initial={false}>
        {open && message ? (
          <motion.div
            key="message"
            className="overflow-hidden"
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: "auto", opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            transition={{ duration: reduced ? 0 : 0.2, ease: "easeOut" }}
          >
            <p
              className={cn(
                "mr-3 mb-2 ml-[7.375rem] text-sm text-pretty whitespace-pre-line sm:ml-[8.375rem]",
                failed
                  ? "border-l-2 border-destructive pl-3 text-destructive"
                  : "text-muted-foreground"
              )}
            >
              {message}
            </p>
          </motion.div>
        ) : null}
      </AnimatePresence>
    </li>
  )
}

function Inspector({
  mobile,
  stage,
  tab,
  onTabChange,
  onClose,
}: {
  mobile: boolean
  stage?: StageView
  tab: InspectorTab
  onTabChange: (tab: InspectorTab) => void
  onClose: () => void
}) {
  const reduced = useReducedMotion()

  if (mobile) {
    return (
      <Sheet
        open={stage !== undefined}
        onOpenChange={(open) => {
          if (!open) onClose()
        }}
      >
        <SheetContent
          side="bottom"
          className="gap-0 p-0 data-[side=bottom]:h-svh"
          data-testid="inspector"
        >
          {stage ? (
            <>
              <SheetHeader>
                <SheetTitle className="font-mono">{stage.node.name}</SheetTitle>
                <Status {...stageStatus(stage)} />
              </SheetHeader>
              <InspectorTabs stage={stage} tab={tab} onTabChange={onTabChange} />
            </>
          ) : null}
        </SheetContent>
      </Sheet>
    )
  }

  return (
    <AnimatePresence initial={false}>
      {stage ? (
        <motion.aside
          key="inspector"
          className="flex w-[26rem] shrink-0 flex-col overflow-y-auto border-l bg-background max-md:hidden"
          initial={reduced ? false : { opacity: 0, x: 12 }}
          animate={{ opacity: 1, x: 0 }}
          exit={reduced ? { opacity: 0, transition: { duration: 0 } } : { opacity: 0, x: 12 }}
          transition={{ duration: reduced ? 0 : 0.16, ease: "easeOut" }}
          data-testid="inspector"
        >
          <div className="flex items-start gap-2 border-b px-4 py-3">
            <div className="flex min-w-0 flex-1 flex-col gap-1">
              <h3 className="truncate font-mono text-sm font-semibold">{stage.node.name}</h3>
              <Status {...stageStatus(stage)} />
            </div>
            <Button size="icon-sm" variant="ghost" aria-label="Close inspector" onClick={onClose}>
              <XIcon />
            </Button>
          </div>
          <InspectorTabs stage={stage} tab={tab} onTabChange={onTabChange} />
        </motion.aside>
      ) : null}
    </AnimatePresence>
  )
}

function InspectorTabs({
  stage: { node, status },
  tab,
  onTabChange,
}: {
  stage: StageView
  tab: InspectorTab
  onTabChange: (tab: InspectorTab) => void
}) {
  const time = (value?: string) =>
    value ? (
      <time dateTime={value} title={dayjs(value).format("LLL")}>
        {dayjs(value).format("LTS")}
      </time>
    ) : (
      "—"
    )
  return (
    <Tabs
      value={tab}
      onValueChange={(value) =>
        onTabChange(inspectorTabs.find((tab) => tab === value) ?? "overview")
      }
      className="min-h-0 flex-1 gap-0 overflow-y-auto"
    >
      <TabsList variant="line" className="h-10 shrink-0 px-4">
        <TabsTrigger value="overview">Overview</TabsTrigger>
        <TabsTrigger value="instructions">Instructions</TabsTrigger>
      </TabsList>
      <TabsContent value="overview" className="flex flex-col gap-4 border-t px-4 py-4 text-sm">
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
        <dl className="grid grid-cols-[6.5rem_1fr] gap-x-3 gap-y-1.5 text-xs [&_dt]:text-muted-foreground">
          <dt>Started</dt>
          <dd className="tabular-nums">{time(status?.started_at)}</dd>
          <dt>Completed</dt>
          <dd className="tabular-nums">{time(status?.completed_at)}</dd>
          <dt>Goal</dt>
          <dd className="text-pretty">{node.goal}</dd>
          <dt>Done when</dt>
          <dd className="text-pretty">{node.done_criteria}</dd>
        </dl>
      </TabsContent>
      <TabsContent value="instructions" className="flex flex-col gap-4 border-t px-4 py-4 text-sm">
        <p className="text-pretty whitespace-pre-wrap">{node.instructions}</p>
        {node.preferred_skills?.length || node.preferred_tools?.length ? (
          <dl className="grid grid-cols-[6.5rem_1fr] gap-x-3 gap-y-1.5 text-xs [&_dt]:text-muted-foreground">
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
    </Tabs>
  )
}
