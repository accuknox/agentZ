import assert from "node:assert/strict"
import { test } from "node:test"
import type { Workflow, WorkflowRunDetail } from "@/lib/gateway/client"
import {
  applyRunUpdates,
  createRunState,
  projectRun,
  type BatchView,
  type RunBatch,
  type RunSnapshot,
  type RunStep,
  type RunUpdate,
  type RunView,
  type StepStatus,
} from "./run-view"

const workflow: Workflow = {
  lock: { locked: false, version: 1 },
  agent_name: "researcher",
  workflow_name: "digest",
  title: "Digest",
  summary: "",
  nodes: ["collect", "summarize", "report"].map((name) => ({
    name,
    instructions: "",
    goal: "",
    done_criteria: "",
  })),
  edges: [],
  created_at: "2026-11-30T00:00:00Z",
  updated_at: "2026-11-30T00:00:00Z",
}

const run: WorkflowRunDetail = {
  name: "digest-1",
  agent_name: "researcher",
  workflow_name: "digest",
  trigger_type: "Schedule",
  inputs: {},
  timeout_seconds: 3600,
  status: "Running",
  reason: "SessionRunning",
  message: "",
  created_at: "2026-11-30T00:00:00Z",
  node_statuses: [{ name: "collect", phase: "Running", message: "" }],
  step_counts: { total: 1, running: 1, succeeded: 0, failed: 0 },
}

function batch(id: string, created_at: string): RunBatch {
  return { id, rationale: `why ${id}`, created_at }
}

function step(id: string, overrides: Partial<RunStep> = {}): RunStep {
  return {
    id,
    batch_id: "b1",
    index: 0,
    name: id,
    node_name: "collect",
    kind: "script",
    status: "Succeeded",
    depends_on: [],
    created_at: "2026-11-30T00:01:00Z",
    ...overrides,
  }
}

function snapshot(overrides: Partial<RunSnapshot> = {}): RunSnapshot {
  return { revision: 1, run, batches: [], steps: [], ...overrides }
}

function outline(view: RunView) {
  return view.stages.map((stage) => ({
    stage: stage.node.name,
    batches: stage.batches.map((b) => ({
      batch: b.batch.id,
      steps: b.rows.flatMap((row) => (row.type === "step" ? [row.step.id] : [row.label])),
    })),
  }))
}

function stepStatuses(view: RunView) {
  return view.stages
    .flatMap((stage) =>
      stage.batches.flatMap((b) =>
        b.rows.flatMap((row) => (row.type === "step" ? [row.step] : row.steps))
      )
    )
    .map((s) => [s.id, s.status])
}

test("a snapshot projects stages in definition order, batches in creation order and steps in submission order", () => {
  const view = projectRun(
    workflow,
    createRunState(
      snapshot({
        batches: [batch("late", "2026-11-30T00:05:00Z"), batch("early", "2026-11-30T00:01:00Z")],
        steps: [
          step("fetch-b", { batch_id: "early", index: 1 }),
          step("fetch-a", { batch_id: "early", index: 0, status: "Failed" }),
          step("digest", { batch_id: "late", node_name: "summarize" }),
          step("dedupe", { batch_id: "late", index: 0, status: "Failed" }),
        ],
      })
    )
  )

  assert.deepEqual(outline(view), [
    {
      stage: "collect",
      batches: [
        { batch: "early", steps: ["fetch-a", "fetch-b"] },
        { batch: "late", steps: ["dedupe"] },
      ],
    },
    { stage: "summarize", batches: [{ batch: "late", steps: ["digest"] }] },
    { stage: "report", batches: [] },
  ])
  assert.equal(view.stages[0]?.status?.phase, "Running")
  assert.equal(view.stages[1]?.status, undefined)
})

test("events keyed by id apply idempotently, whatever their order", () => {
  const start = createRunState(snapshot())
  const created: RunUpdate = {
    type: "batch",
    revision: 2,
    batch: batch("b1", "2026-11-30T00:01:00Z"),
  }
  const queued: RunUpdate = {
    type: "step",
    revision: 3,
    step: step("fetch", { status: "Queued", queue_position: 2 }),
  }
  const running: RunUpdate = {
    type: "step",
    revision: 4,
    step: step("fetch", { status: "Running" }),
  }
  const succeeded: RunUpdate = { type: "step", revision: 5, step: step("fetch") }
  const finished: RunUpdate = {
    type: "run",
    revision: 6,
    run: { ...run, status: "Succeeded", reason: "Succeeded" },
  }

  const inOrder = projectRun(
    workflow,
    applyRunUpdates(start, [created, queued, running, succeeded, finished])
  )
  const shuffled = projectRun(
    workflow,
    applyRunUpdates(start, [finished, running, succeeded, queued, created, succeeded])
  )

  assert.deepEqual(shuffled, inOrder)
  assert.equal(inOrder.run.status, "Succeeded")
  assert.deepEqual(stepStatuses(inOrder), [["fetch", "Succeeded"]])
})

