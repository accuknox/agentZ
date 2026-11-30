import type {
  JsonValue,
  Workflow,
  WorkflowNode,
  WorkflowRunDetail,
  WorkflowRunNodeStatus,
  WorkflowRunReason,
} from "@/lib/gateway/client"

// Batch and step shapes follow spec 02's step API. Swap them for the generated
// gateway types once the orchestration routes land.
export type StepKind = "script" | "subagent"
export type StepStatus = "Queued" | "Running" | "Succeeded" | "Failed" | "Canceled"

export type RunBatch = {
  id: string
  rationale: string
  created_at: string
}

export type RunStep = {
  id: string
  batch_id: string
  index: number
  name: string
  node_name: string
  kind: StepKind
  status: StepStatus
  reason?: string
  queue_position?: number
  depends_on: string[]
  retry_of?: string
  model?: string
  tokens?: number
  result?: JsonValue
  created_at: string
  started_at?: string
  completed_at?: string
}

export type RunSnapshot = {
  revision: number
  run: WorkflowRunDetail
  batches: RunBatch[]
  steps: RunStep[]
}

export type RunUpdate =
  | ({ type: "snapshot" } & RunSnapshot)
  | { type: "run"; revision: number; run: WorkflowRunDetail }
  | { type: "batch"; revision: number; batch: RunBatch }
  | { type: "step"; revision: number; step: RunStep }

type Versioned<T> = { revision: number; value: T }

export type RunState = {
  run: Versioned<WorkflowRunDetail>
  batches: ReadonlyMap<string, Versioned<RunBatch>>
  steps: ReadonlyMap<string, Versioned<RunStep>>
}

export type StepView = RunStep & { retriedBy: string[] }

export type StepRow =
  | { type: "step"; step: StepView }
  | {
      type: "group"
      id: string
      label: string
      kind: StepKind
      status: Exclude<StepStatus, "Failed">
      steps: StepView[]
    }

export type BatchView = {
  batch: RunBatch
  status: StepStatus
  queued: number
  running: number
  rows: StepRow[]
}

export type StageView = {
  node: WorkflowNode
  status?: WorkflowRunNodeStatus
  batches: BatchView[]
  planning: boolean
}

export type RunActivity = "planning" | "waiting-for-capacity"

export type RunView = {
  run: WorkflowRunDetail
  activity?: RunActivity
  detail?: string
  stages: StageView[]
  steps: ReadonlyMap<string, StepView>
  counts: Record<StepStatus, number>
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

export function createRunState(snapshot: RunSnapshot): RunState {
  return applyRunUpdates(
    {
      run: { revision: snapshot.revision, value: snapshot.run },
      batches: new Map(),
      steps: new Map(),
    },
    [{ type: "snapshot", ...snapshot }]
  )
}

// Every record keeps the newest revision it has seen, so duplicated, reordered
// and replayed updates converge, and a reconnect snapshot never rolls back
// events that arrived while it was being fetched.
export function applyRunUpdates(state: RunState, updates: readonly RunUpdate[]): RunState {
  let run = state.run
  const batches = new Map(state.batches)
  const steps = new Map(state.steps)
  const put = <T extends { id: string }>(
    records: Map<string, Versioned<T>>,
    revision: number,
    value: T
  ) => {
    if ((records.get(value.id)?.revision ?? -Infinity) < revision) {
      records.set(value.id, { revision, value })
    }
  }
  for (const update of updates) {
    switch (update.type) {
      case "snapshot":
        for (const batch of update.batches) put(batches, update.revision, batch)
        for (const step of update.steps) put(steps, update.revision, step)
        if (run.revision <= update.revision) run = { revision: update.revision, value: update.run }
        break
      case "run":
        if (run.revision <= update.revision) run = { revision: update.revision, value: update.run }
        break
      case "batch":
        put(batches, update.revision, update.batch)
        break
      case "step":
        put(steps, update.revision, update.step)
    }
  }
  return { run, batches, steps }
}

export function projectRun(workflow: Workflow, state: RunState): RunView {
  const run = state.run.value
  const batches = [...state.batches.values()]
    .map(({ value }) => value)
    .sort((a, b) => a.created_at.localeCompare(b.created_at) || a.id.localeCompare(b.id))
  const stepsByBatch = Map.groupBy(
    [...state.steps.values()].map(({ value }) => value).sort((a, b) => a.index - b.index),
    (step) => step.batch_id
  )
  const ordered = batches.flatMap((batch) => stepsByBatch.get(batch.id) ?? [])
  const retriedBy = new Map<string, string[]>()
  for (const { id, retry_of } of ordered) {
    if (retry_of) retriedBy.set(retry_of, [...(retriedBy.get(retry_of) ?? []), id])
  }
  const counts = countStatuses(ordered.filter((step) => !retriedBy.has(step.id)))
  const activity: RunActivity | undefined =
    run.status !== "Running" || !batches.length || counts.Running
      ? undefined
      : counts.Queued
        ? "waiting-for-capacity"
        : "planning"
  const steps = new Map<string, StepView>()

  const stages = workflow.nodes.map((node): StageView => {
    const status = run.node_statuses.find((status) => status.name === node.name)
    return {
      node,
      status,
      planning: activity === "planning" && status?.phase === "Running",
      batches: batches.flatMap((batch) => {
        const batchSteps = (stepsByBatch.get(batch.id) ?? [])
          .filter((step) => step.node_name === node.name)
          .map((step) => stepView(step, retriedBy.get(step.id) ?? []))
        if (!batchSteps.length) return []
        for (const step of batchSteps) steps.set(step.id, step)
        const count = countStatuses(batchSteps)
        return [
          {
            batch,
            status: batchPrecedence.find((status) => count[status] > 0) ?? "Succeeded",
            queued: count.Queued,
            running: count.Running,
            rows: groupRows(batchSteps),
          },
        ]
      }),
    }
  })

  return {
    run,
    activity,
    detail: activity ? activityLabels[activity] : reasonLabels[run.reason],
    stages,
    steps,
    counts,
    tokens: ordered.reduce((sum, step) => sum + (step.tokens ?? 0), 0),
    firstFailure: firstFailure(stages),
  }
}

// Records an update didn't touch keep their object, so their views stay
// identical across projections and memoized rows skip re-rendering.
const stepViews = new WeakMap<RunStep, StepView>()

function stepView(step: RunStep, retriedBy: string[]) {
  const cached = stepViews.get(step)
  if (cached && cached.retriedBy.join() === retriedBy.join()) return cached
  const view = { ...step, retriedBy }
  stepViews.set(step, view)
  return view
}

function firstFailure(stages: StageView[]): RunSelection | undefined {
  for (const stage of stages) {
    for (const { rows } of stage.batches) {
      for (const row of rows) {
        if (row.type === "step" && row.step.status === "Failed" && !row.step.retriedBy.length) {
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

function groupRows(steps: StepView[]): StepRow[] {
  const runs: { first: StepView; steps: StepView[] }[] = []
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
            label: groupLabel(steps),
            kind: first.kind,
            status: first.status,
            steps,
          },
        ]
  )
}

function groupLabel(steps: StepView[]) {
  const names = steps.map((step) => step.name)
  let prefix = names.reduce((common, name) => {
    let length = 0
    while (length < common.length && common[length] === name[length]) length++
    return common.slice(0, length)
  })
  prefix = prefix.slice(0, prefix.search(/[-_./ ][^-_./ ]*$/) + 1)
  if (prefix) return `${prefix}*`
  return steps[0]?.kind === "script" ? "scripts" : "sub-agents"
}
