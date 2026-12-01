import type {
  GetStepsResponse,
  RunBatch,
  RunStep,
  StepKind,
  StepStatus,
  WatchWorkflowRunEvent,
  Workflow,
  WorkflowNode,
  WorkflowRunDetail,
  WorkflowRunNodeStatus,
  WorkflowRunReason,
  WorkflowRunStatus,
} from "@/lib/gateway/client"

export type RunState = {
  run: WorkflowRunDetail
  batches: ReadonlyMap<string, RunBatch>
  steps: ReadonlyMap<string, RunStep>
}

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

export type RunView = {
  run: WorkflowRunDetail
  activity?: RunActivity
  detail?: string
  stages: StageView[]
  steps: ReadonlyMap<string, RunStep>
  supersededBy: ReadonlyMap<string, string>
  /** Statuses of each step's latest attempt. */
  counts: Record<StepStatus, number>
  /** Attempts a redo replaced. */
  redone: number
  tokens: number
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
}

const kindPlurals: Record<StepKind, string> = { script: "scripts", subagent: "sub-agents" }

export const active = (run: Pick<WorkflowRunDetail, "status">) =>
  run.status === "Pending" || run.status === "Running"

export const finished = (step: Pick<RunStep, "status">) =>
  step.status !== "Queued" && step.status !== "Running"

// Runs and steps only move forward: waiting, then running, then finished.
const progress = (status: StepStatus | WorkflowRunStatus) =>
  status === "Pending" || status === "Queued" ? 0 : status === "Running" ? 1 : 2

// A record that would move backward, or lose a redo, is older than the one held.
const stale = (next: RunStep, held: RunStep) =>
  progress(next.status) < progress(held.status) ||
  (next.retried_by?.length ?? 0) < (held.retried_by?.length ?? 0)

export function createRunState(run: WorkflowRunDetail, steps: GetStepsResponse): RunState {
  return applyRunEvents({ run, batches: new Map(), steps: new Map() }, [steps])
}

// A record keeps the position it first arrived at, so batches stay in creation
// order and steps in submission order, as the gateway sends them. Records an
// event leaves out keep their object, so their rows can skip rendering. Stale
// records, from a lagging read or a replay, never undo newer ones.
export function applyRunEvents(
  state: RunState,
  events: readonly WatchWorkflowRunEvent[]
): RunState {
  let { run } = state
  const batches = new Map(state.batches)
  const steps = new Map(state.steps)
  for (const event of events) {
    if (event.run && progress(event.run.status) >= progress(run.status)) run = event.run
    for (const batch of event.batches) batches.set(batch.id, batch)
    for (const step of event.steps) {
      const held = steps.get(step.id)
      if (!held || !stale(step, held)) steps.set(step.id, step)
    }
  }
  return { run, batches, steps }
}

export function projectRun(workflow: Workflow, state: RunState): RunView {
  const { run } = state
  const batches = [...state.batches.values()]
  const stepsByBatch = Map.groupBy(state.steps.values(), (step) => step.batch_id)
  // An attempt is superseded by the latest redo of it, or of the step it redoes.
  const supersededBy = new Map<string, string>()
  for (const step of state.steps.values()) {
    const latest =
      step.retried_by?.at(-1) ??
      (step.retry_of ? state.steps.get(step.retry_of)?.retried_by?.at(-1) : undefined)
    if (latest && latest !== step.id) supersededBy.set(step.id, latest)
  }
  const latest = (step: RunStep): RunStep => {
    const next = state.steps.get(supersededBy.get(step.id) ?? "")
    return next ? latest(next) : step
  }
  const current = [...state.steps.values()].filter((step) => !supersededBy.has(step.id))
  const counts = countStatuses(current)
  const currentByNode = Map.groupBy(current, (step) => step.node_name)
  const activity: RunActivity | undefined =
    run.status !== "Running" || !batches.length || counts.Running
      ? undefined
      : counts.Queued
        ? "waiting-for-capacity"
        : "planning"

  // A run that read the saved workflow keeps the stages it executed after an
  // edit drops or renames them.
  const dropped = new Set([
    ...run.node_statuses.map((status) => status.name),
    ...state.steps.values().map((step) => step.node_name),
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

  const stages = nodes.map((node): StageView => {
    const status = run.node_statuses.find((status) => status.name === node.name)
    return {
      node,
      status,
      steps: currentByNode.get(node.name)?.length ?? 0,
      planning: activity === "planning" && status?.phase === "Running",
      batches: batches.flatMap((batch, index) => {
        const steps = (stepsByBatch.get(batch.id) ?? []).filter(
          (step) => step.node_name === node.name
        )
        if (!steps.length) return []
        const count = countStatuses(steps)
        const outcome = countStatuses(steps.map((step) => latest(step)))
        return [
          {
            batch,
            number: index + 1,
            status: batchPrecedence.find((status) => outcome[status] > 0) ?? "Succeeded",
            queued: count.Queued,
            running: count.Running,
            rows: groupRows(steps),
          },
        ]
      }),
    }
  })

  return {
    run,
    activity,
    detail: activity
      ? activityLabels[activity]
      : run.reason === run.status
        ? undefined
        : reasonLabels[run.reason],
    stages,
    steps: state.steps,
    supersededBy,
    counts,
    redone: supersededBy.size,
    tokens: state.steps.values().reduce((sum, step) => sum + (step.tokens ?? 0), 0),
    firstFailure: firstFailure(stages, supersededBy),
  }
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