test("a reconnect snapshot fills missed events without rolling back newer ones", () => {
  const live = applyRunUpdates(
    createRunState(
      snapshot({
        batches: [batch("b1", "2026-11-30T00:01:00Z")],
        steps: [step("a", { status: "Queued" })],
      })
    ),
    [{ type: "step", revision: 9, step: step("b", { index: 1, status: "Succeeded" }) }]
  )

  const reconciled = applyRunUpdates(live, [
    {
      type: "snapshot",
      ...snapshot({
        revision: 8,
        run: { ...run, node_statuses: [{ name: "collect", phase: "Succeeded", message: "" }] },
        batches: [batch("b1", "2026-11-30T00:01:00Z")],
        steps: [
          step("a", { status: "Failed", reason: "exit 1" }),
          step("b", { index: 1, status: "Running" }),
          step("c", { index: 2, status: "Running" }),
        ],
      }),
    },
  ])

  assert.deepEqual(stepStatuses(projectRun(workflow, reconciled)), [
    ["a", "Failed"],
    ["b", "Succeeded"],
    ["c", "Running"],
  ])
  assert.equal(projectRun(workflow, reconciled).stages[0]?.status?.phase, "Succeeded")
})

test("runs of three or more alike steps collapse into one row, failures never do", () => {
  const steps = (
    [
      ["summarize-01", "subagent", "Succeeded"],
      ["summarize-02", "subagent", "Succeeded"],
      ["summarize-03", "subagent", "Succeeded"],
      ["summarize-04", "subagent", "Succeeded"],
      ["summarize-05", "subagent", "Failed"],
      ["summarize-06", "subagent", "Failed"],
      ["summarize-07", "subagent", "Failed"],
      ["summarize-08", "subagent", "Running"],
      ["summarize-09", "subagent", "Running"],
      ["lint", "script", "Running"],
      ["fetch", "script", "Queued"],
      ["parse", "script", "Queued"],
      ["render", "script", "Queued"],
    ] as const
  ).map(([name, kind, status], index) => step(name, { index, kind, status }))

  const view = projectRun(
    workflow,
    createRunState(snapshot({ batches: [batch("b1", "2026-11-30T00:01:00Z")], steps }))
  )

  assert.deepEqual(
    view.stages[0]?.batches[0]?.rows.map((row) =>
      row.type === "step" ? row.step.name : `${row.label} ×${row.steps.length} ${row.status}`
    ),
    [
      "summarize-* ×4 Succeeded",
      "summarize-05",
      "summarize-06",
      "summarize-07",
      "summarize-08",
      "summarize-09",
      "lint",
      "scripts ×3 Queued",
    ]
  )
})

test("a batch is running while any step runs, queued while all outstanding steps queue, else its worst outcome", () => {
  const cases: [StepStatus[], BatchView["status"], number, number][] = [
    [["Queued", "Running", "Failed"], "Running", 1, 1],
    [["Queued", "Succeeded", "Queued"], "Queued", 2, 0],
    [["Succeeded", "Canceled", "Succeeded"], "Canceled", 0, 0],
    [["Canceled", "Failed", "Succeeded"], "Failed", 0, 0],
    [["Succeeded", "Succeeded"], "Succeeded", 0, 0],
  ]
  for (const [statuses, status, queued, running] of cases) {
    const view = projectRun(
      workflow,
      createRunState(
        snapshot({
          batches: [batch("b1", "2026-11-30T00:01:00Z")],
          steps: statuses.map((status, index) => step(`s${index}`, { index, status })),
        })
      )
    )
    const derived = view.stages[0]?.batches[0]
    assert.deepEqual(
      { status: derived?.status, queued: derived?.queued, running: derived?.running },
      { status, queued, running },
      statuses.join()
    )
  }
})

test("the run explains why it is waiting, and why it ended", () => {
  const derive = (overrides: Partial<WorkflowRunDetail>, statuses: StepStatus[]) => {
    const view = projectRun(
      workflow,
      createRunState(
        snapshot({
          run: { ...run, ...overrides },
          batches: statuses.length ? [batch("b1", "2026-11-30T00:01:00Z")] : [],
          steps: statuses.map((status, index) => step(`s${index}`, { index, status })),
        })
      )
    )
    return {
      activity: view.activity,
      detail: view.detail,
      planning: view.stages.filter((stage) => stage.planning).map((stage) => stage.node.name),
    }
  }

  assert.deepEqual(derive({}, ["Succeeded", "Failed"]), {
    activity: "planning",
    detail: "Planning next batch",
    planning: ["collect"],
  })
  assert.deepEqual(derive({}, ["Succeeded", "Queued", "Queued"]), {
    activity: "waiting-for-capacity",
    detail: "Waiting for capacity",
    planning: [],
  })
  assert.deepEqual(derive({}, ["Queued", "Running"]), {
    activity: undefined,
    detail: undefined,
    planning: [],
  })
  assert.deepEqual(derive({}, []), { activity: undefined, detail: undefined, planning: [] })
  assert.deepEqual(derive({ status: "Failed", reason: "TimedOut" }, ["Succeeded"]), {
    activity: undefined,
    detail: "Timed out",
    planning: [],
  })
  assert.deepEqual(
    derive({ status: "Failed", reason: "Canceled" }, ["Canceled"]).detail,
    "Canceled"
  )
  assert.deepEqual(derive({ status: "Failed", reason: "Failed" }, ["Failed"]).detail, undefined)
})

