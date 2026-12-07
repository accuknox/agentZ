import assert from "node:assert/strict"
import { test } from "node:test"

import type { GetStepsResponse, RunStep, StepStatus } from "./gateway/client/types.gen"
import {
  batchKey,
  type Component,
  index,
  parseRef,
  plan,
  renderSteps,
  type StepCall,
  waitOver,
  waitSummary,
} from "./steps"

function step(id: string, status: StepStatus, extra: Partial<RunStep> = {}): RunStep {
  return {
    id,
    batch_id: id.split(".")[0]!,
    name: id.split(".")[1]!,
    node_name: "collect",
    kind: "script",
    status,
    depends_on: [],
    outputs: [],
    timeout_seconds: 600,
    created_at: "2026-11-30T12:00:00Z",
    ...extra,
  }
}

/** The run after the gateway accepted components, with every step in status. */
function accept(
  run: GetStepsResponse,
  components: Component[],
  status: StepStatus = "Running"
): GetStepsResponse {
  const batches = [...run.batches]
  const steps = [...run.steps]
  components.forEach(({ request }, i) => {
    const id = `steps-${run.batches.length + i}`
    batches.push({ id, batch_key: request.batch_key, rationale: request.rationale, created_at: "" })
    for (const def of request.steps) {
      const inputs = def.inputs?.map(({ name, from }) =>
        from.step === undefined
          ? { name, from }
          : { name, from: { ...from, step: undefined, step_id: `${id}.${from.step}` } }
      )
      const deps = new Set([
        ...(def.depends_on ?? []),
        ...(def.inputs ?? []).flatMap(({ from }) => from.step ?? []),
      ])
      steps.push(
        step(`${id}.${def.name}`, status, {
          outputs: def.outputs ?? [],
          depends_on: [...deps],
          retry_of: def.retry_of,
          ...(inputs?.length ? { inputs } : {}),
        })
      )
    }
  })
  return { batches, steps }
}

const empty: GetStepsResponse = { batches: [], steps: [] }

const pipeline: StepCall[] = [
  { name: "lines-a", bash: "wc -l a" },
  { name: "lines-b", python: "print(1)" },
  { name: "extract", bash: "grep ERROR log > $AGENTZ_OUTPUTS/errors.txt", outputs: ["errors.txt"] },
  {
    name: "report",
    agent: "count",
    model: "pool/fast",
    inputs: { "errors.txt": "extract/errors.txt" },
  },
]

const fails = (fn: () => unknown, ...lines: string[]) =>
  assert.throws(fn, (e: Error) => {
    assert.equal(
      e.message,
      ["No steps were started. Fix these and call run_steps again:", ...lines].join("\n")
    )
    return true
  })

test("numbers a name's attempts along retry_of and resolves it to the latest", () => {
  const run = index({
    batches: [],
    steps: [
      step("steps-1.a", "Failed"),
      step("steps-2.a", "Failed", { retry_of: "steps-1.a" }),
      step("steps-3.a", "Running", { retry_of: "steps-2.a" }),
      step("steps-3.b", "Running", { retry_of: "steps-1.a" }),
    ],
  })
  assert.deepEqual(
    [...run.byId.values()].map((s) => run.attemptOf(s)),
    [1, 2, 3, 1]
  )
  assert.equal(run.latest.get("a")?.id, "steps-3.a")
})

test("parses step, log and upload refs", () => {
  assert.deepEqual(parseRef("extract/errors.txt"), { step: "extract", output: "errors.txt" })
  assert.deepEqual(parseRef("extract/pages/"), { step: "extract", output: "pages" })
  assert.deepEqual(parseRef("extract/log"), { step: "extract", log: true })
  assert.deepEqual(parseRef("upload:data.csv"), { upload: "data.csv" })
  for (const bad of ["extract", "/x", "extract/", "upload:", "upload:a/b"]) {
    assert.equal(parseRef(bad), undefined, bad)
  }
})

test("runs each connected part of a call as its own batch, with same-call refs inside it", () => {
  const { components, existing } = plan(pipeline, undefined, index(empty))
  assert.equal(existing.size, 0)
  assert.deepEqual(
    components.map((c) => c.indexes),
    [[0], [1], [2, 3]]
  )
  const [, python, pair] = components
  assert.deepEqual(python!.request.steps[0]!.script, { interpreter: "python3", source: "print(1)" })
  assert.equal(pair!.request.rationale, "Run extract, report")
  assert.deepEqual(pair!.request.steps, [
    {
      name: "extract",
      inputs: [],
      depends_on: [],
      kind: "script",
      script: { interpreter: "bash", source: "grep ERROR log > $AGENTZ_OUTPUTS/errors.txt" },
      outputs: [{ name: "errors.txt", type: "file" }],
      timeout_seconds: 600,
    },
    {
      name: "report",
      inputs: [{ name: "errors.txt", from: { step: "extract", output: "errors.txt" } }],
      depends_on: [],
      kind: "subagent",
      subagent: { prompt: "count", model: "pool/fast" },
      outputs: [],
      timeout_seconds: 600,
    },
  ])
})

