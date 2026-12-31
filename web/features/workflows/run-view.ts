import type {
  GetStepsResponse,
  RunBatch,
  RunStep,
  StepKind,
  StepStatus,
  WatchWorkflowRunEvent,
  Workflow,
  WorkflowNode,
  WorkflowDeliveryStatus,
  WorkflowRunDetail,
  WorkflowRunNodeStatus,
  WorkflowRunReason,
  WorkflowRunStatus,
} from "@/lib/gateway/client"

type StepState = {
  batches: ReadonlyMap<string, RunBatch>
  steps: ReadonlyMap<string, RunStep>
}

export type RunState = StepState & { run: WorkflowRunDetail }

export type StepRow =
  | { type: "step"; step: RunStep }
  | {
      type: "group"
      id: string
      label: string
      kind: StepKind
      status: Exclude<StepStatus, "Failed">
      steps: RunStep[]
    }

export type BatchView = {
  batch: RunBatch
  number: number
  status: StepStatus
  queued: number
  running: number
  rows: StepRow[]
}

export type StageView = {
  node: WorkflowNode
  status?: WorkflowRunNodeStatus
  batches: BatchView[]
  /** Steps in the stage, each counted once however often it was redone. */
  steps: number
  planning: boolean
}

type RunActivity = "planning" | "waiting-for-capacity"

export type StepsView = {
  steps: ReadonlyMap<string, RunStep>
  supersededBy: ReadonlyMap<string, string>
  /** Statuses of each step's latest attempt. */
  counts: Record<StepStatus, number>
  /** Attempts a redo replaced. */
  redone: number
  tokens: number
  batches: BatchView[]
}

export type RunView = Omit<StepsView, "tokens"> & {
  run: WorkflowRunDetail
  activity?: RunActivity
  detail?: string
  stages: StageView[]
  /** The orchestrator's tokens are known once the run has finished. */
  tokens: { total: number; orchestrator?: number; steps: number }
  firstFailure?: RunSelection
}

export type RunSelection = { stage: string; step?: string }

const activityLabels: Record<RunActivity, string> = {
  planning: "Planning next batch",
  "waiting-for-capacity": "Waiting for capacity",
}

const reasonLabels: Partial<Record<WorkflowRunReason, string>> = {
  TimedOut: "Timed out",
  Canceled: "Canceled",
  GatewayError: "Gateway error",
  Skipped: "Skipped",
}

const kindPlurals: Record<StepKind, string> = { script: "scripts", subagent: "sub-agents" }

export const active = (run: Pick<WorkflowRunDetail, "status">) =>
  run.status === "Pending" || run.status === "Running"

export const finished = (step: Pick<RunStep, "status">) =>
  step.status !== "Queued" && step.status !== "Running"

export const deliveryLabels: Record<WorkflowDeliveryStatus, string> = {
  Pending: "Delivery pending",
  Enqueued: "Queued for chat",
  Undeliverable: "Couldn’t deliver to chat",
  Quiet: "No message needed",
}

/** settled reports whether execution, accounting and delivery have all finished. */
export const settled = ({ run, steps }: RunState) =>
  !active(run) &&
  run.delivery_status !== "Pending" &&
  !run.orchestrator_tokens_pending &&
  steps.values().every(finished)

// Runs only move forward: waiting, then running, then finished.
const progress: Record<WorkflowRunStatus, number> = {
  Pending: 0,
  Running: 1,
  Succeeded: 2,
  Failed: 2,
  Canceled: 2,
  Unacked: 2,
}

export function createRunState(run: WorkflowRunDetail, steps: GetStepsResponse): RunState {
  return applyRunEvents({ run, batches: new Map(), steps: new Map() }, [steps])
}

// A record keeps the position it first arrived at, so batches stay in creation
// order and steps in submission order, as the gateway sends them. Records an
// event leaves out keep their object, so their rows can skip rendering. Stale
// records, from a lagging read or a replay, never undo newer ones: a step never
// unfinishes or loses a redo, though a running step queues again when the
// cluster recreates its pod.
export function applyRunEvents(
  state: RunState,
  events: readonly WatchWorkflowRunEvent[]
): RunState {
  let { run } = state
  const batches = new Map(state.batches)
  const steps = new Map(state.steps)
  for (const event of events) {
    if (event.run && progress[event.run.status] >= progress[run.status]) {
      const disposition = run.delivery_status
      run =
        disposition && disposition !== "Pending"
          ? { ...event.run, delivery_status: disposition }
          : event.run
    }
    for (const batch of event.batches) batches.set(batch.id, batch)
    for (const step of event.steps) {
      const held = steps.get(step.id)
      const stale =
        held &&
        ((finished(held) && !finished(step)) ||
          (step.retried_by?.length ?? 0) < (held.retried_by?.length ?? 0))
      if (!stale) steps.set(step.id, step)
    }
  }
  return { run, batches, steps }
}

// An attempt is superseded by the latest redo of it, or of the step it redoes.
function tally(steps: ReadonlyMap<string, RunStep>) {
  const supersededBy = new Map<string, string>()
  for (const step of steps.values()) {
    const redo =
      step.retried_by?.at(-1) ??
      (step.retry_of ? steps.get(step.retry_of)?.retried_by?.at(-1) : undefined)
    if (redo && redo !== step.id) supersededBy.set(step.id, redo)
  }
  const latest = (step: RunStep): RunStep => {
    const redo = supersededBy.get(step.id)
    const next = redo && steps.get(redo)
    return next ? latest(next) : step
  }
  const current = [...steps.values()].filter((step) => !supersededBy.has(step.id))
  const summary = {
    steps,
    supersededBy,
    counts: countStatuses(current),
    redone: supersededBy.size,
    tokens: steps.values().reduce((sum, step) => sum + (step.tokens ?? 0), 0),
  }
  return { summary, latest, current }
}

