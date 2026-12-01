import assert from "node:assert/strict"
import { test } from "node:test"
import type { WorkflowRunDetail } from "@/lib/gateway/client"
import { applyRunsEvent } from "./runs"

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
    stage_counts: { total: 1, running: 1, succeeded: 0, failed: 0, skipped: 0 },
    ...overrides,
  }
}

const running = {
  matches: (row: { status: string }) => row.status === "Running",
  admits: () => true,
  size: 20,
}

test("a run that stops matching the filter leaves, a new matching one joins", () => {
  const rows = applyRunsEvent(
    [run("one"), run("two", { created_at: "2026-11-30T00:01:00Z" })],
    {
      workflow_runs: [
        run("one", { status: "Succeeded" }),
        run("three", { created_at: "2026-11-30T00:02:00Z" }),
        run("four", { status: "Failed" }),
      ],
      deleted: false,
    },
    running
  )

  assert.deepEqual(
    rows.map((row) => row.name),
    ["three", "two"]
  )
})

test("a deleted run leaves", () => {
  const rows = applyRunsEvent(
    [run("one"), run("two")],
    { workflow_runs: [run("one")], deleted: true },
    running
  )

  assert.deepEqual(
    rows.map((row) => row.name),
    ["two"]
  )
})

test("a page that admits no new runs still updates its own", () => {
  const rows = applyRunsEvent(
    [run("one")],
    {
      workflow_runs: [run("one", { message: "working" }), run("two")],
      deleted: false,
    },
    { ...running, admits: () => false }
  )

  assert.deepEqual(
    rows.map((row) => [row.name, row.message]),
    [["one", "working"]]
  )
})