const repaired = snapshot({
  batches: [
    batch("b1", "2026-11-30T00:01:00Z"),
    batch("b2", "2026-11-30T00:02:00Z"),
    batch("b3", "2026-11-30T00:03:00Z"),
  ],
  steps: [
    step("a", { status: "Failed", kind: "subagent", tokens: 100 }),
    step("b", { index: 1, kind: "subagent", tokens: 50 }),
    step("a-redo", { batch_id: "b2", status: "Failed", retry_of: "a", tokens: 20 }),
    step("a-redo-2", { batch_id: "b3", retry_of: "a-redo", tokens: 10 }),
  ],
})

test("redo lineage links both ways and only the latest attempt counts", () => {
  const view = projectRun(workflow, createRunState(repaired))

  assert.deepEqual(
    [...view.steps.values()].map((s) => [s.id, s.retry_of, s.retriedBy]),
    [
      ["a", undefined, ["a-redo"]],
      ["b", undefined, []],
      ["a-redo", "a", ["a-redo-2"]],
      ["a-redo-2", "a-redo", []],
    ]
  )
  assert.deepEqual(view.counts, { Queued: 0, Running: 0, Succeeded: 2, Failed: 0, Canceled: 0 })
  assert.equal(view.tokens, 180)
})

test("a legacy run without batches renders stages only and selects its failed stage", () => {
  const view = projectRun(
    workflow,
    createRunState(
      snapshot({
        run: {
          ...run,
          status: "Failed",
          reason: "Failed",
          node_statuses: [
            { name: "collect", phase: "Succeeded", message: "" },
            { name: "summarize", phase: "Failed", message: "No sources" },
          ],
        },
      })
    )
  )

  assert.deepEqual(
    view.stages.map((stage) => [stage.node.name, stage.status?.phase, stage.batches.length]),
    [
      ["collect", "Succeeded", 0],
      ["summarize", "Failed", 0],
      ["report", undefined, 0],
    ]
  )
  assert.equal(view.activity, undefined)
  assert.deepEqual(view.firstFailure, { stage: "summarize" })
})

test("the first failure is the earliest failed step nobody redid, else the earliest failed stage", () => {
  const failedRun = {
    ...run,
    status: "Failed",
    reason: "Failed",
    node_statuses: [
      { name: "collect", phase: "Succeeded", message: "" },
      { name: "summarize", phase: "Failed", message: "" },
    ],
  } satisfies WorkflowRunDetail

  assert.deepEqual(
    projectRun(workflow, createRunState({ ...repaired, run: failedRun })).firstFailure,
    { stage: "summarize" }
  )
  assert.deepEqual(
    projectRun(
      workflow,
      createRunState({
        ...repaired,
        run: failedRun,
        batches: [...repaired.batches, batch("b4", "2026-11-30T00:04:00Z")],
        steps: [
          ...repaired.steps,
          step("x", { batch_id: "b4", node_name: "summarize" }),
          step("y", { batch_id: "b4", node_name: "summarize", index: 1, status: "Failed" }),
          step("z", { batch_id: "b4", node_name: "summarize", index: 2, status: "Failed" }),
        ],
      })
    ).firstFailure,
    { stage: "summarize", step: "y" }
  )
  assert.equal(projectRun(workflow, createRunState(repaired)).firstFailure, undefined)
})

test("steps an update did not touch keep their identity, so rows can skip rendering", () => {
  const before = createRunState(repaired)
  const after = applyRunUpdates(before, [
    { type: "step", revision: 2, step: step("b", { index: 1, status: "Failed" }) },
    { type: "step", revision: 3, step: step("c", { batch_id: "b3", index: 1, retry_of: "b" }) },
  ])

  const previous = projectRun(workflow, before).steps
  const next = projectRun(workflow, after).steps
  assert.equal(next.get("a"), previous.get("a"))
  assert.equal(next.get("a-redo-2"), previous.get("a-redo-2"))
  assert.notEqual(next.get("b"), previous.get("b"))
  assert.deepEqual(next.get("b")?.retriedBy, ["c"])
})