test("keys a batch by its steps, so only an identical call reuses it", () => {
  const keys = (steps: StepCall[]) =>
    plan(steps, "why", index(empty)).components.map((c) => c.request.batch_key)
  const first = keys(pipeline)
  assert.deepEqual(keys(pipeline), first)
  assert.deepEqual(
    keys([pipeline[3]!, pipeline[2]!, pipeline[1]!, pipeline[0]!]).sort(),
    [...first].sort()
  )
  assert.notEqual(keys([{ ...pipeline[0]!, timeout: 601 }])[0], first[0])
  assert.match(first[0]!, /^rs-[0-9a-f]{64}$/)
  assert.notEqual(
    batchKey([{ name: "a", retry_of: "steps-1.a" }]),
    batchKey([{ name: "a", retry_of: "steps-2.a" }])
  )
})

test("returns the steps an identical call already started, and rejects a changed one", () => {
  const started = accept(empty, plan(pipeline, undefined, index(empty)).components)
  const again = plan(pipeline, "a later rationale", index(started))
  assert.equal(again.components.length, 0)
  assert.deepEqual(
    [...again.existing.values()].map((s) => s.id),
    ["steps-0.lines-a", "steps-1.lines-b", "steps-2.extract", "steps-2.report"]
  )

  const changed: StepCall[] = [
    { ...pipeline[0]!, bash: "wc -l b" },
    { name: "new-step", bash: "true" },
  ]
  fails(
    () => plan(changed, undefined, index(started)),
    'steps[0] (lines-a): a step named "lines-a" already exists (attempt 1, Running) with a different definition. Set retry: true to start a new attempt with this definition, or choose a new name.'
  )
  fails(
    () => plan([pipeline[2]!], undefined, index(started)),
    'steps[0] (extract): a step named "extract" already exists (attempt 1, Running) with a different definition. Set retry: true to start a new attempt with this definition, or choose a new name. It started together with report: to repeat that call, send them all unchanged.'
  )
})

test("returns a resent step whose input's producer was retried since", () => {
  const extract = accept(
    empty,
    plan([pipeline[2]!], undefined, index(empty)).components,
    "Succeeded"
  )
  const report = [pipeline[3]!]
  const reading = accept(extract, plan(report, undefined, index(extract)).components)
  const retried = accept(
    reading,
    plan([{ name: "extract", retry: true }], undefined, index(reading)).components
  )
  const again = plan(report, undefined, index(retried))
  assert.equal(again.components.length, 0)
  assert.deepEqual(
    [...again.existing.values()].map((s) => s.id),
    ["steps-1.report"]
  )

  const call = pipeline.slice(2)
  const both = accept(empty, plan(call, undefined, index(empty)).components, "Succeeded")
  const retriedInside = accept(
    both,
    plan([{ name: "extract", retry: true }], undefined, index(both)).components
  )
  const resent = plan(call, undefined, index(retriedInside))
  assert.equal(resent.components.length, 0)
  assert.deepEqual(
    [...resent.existing.values()].map((s) => s.id),
    ["steps-0.extract", "steps-0.report"]
  )
})

test("retries finished steps with their dependents reading the new attempt", () => {
  const first = accept(empty, plan(pipeline.slice(2), undefined, index(empty)).components, "Failed")
  const retry: StepCall[] = [
    {
      name: "extract",
      retry: true,
      bash: "grep -i error log > $AGENTZ_OUTPUTS/errors.txt",
      outputs: ["errors.txt"],
    },
    { name: "report", retry: true },
  ]
  const { components } = plan(retry, undefined, index(first))
  assert.equal(components.length, 1)
  const [extract, report] = components[0]!.request.steps
  assert.equal(extract!.retry_of, "steps-0.extract")
  assert.deepEqual(report, {
    name: "report",
    retry_of: "steps-0.report",
    inputs: [{ name: "errors.txt", from: { step: "extract", output: "errors.txt" } }],
    depends_on: [],
  })

  const running = accept(empty, plan(pipeline.slice(2), undefined, index(empty)).components)
  const again = plan([{ name: "extract", retry: true }], undefined, index(running))
  assert.deepEqual(
    [...again.existing.values()].map((s) => s.id),
    ["steps-0.extract"]
  )
})