/** projectSteps lays out attempts outside a workflow: each batch as one connected component. */
export function projectSteps(state: StepState): StepsView {
  const { summary, latest } = tally(state.steps)
  const stepsByBatch = Map.groupBy(state.steps.values(), (step) => step.batch_id)
  return {
    ...summary,
    batches: state.batches
      .values()
      .map((batch, index) => {
        const steps = stepsByBatch.get(batch.id)
        return steps && batchView(batch, index + 1, steps, latest)
      })
      .filter((view) => view !== undefined)
      .toArray(),
  }
}

export function projectRun(workflow: Workflow, state: RunState): RunView {
  const { run } = state
  const { summary, latest, current } = tally(state.steps)
  const { counts, tokens } = summary
  const currentByNode = Map.groupBy(current, (step) => step.node_name)
  let activity: RunActivity | undefined
  if (run.status === "Running" && state.batches.size && !counts.Running)
    activity = counts.Queued ? "waiting-for-capacity" : "planning"
  let detail = run.reason === run.status ? undefined : reasonLabels[run.reason]
  if (run.quiet) detail = "No change"
  if (activity) detail = activityLabels[activity]

  // Historical runs from before definitions were frozen carry one without
  // nodes. They show the stages their status and steps recorded.
  const dropped = new Set([
    ...run.node_statuses.map((status) => status.name),
    ...[...state.steps.values()].flatMap((step) => step.node_name ?? []),
  ]).difference(new Set(workflow.nodes.map((node) => node.name)))
  const nodes = [
    ...workflow.nodes,
    ...[...dropped].map((name): WorkflowNode => ({
      name,
      instructions: "",
      goal: "",
      done_criteria: "",
    })),
  ]

  const batchesByNode = projectBatches(state, latest)
  const stages = nodes.map((node): StageView => {
    const status = run.node_statuses.find((status) => status.name === node.name)
    return {
      node,
      status,
      steps: currentByNode.get(node.name)?.length ?? 0,
      planning: activity === "planning" && status?.phase === "Running",
      batches: batchesByNode.get(node.name) ?? [],
    }
  })

  return {
    ...summary,
    run,
    activity,
    detail,
    stages,
    tokens: {
      total: (run.orchestrator_tokens ?? 0) + tokens,
      orchestrator: run.orchestrator_tokens,
      steps: tokens,
    },
    batches: stages.flatMap((stage) => stage.batches),
    firstFailure: firstFailure(stages, summary.supersededBy),
  }
}

function batchView(
  batch: RunBatch,
  number: number,
  steps: RunStep[],
  latest: (step: RunStep) => RunStep
): BatchView {
  const count = countStatuses(steps)
  const outcome = countStatuses(steps.map(latest))
  return {
    batch,
    number,
    status: batchPrecedence.find((status) => outcome[status] > 0) ?? "Succeeded",
    queued: count.Queued,
    running: count.Running,
    rows: groupRows(steps),
  }
}

function projectBatches(state: RunState, latest: (step: RunStep) => RunStep) {
  const stepsByBatch = Map.groupBy(state.steps.values(), (step) => step.batch_id)
  const batchesByNode = new Map<string | undefined, BatchView[]>()
  let number = 0
  for (const batch of state.batches.values()) {
    number++
    const steps = stepsByBatch.get(batch.id)
    if (!steps) continue
    for (const [node, group] of Map.groupBy(steps, (step) => step.node_name)) {
      const view = batchView(batch, number, group, latest)
      const batches = batchesByNode.get(node)
      if (batches) batches.push(view)
      else batchesByNode.set(node, [view])
    }
  }
  return batchesByNode
}

function firstFailure(
  stages: StageView[],
  supersededBy: ReadonlyMap<string, string>
): RunSelection | undefined {
  for (const stage of stages) {
    for (const { rows } of stage.batches) {
      for (const row of rows) {
        if (row.type === "step" && row.step.status === "Failed" && !supersededBy.has(row.step.id)) {
          return { stage: stage.node.name, step: row.step.id }
        }
      }
    }
    if (stage.status?.phase === "Failed") return { stage: stage.node.name }
  }
  return undefined
}

const batchPrecedence: StepStatus[] = ["Running", "Queued", "Failed", "Canceled", "Succeeded"]

function countStatuses(steps: RunStep[]) {
  const count: Record<StepStatus, number> = {
    Queued: 0,
    Running: 0,
    Succeeded: 0,
    Failed: 0,
    Canceled: 0,
  }
  for (const step of steps) count[step.status]++
  return count
}

const minGroupSize = 3

function groupRows(steps: RunStep[]): StepRow[] {
  const runs: { first: RunStep; steps: RunStep[] }[] = []
  for (const step of steps) {
    const last = runs.at(-1)
    if (last?.first.kind === step.kind && last.first.status === step.status) last.steps.push(step)
    else runs.push({ first: step, steps: [step] })
  }
  return runs.flatMap(({ first, steps }): StepRow[] =>
    first.status === "Failed" || steps.length < minGroupSize
      ? steps.map((step) => ({ type: "step", step }))
      : [
          {
            type: "group",
            id: first.id,
            label: groupLabel(first.kind, steps),
            kind: first.kind,
            status: first.status,
            steps,
          },
        ]
  )
}

function groupLabel(kind: StepKind, steps: RunStep[]) {
  const names = steps.map((step) => step.name)
  let prefix = names.reduce((common, name) => {
    let length = 0
    while (length < common.length && common[length] === name[length]) length++
    return common.slice(0, length)
  })
  prefix = prefix.slice(0, prefix.search(/[-_./ ][^-_./ ]*$/) + 1)
  return prefix ? `${prefix}*` : kindPlurals[kind]
}
