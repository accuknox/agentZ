import assert from "node:assert/strict"
import { test } from "node:test"
import type {
  GetStepsResponse,
  RunBatch,
  RunStep,
  StepStatus,
  WatchWorkflowRunEvent,
  Workflow,
  WorkflowRunDetail,
} from "@/lib/gateway/client"
import {
  applyRunEvents,
  createRunState,
  projectRun,
  projectSteps,
  settled,
  type BatchView,
  type RunView,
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
  stage_counts: {
    total: 1,
    running: 1,
    succeeded: 0,
    failed: 0,
    skipped: 0,
    unacked: 0,
    canceled: 0,
  },
}

function batch(id: string, created_at: string): RunBatch {
  return { id, batch_key: id, rationale: `why ${id}`, created_at }
}

function step(id: string, overrides: Partial<RunStep> = {}): RunStep {
  return {
    id,
    batch_id: "b1",
    name: id,
    node_name: "collect",
    kind: "script",
    status: "Succeeded",
    depends_on: [],
    outputs: [],
    timeout_seconds: 60,
    created_at: "2026-11-30T00:01:00Z",
    ...overrides,
  }
}

function steps(overrides: Partial<GetStepsResponse> = {}): GetStepsResponse {
  return { batches: [], steps: [], ...overrides }
}