test("reports every problem of a call with the step it concerns", () => {
  const run = index(
    accept(empty, [
      {
        indexes: [],
        request: {
          batch_key: "k",
          rationale: "r",
          steps: [
            { name: "broken", outputs: [] },
            { name: "busy", outputs: [{ name: "pages", type: "directory" }] },
          ],
        },
      },
    ])
  )
  run.latest.get("broken")!.status = "Failed"
  fails(
    () =>
      plan(
        [
          { name: "a", bash: "x", python: "y" },
          { name: "b", bash: "x", inputs: { in: "broken/log", own: "b/log", bad: "nope" } },
          {
            name: "c",
            bash: "x",
            inputs: { in: "busy/pages/p1.html", gone: "ghost/x" },
            after: ["busy"],
          },
          { name: "d", bash: "x", model: "pool/fast", outputs: ["log", "o", "o"] },
          { name: "d", bash: "x" },
          { name: "e", bash: "x", inputs: { in: "f/out" } },
          { name: "f", bash: "x", after: ["e"] },
        ],
        undefined,
        run
      ),
    "steps[0] (a): give exactly one of bash, python or agent",
    'steps[1] (b): input "bad": "nope" is not a ref. Use "<step>/<output>", "<step>/log" or "upload:<name>"',
    'steps[1] (b): input "in": step "broken" failed (attempt 1). Retry it in this call with retry: true, or drop this input',
    'steps[1] (b): input "own": a step cannot take its own output',
    'steps[2] (c): input "gone": no step named "ghost". Steps in this run: broken, busy',
    'steps[2] (c): input "in": step "busy" is Running (attempt 1). A step from an earlier call must have succeeded first: wait for it, then send this step',
    'steps[2] (c): after "busy": step "busy" is Running (attempt 1). A step from an earlier call must have succeeded first: wait for it, then send this step',
    "steps[3] (d): model applies only to agent steps",
    'steps[3] (d): "d/log" is the step\'s log. Choose another output name',
    'steps[3] (d): output "o" is declared twice',
    "steps[4] (d): the name appears twice in this call",
    'steps[5] (e): input "in": step "f" declares no output "out". It declares no outputs',
    `the steps' inputs and after form a cycle through "e"`
  )
  run.latest.get("busy")!.status = "Succeeded"
  fails(
    () => plan([{ name: "c", bash: "x", inputs: { in: "busy/pages/p1.html" } }], undefined, run),
    'steps[0] (c): input "in": "busy/pages/p1.html" is a file inside the directory output "busy/pages". Take "busy/pages" as the input and read p1.html inside it'
  )
})

test("an any wait ends with one finished step, an all wait with every one", () => {
  const steps = [step("s.a", "Succeeded"), step("s.b", "Running"), undefined]
  assert.equal(waitOver(steps, "any"), true)
  assert.equal(waitOver(steps, "all"), false)
  assert.equal(waitOver([step("s.a", "Failed"), step("s.b", "Canceled")], "all"), true)
  assert.equal(
    waitSummary(steps, ["a", "b", "c"], "all"),
    "1 of 3 finished; still running: b, c. Do not wait for them again: start any other work you have, then end your turn. A <step-results> message wakes you when they finish."
  )
  assert.equal(waitSummary(steps, ["a", "b", "c"], "any"), "1 of 3 finished; still running: b, c.")
  assert.equal(waitSummary([step("s.a", "Failed")], ["a"], "all"), "All 1 finished.")
})

test("renders each step by name and attempt, with its output refs and result", () => {
  const run = index({
    batches: [],
    steps: [
      step("steps-1.a", "Failed"),
      step("steps-2.a", "Succeeded", {
        retry_of: "steps-1.a",
        exit_code: 0,
        started_at: "2026-11-30T12:00:00Z",
        completed_at: "2026-11-30T12:00:42Z",
        outputs: [{ name: "report.csv", type: "file" }],
        result: '{"rows":3}',
      }),
      step("steps-2.b", "Queued", { reason: "Waiting for capacity", queue_position: 2 }),
    ],
  })
  assert.equal(
    renderSteps(
      "Started 2 steps.",
      run,
      [run.byId.get("steps-2.a")!, run.byId.get("steps-2.b")!],
      ["steps-2.a"]
    ),
    [
      "Started 2 steps.",
      "- a #2 [Succeeded] (exit 0, 42s) (also reported in a <step-results> message)",
      "  outputs: a/report.csv",
      '  result: {"rows":3}',
      "- b #1 [Queued]: Waiting for capacity, queue position 2",
    ].join("\n")
  )
})
