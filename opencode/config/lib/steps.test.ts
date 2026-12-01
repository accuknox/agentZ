import assert from "node:assert/strict"
import { test } from "node:test"

import type { GetStepsResponse, RunStep } from "./gateway/client/types.gen"
import { renderCancel, renderReceived, renderSteps } from "./steps"

const base = {
  batch_id: "steps-1",
  kind: "script",
  depends_on: [],
  outputs: [],
  timeout_seconds: 60,
  created_at: "2026-11-30T12:00:00Z",
} satisfies Partial<RunStep>

test("renders each step's status, queue position, sub-agent usage, outputs and result by batch", () => {
  const response: GetStepsResponse = {
    batches: [
      {
        id: "steps-1",
        batch_key: "fetch",
        rationale: "fetch every source",
        created_at: "2026-11-30T12:00:00Z",
      },
    ],
    steps: [
      {
        ...base,
        id: "steps-1.a",
        name: "a",
        node_name: "collect",
        status: "Succeeded",
        exit_code: 0,
        outputs: [
          { name: "report", type: "file" },
          { name: "pages", type: "directory" },
        ],
        result: '{"sources":3}',
      },
      {
        ...base,
        id: "steps-1.b",
        name: "b",
        node_name: "collect",
        status: "Queued",
        reason: "waiting for quota",
        queue_position: 3,
      },
      {
        ...base,
        id: "steps-1.c",
        name: "c",
        node_name: "report",
        status: "Failed",
        reason: "Pod was active on the node longer than the specified deadline",
        depends_on: ["a", "b"],
      },
      {
        ...base,
        id: "steps-1.d",
        name: "d",
        node_name: "report",
        kind: "subagent",
        status: "Succeeded",
        model: "pool/fast",
        tokens: 1234,
        outputs: [{ name: "transcript", type: "file" }],
        result: "Three sources agree.",
      },
    ],
  }
  assert.equal(
    renderSteps(response),
    [
      "Batch steps-1 (batch_key fetch): fetch every source",
      "- steps-1.a [Succeeded] node collect, exit code 0",
      "  outputs: report (file), pages (directory)",
      '  result: {"sources":3}',
      "- steps-1.b [Queued] node collect: waiting for quota, queue position 3",
      "- steps-1.c [Failed] node report: Pod was active on the node longer than the specified deadline",
      "- steps-1.d [Succeeded] node report",
      "  sub-agent: model pool/fast, 1234 tokens",
      "  outputs: transcript (file)",
      "  result: Three sources agree.",
    ].join("\n")
  )
})

test("says when the run has no steps", () => {
  assert.equal(renderSteps({ batches: [], steps: [] }), "This run has no steps yet.")
})

test("says which waited-for steps are still running", () => {
  assert.equal(
    renderReceived({
      steps: [
        {
          ...base,
          id: "steps-1.a",
          name: "a",
          node_name: "collect",
          status: "Succeeded",
          exit_code: 0,
        },
        {
          ...base,
          id: "steps-1.b",
          name: "b",
          node_name: "collect",
          status: "Failed",
          reason: "exit 1",
          result: '{"done":2}',
        },
        { ...base, id: "steps-1.c", name: "c", node_name: "collect", status: "Running" },
      ],
      notified: ["steps-1.b"],
    }),
    [
      "Still running: 1 of 3 steps. Wait again, or end your turn and a <step-results> message will report them when they finish.",
      "- steps-1.a [Succeeded] node collect, exit code 0",
      "- steps-1.b [Failed] node collect: exit 1 (also reported in a <step-results> message)",
      '  result: {"done":2}',
      "- steps-1.c [Running] node collect",
    ].join("\n")
  )
})

test("says when every waited-for step finished", () => {
  assert.equal(
    renderReceived({
      steps: [{ ...base, id: "steps-1.a", name: "a", node_name: "collect", status: "Succeeded" }],
      notified: [],
    }),
    ["All 1 steps finished.", "- steps-1.a [Succeeded] node collect"].join("\n")
  )
})

test("shows cancellation and redo lineage", () => {
  const response: GetStepsResponse = {
    batches: [
      { id: "steps-1", batch_key: "fetch", rationale: "fetch", created_at: "2026-11-30T12:00:00Z" },
      { id: "steps-2", batch_key: "redo", rationale: "redo a", created_at: "2026-11-30T12:05:00Z" },
    ],
    steps: [
      {
        ...base,
        id: "steps-1.a",
        name: "a",
        node_name: "collect",
        status: "Canceled",
        reason: "its batch was canceled",
        retried_by: ["steps-2.a"],
      },
      {
        ...base,
        batch_id: "steps-2",
        id: "steps-2.a",
        name: "a",
        node_name: "collect",
        status: "Running",
        retry_of: "steps-1.a",
      },
    ],
  }
  assert.equal(
    renderSteps(response),
    [
      "Batch steps-1 (batch_key fetch): fetch",
      "- steps-1.a [Canceled] node collect: its batch was canceled, retried by steps-2.a",
      "Batch steps-2 (batch_key redo): redo a",
      "- steps-2.a [Running] node collect: retry of steps-1.a",
    ].join("\n")
  )
})

test("reports a cancelled batch only once it is cleaned up", () => {
  const response = { batch_id: "steps-1", steps: ["steps-1.b", "steps-1.c"] }
  assert.equal(
    renderCancel(response, true),
    "Canceled batch steps-1. None of its steps runs or holds quota any more. Stopped steps: steps-1.b, steps-1.c."
  )
  assert.equal(
    renderCancel(response, false),
    "Batch steps-1 is canceled, but its cleanup is still under way. Call cancel_steps again to confirm. Stopping steps: steps-1.b, steps-1.c."
  )
  assert.equal(
    renderCancel({ batch_id: "steps-1", steps: [] }, true),
    "Canceled batch steps-1. None of its steps runs or holds quota any more. Every step had already finished."
  )
})
