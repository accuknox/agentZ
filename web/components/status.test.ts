import assert from "node:assert/strict"
import { test } from "node:test"
import { statuses } from "./status"

test("every backend phase and state maps to one shared status", () => {
  const shapes = Object.fromEntries(
    Object.entries(statuses).map(([domain, entries]) => [
      domain,
      Object.fromEntries(Object.entries(entries).map(([value, { status }]) => [value, status])),
    ])
  )
  assert.deepEqual(shapes, {
    run: {
      Pending: "pending",
      Running: "running",
      Succeeded: "succeeded",
      Failed: "failed",
      Canceled: "canceled",
      Unacked: "unacked",
    },
    node: {
      Skipped: "skipped",
      Running: "running",
      Succeeded: "succeeded",
      Failed: "failed",
      Unacked: "unacked",
    },
    evaluation: {
      queued: "queued",
      running: "running",
      cancelling: "running",
      completed: "succeeded",
      cancelled: "canceled",
    },
    execution: {
      queued: "queued",
      running: "running",
      judging: "running",
      completed: "succeeded",
      error: "failed",
      cancelled: "canceled",
    },
    delivery: { quiet: "succeeded", update: "succeeded", failed: "failed", canceled: "canceled" },
    agent: {
      UNSPECIFIED: "pending",
      PROGRESSING: "running",
      IDLE: "succeeded",
      DEGRADED: "failed",
      DELETED: "canceled",
    },
    workspace: {
      provisioning: "running",
      ready: "succeeded",
      failed: "failed",
      deleting: "running",
    },
    guardrail: { Pending: "pending", Ready: "succeeded", Error: "failed" },
    mcp: { Accepted: "pending", Ready: "succeeded", Error: "failed" },
    provider: { Accepted: "pending", Ready: "succeeded", Degraded: "failed" },
    pool: {
      Accepted: "pending",
      Ready: "succeeded",
      PartiallyDegraded: "failed",
      Degraded: "failed",
    },
    secret: { accepted: "pending", ready: "succeeded", degraded: "failed" },
    resource: {
      Accepted: "pending",
      Ready: "succeeded",
      NotReady: "pending",
      Degraded: "failed",
      Error: "failed",
    },
    step: {
      Queued: "queued",
      Running: "running",
      Succeeded: "succeeded",
      Failed: "failed",
      Canceled: "canceled",
    },
  })
})

test("every status carries a visible label", () => {
  for (const entries of Object.values(statuses)) {
    for (const { label } of Object.values(entries)) assert.notEqual(label.trim(), "")
  }
})
