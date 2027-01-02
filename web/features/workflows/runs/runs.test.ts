import assert from "node:assert/strict"
import { test } from "node:test"
import type { WorkflowRunDetail } from "@/lib/gateway/client"
import { currentRuns, type SeenRuns } from "./runs"

function run(name: string, overrides: Partial<WorkflowRunDetail> = {}): WorkflowRunDetail {
  return {
    name,
    agent_name: "researcher",
    workflow_name: "digest",
    trigger_type: "Schedule",
    inputs: {},
    timeout_seconds: 3600,
    status: "Running",
    reason: "SessionRunning",
    message: "",
    created_at: "2026-11-30T00:00:00Z",
    node_statuses: [],
    stage_counts: {
      total: 1,
      running: 1,
      succeeded: 0,
      failed: 0,
      skipped: 0,
      unacked: 0,
      canceled: 0,
    },
    ...overrides,
  }
}

function seen(...runs: [WorkflowRunDetail, boolean?][]): SeenRuns {
  return new Map(runs.map(([run, deleted = false]) => [run.name, { run, deleted }]))
}

const running = {
  matches: (row: { status: string }) => row.status === "Running",
  admits: () => true,
  size: 20,
}

test("a run that stops matching the filter leaves, a new matching one joins", () => {
  const rows = currentRuns(
    [run("one"), run("two", { created_at: "2026-11-30T00:01:00Z" })],
    seen(
      [run("one", { status: "Succeeded" })],
      [run("three", { created_at: "2026-11-30T00:02:00Z" })],
      [run("four", { status: "Failed" })]
    ),
    running
  )

  assert.deepEqual(
    rows.map((row) => row.name),
    ["three", "two"]
  )
})

test("a deleted run leaves", () => {
  const rows = currentRuns([run("one"), run("two")], seen([run("one"), true]), running)

  assert.deepEqual(
    rows.map((row) => row.name),
    ["two"]
  )
})

test("a page that admits no new runs still updates its own", () => {
  const rows = currentRuns([run("one")], seen([run("one", { message: "working" })], [run("two")]), {
    ...running,
    admits: () => false,
  })

  assert.deepEqual(
    rows.map((row) => [row.name, row.message]),
    [["one", "working"]]
  )
})

test("a listed run that finished outranks a stream that still says it runs", () => {
  const rows = currentRuns([run("one", { status: "Canceled" })], seen([run("one")]), {
    ...running,
    matches: () => true,
  })

  assert.deepEqual(
    rows.map((row) => row.status),
    ["Canceled"]
  )
})

test("a run started after the page loaded becomes the last run", () => {
  const rows = currentRuns(
    [run("one", { status: "Succeeded" })],
    seen(
      [run("one", { status: "Succeeded" })],
      [run("two", { created_at: "2026-11-30T00:05:00Z" })]
    ),
    { matches: () => true, admits: () => true, size: 1 }
  )

  assert.deepEqual(
    rows.map((row) => row.name),
    ["two"]
  )
})

test("delivery settles after successful execution without reopening it", () => {
  const pending = run("one", { status: "Succeeded", delivery_status: "Pending" })
  const rejected = run("one", { status: "Succeeded", delivery_status: "Undeliverable" })
  const page = { ...running, matches: () => true }
  assert.deepEqual(currentRuns([pending], seen([rejected]), page), [rejected])
  assert.deepEqual(currentRuns([rejected], seen([pending]), page), [rejected])
})