function outline(view: RunView) {
  return view.stages.map((stage) => ({
    stage: stage.node.name,
    batches: stage.batches.map((b) => ({
      batch: b.batch.id,
      number: b.number,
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

test("stages follow the definition, batches and steps the order the gateway sent them", () => {
  const view = projectRun(
    workflow,
    createRunState(
      run,
      steps({
        batches: [batch("early", "2026-11-30T00:01:00Z"), batch("late", "2026-11-30T00:05:00Z")],
        steps: [
          step("fetch-b", { batch_id: "early" }),
          step("fetch-a", { batch_id: "early", status: "Failed" }),
          step("digest", { batch_id: "late", node_name: "summarize" }),
          step("dedupe", { batch_id: "late", status: "Failed" }),
        ],
      })
    )
  )

  assert.deepEqual(outline(view), [
    {
      stage: "collect",
      batches: [
        { batch: "early", number: 1, steps: ["fetch-b", "fetch-a"] },
        { batch: "late", number: 2, steps: ["dedupe"] },
      ],
    },
    { stage: "summarize", batches: [{ batch: "late", number: 2, steps: ["digest"] }] },
    { stage: "report", batches: [] },
  ])
  assert.equal(view.stages[0]?.status?.phase, "Running")
  assert.equal(view.stages[1]?.status, undefined)
})

test("events replace records by id, so repeats change nothing and records keep their place", () => {
  const start = createRunState(run, steps())
  const created = steps({
    batches: [batch("b1", "2026-11-30T00:01:00Z")],
    steps: [
      step("fetch", { status: "Queued", queue_position: 2 }),
      step("parse", { status: "Queued" }),
    ],
  })
  const running = steps({ steps: [step("parse", { status: "Running" })] })
  const finished = {
    run: { ...run, status: "Succeeded", reason: "Succeeded" },
    ...steps({ steps: [step("fetch"), step("parse")] }),
  } satisfies WatchWorkflowRunEvent

  const once = projectRun(workflow, applyRunEvents(start, [created, running, finished]))
  const replayed = projectRun(
    workflow,
    applyRunEvents(start, [created, running, finished, running, finished])
  )

  assert.deepEqual(replayed, once)
  assert.equal(once.run.status, "Succeeded")
  assert.deepEqual(stepStatuses(once), [
    ["fetch", "Succeeded"],
    ["parse", "Succeeded"],
  ])
})

test("events arriving late never move a run or step backward", () => {
  const queued = steps({
    batches: [batch("b1", "2026-11-30T00:01:00Z")],
    steps: [step("fetch", { status: "Queued" }), step("parse", { status: "Queued" })],
  })
  const running = { run, ...steps({ steps: [step("fetch", { status: "Running" })] }) }
  const failed = steps({ steps: [step("fetch", { status: "Failed" })] })
  const redone = {
    run: { ...run, status: "Failed", reason: "Failed" },
    ...steps({ steps: [step("fetch", { status: "Failed", retried_by: ["fetch-2"] })] }),
  } satisfies WatchWorkflowRunEvent

  const inOrder = applyRunEvents(createRunState(run, queued), [running, failed, redone])
  const shuffled = applyRunEvents(createRunState(run, queued), [redone, running, failed, queued])

  assert.deepEqual(shuffled, inOrder)
  assert.equal(shuffled.run.status, "Failed")
  assert.deepEqual(shuffled.steps.get("fetch")?.retried_by, ["fetch-2"])
  assert.equal(shuffled.steps.get("parse")?.status, "Queued")
})

test("a running step queues again when the cluster recreates its pod", () => {
  const queued = steps({
    batches: [batch("b1", "2026-11-30T00:01:00Z")],
    steps: [step("fetch", { status: "Queued" })],
  })
  const running = steps({ steps: [step("fetch", { status: "Running" })] })

  const state = applyRunEvents(createRunState(run, queued), [running, queued])

  assert.equal(state.steps.get("fetch")?.status, "Queued")
})

test("runs of three or more alike steps collapse into one row, failures never do", () => {
  const rows = (
    [
      ["summarize-01", "Succeeded"],
      ["summarize-02", "Succeeded"],
      ["summarize-03", "Succeeded"],
      ["summarize-04", "Succeeded"],
      ["summarize-05", "Failed"],
      ["summarize-06", "Failed"],
      ["summarize-07", "Failed"],
      ["summarize-08", "Running"],
      ["summarize-09", "Running"],
      ["lint", "Canceled"],
      ["fetch", "Queued"],
      ["parse", "Queued"],
      ["render", "Queued"],
    ] as const
  ).map(([name, status]) => step(name, { status }))

  const view = projectRun(
    workflow,
    createRunState(run, steps({ batches: [batch("b1", "2026-11-30T00:01:00Z")], steps: rows }))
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
        run,
        steps({
          batches: [batch("b1", "2026-11-30T00:01:00Z")],
          steps: statuses.map((status, index) => step(`s${index}`, { status })),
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
        { ...run, ...overrides },
        steps({
          batches: statuses.length ? [batch("b1", "2026-11-30T00:01:00Z")] : [],
          steps: statuses.map((status, index) => step(`s${index}`, { status })),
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
    derive({ status: "Canceled", reason: "Canceled" }, ["Canceled"]).detail,
    undefined,
    "the status already says it"
  )
  assert.equal(
    derive({ status: "Succeeded", reason: "Succeeded", quiet: true }, []).detail,
    "No change"
  )
  assert.equal(derive({ status: "Failed", reason: "Skipped" }, []).detail, "Skipped")
})

const repaired = steps({
  batches: [
    batch("b1", "2026-11-30T00:01:00Z"),
    batch("b2", "2026-11-30T00:02:00Z"),
    batch("b3", "2026-11-30T00:03:00Z"),
  ],
  steps: [
    step("a", { status: "Failed", retried_by: ["a-redo"] }),
    step("b"),
    step("a-redo", { batch_id: "b2", status: "Failed", retry_of: "a", retried_by: ["a-redo-2"] }),
    step("a-redo-2", { batch_id: "b3", retry_of: "a-redo" }),
  ],
})

test("only the latest attempt of a redone step counts, and each earlier one links to its replacement", () => {
  const view = projectRun(workflow, createRunState(run, repaired))

  assert.deepEqual(view.counts, { Queued: 0, Running: 0, Succeeded: 2, Failed: 0, Canceled: 0 })
  assert.deepEqual(
    [...view.supersededBy],
    [
      ["a", "a-redo"],
      ["a-redo", "a-redo-2"],
    ]
  )
})

test("a redo never shrinks the step count: each step counts once, its replaced attempts as redone", () => {
  const failed = steps({
    batches: [batch("b1", "2026-11-30T00:01:00Z")],
    steps: [step("a", { status: "Failed" }), step("b")],
  })
  const before = projectRun(workflow, createRunState(run, failed))
  const after = projectRun(
    workflow,
    applyRunEvents(createRunState(run, failed), [
      steps({
        batches: [batch("b2", "2026-11-30T00:02:00Z")],
        steps: [
          step("a", { status: "Failed", retried_by: ["a-redo"] }),
          step("a-redo", { batch_id: "b2", status: "Queued", retry_of: "a" }),
        ],
      }),
    ])
  )
  const tally = (view: RunView) => ({
    stage: view.stages[0]?.steps,
    succeeded: view.counts.Succeeded,
    failed: view.counts.Failed,
    redone: view.redone,
  })
  assert.deepEqual(tally(before), { stage: 2, succeeded: 1, failed: 1, redone: 0 })
  assert.deepEqual(tally(after), { stage: 2, succeeded: 1, failed: 0, redone: 1 })
})

test("a redo is superseded by a later redo of the same step", () => {
  const view = projectRun(
    workflow,
    createRunState(
      run,
      steps({
        batches: [
          batch("b1", "2026-11-30T00:01:00Z"),
          batch("b2", "2026-11-30T00:02:00Z"),
          batch("b3", "2026-11-30T00:03:00Z"),
        ],
        steps: [
          step("flaky", { status: "Failed", retried_by: ["copy", "repair"] }),
          step("copy", { batch_id: "b2", status: "Failed", retry_of: "flaky" }),
          step("repair", { batch_id: "b3", retry_of: "flaky" }),
        ],
      })
    )
  )

  assert.deepEqual(
    [...view.supersededBy],
    [
      ["flaky", "repair"],
      ["copy", "repair"],
    ]
  )
  assert.deepEqual(view.counts, { Queued: 0, Running: 0, Succeeded: 1, Failed: 0, Canceled: 0 })
  assert.equal(view.firstFailure, undefined)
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

  assert.deepEqual(projectRun(workflow, createRunState(failedRun, repaired)).firstFailure, {
    stage: "summarize",
  })
  assert.deepEqual(
    projectRun(
      workflow,
      createRunState(failedRun, {
        batches: [...repaired.batches, batch("b4", "2026-11-30T00:04:00Z")],
        steps: [
          ...repaired.steps,
          step("x", { batch_id: "b4", node_name: "summarize" }),
          step("y", { batch_id: "b4", node_name: "summarize", status: "Failed" }),
          step("z", { batch_id: "b4", node_name: "summarize", status: "Failed" }),
        ],
      })
    ).firstFailure,
    { stage: "summarize", step: "y" }
  )
  assert.equal(projectRun(workflow, createRunState(run, repaired)).firstFailure, undefined)
})

test("a batch's status is the outcome of its work after redos: a redone step counts as its latest attempt", () => {
  const statuses = (latest: StepStatus) =>
    projectRun(
      workflow,
      createRunState(run, {
        ...repaired,
        steps: repaired.steps.map((s) => (s.id === "a-redo-2" ? { ...s, status: latest } : s)),
      })
    ).stages[0]?.batches.map((b) => [b.batch.id, b.status, b.queued + b.running])

  assert.deepEqual(statuses("Succeeded"), [
    ["b1", "Succeeded", 0],
    ["b2", "Succeeded", 0],
    ["b3", "Succeeded", 0],
  ])
  assert.deepEqual(statuses("Failed"), [
    ["b1", "Failed", 0],
    ["b2", "Failed", 0],
    ["b3", "Failed", 0],
  ])
  assert.deepEqual(statuses("Running"), [
    ["b1", "Running", 0],
    ["b2", "Running", 0],
    ["b3", "Running", 1],
  ])
})

test("the run's tokens add up every sub-agent attempt, plus the orchestrator's once known", () => {
  const tokens = (overrides: Partial<WorkflowRunDetail>) =>
    projectRun(
      workflow,
      createRunState(
        { ...run, ...overrides },
        steps({
          batches: [batch("b1", "2026-11-30T00:01:00Z")],
          steps: [
            step("a", { kind: "subagent", status: "Failed", tokens: 1200, retried_by: ["b"] }),
            step("b", { kind: "subagent", tokens: 800, retry_of: "a" }),
            step("c"),
          ],
        })
      )
    ).tokens
  assert.deepEqual(tokens({}), { total: 2000, orchestrator: undefined, steps: 2000 })
  assert.deepEqual(tokens({ status: "Succeeded", orchestrator_tokens: 5000 }), {
    total: 7000,
    orchestrator: 5000,
    steps: 2000,
  })
})

test("a historical run without a recorded definition shows the stages it recorded", () => {
  const view = projectRun(
    { ...workflow, title: "Historical run (definition unavailable)", nodes: [] },
    createRunState(
      {
        ...run,
        status: "Succeeded",
        node_statuses: [
          { name: "collect", phase: "Succeeded", message: "" },
          { name: "gather", phase: "Succeeded", message: "" },
        ],
      },
      steps({
        batches: [batch("b1", "2026-11-30T00:01:00Z")],
        steps: [step("fetch", { node_name: "gather" }), step("rank", { node_name: "sort" })],
      })
    )
  )

  assert.deepEqual(outline(view), [
    { stage: "collect", batches: [] },
    { stage: "gather", batches: [{ batch: "b1", number: 1, steps: ["fetch"] }] },
    { stage: "sort", batches: [{ batch: "b1", number: 1, steps: ["rank"] }] },
  ])
  assert.equal(view.stages[1]?.status?.phase, "Succeeded")
  assert.equal(view.counts.Succeeded, 2)
})

test("a run settles once its steps finish and its orchestrator tokens are final", () => {
  const done = steps({
    batches: [batch("b1", "2026-11-30T00:01:00Z")],
    steps: [step("a", { status: "Succeeded" })],
  })
  const ended = { ...run, status: "Succeeded" } as const
  assert.equal(settled(createRunState({ ...run, orchestrator_tokens_pending: true }, done)), false)
  assert.equal(
    settled(createRunState({ ...ended, orchestrator_tokens_pending: true }, done)),
    false
  )
  assert.equal(
    settled(createRunState(ended, steps({ steps: [step("a", { status: "Running" })] }))),
    false
  )
  assert.equal(settled(createRunState({ ...ended, delivery_status: "Pending" }, done)), false)
  assert.equal(settled(createRunState({ ...ended, delivery_status: "Undeliverable" }, done)), true)
  assert.equal(settled(createRunState(ended, done)), true)
})

test("replayed execution details cannot reopen a confirmed chat delivery", () => {
  const ended = { ...run, status: "Succeeded", delivery_status: "Enqueued" } as const
  const state = applyRunEvents(createRunState(ended, steps()), [
    { ...steps(), run: { ...ended, delivery_status: "Pending", orchestrator_tokens: 5 } },
  ])
  assert.equal(state.run.delivery_status, "Enqueued")
  assert.equal(state.run.orchestrator_tokens, 5)
  assert.equal(settled(state), true)
})

test("chat attempts lay out one batch per component and count each step by its latest attempt", () => {
  const { node_name: _, ...chatStep } = step("extract")
  const attempt = (id: string, overrides: Partial<RunStep>) => ({ ...chatStep, id, ...overrides })
  const view = projectSteps({
    batches: new Map([
      ["c1", batch("c1", "2026-11-30T00:01:00Z")],
      ["c2", batch("c2", "2026-11-30T00:02:00Z")],
      ["c3", batch("c3", "2026-11-30T00:03:00Z")],
    ]),
    steps: new Map(
      [
        attempt("c1-extract", { batch_id: "c1", status: "Failed", retried_by: ["c3-extract"] }),
        attempt("c1-compare", {
          batch_id: "c1",
          name: "compare",
          status: "Failed",
          disposition: "omitted",
        }),
        attempt("c3-extract", { batch_id: "c3", status: "Running", retry_of: "c1-extract" }),
        attempt("c2-sample", { batch_id: "c2", name: "sample", kind: "subagent", tokens: 1200 }),
      ].map((attempt) => [attempt.id, attempt])
    ),
  })

  assert.deepEqual(
    view.batches.map((b) => ({ batch: b.batch.id, number: b.number, status: b.status })),
    [
      { batch: "c1", number: 1, status: "Running" },
      { batch: "c2", number: 2, status: "Succeeded" },
      { batch: "c3", number: 3, status: "Running" },
    ]
  )
  assert.deepEqual([...view.supersededBy], [["c1-extract", "c3-extract"]])
  assert.deepEqual(
    { ...view.counts, redone: view.redone, tokens: view.tokens },
    { Queued: 0, Running: 1, Succeeded: 1, Failed: 1, Canceled: 0, redone: 1, tokens: 1200 }
  )
})
