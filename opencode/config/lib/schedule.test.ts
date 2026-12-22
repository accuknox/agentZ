import assert from "node:assert/strict"
import { test } from "node:test"

import { describeSchedule, localTime, runAtInstant, sameTiming } from "./schedule"

test("reads a run_at without an offset as wall-clock time in the time zone", () => {
  assert.equal(
    runAtInstant("2026-12-22T17:00", "Asia/Kolkata").toISOString(),
    "2026-12-22T11:30:00.000Z"
  )
  assert.equal(
    runAtInstant("2026-07-01 09:30", "America/New_York").toISOString(),
    "2026-07-01T13:30:00.000Z"
  )
  assert.equal(runAtInstant("2026-12-22T17:00", "UTC").toISOString(), "2026-12-22T17:00:00.000Z")
})

test("keeps the wall-clock time across a daylight saving change", () => {
  // Berlin moves from UTC+1 to UTC+2 on 29 March 2026.
  assert.equal(
    runAtInstant("2026-03-28T09:00", "Europe/Berlin").toISOString(),
    "2026-03-28T08:00:00.000Z"
  )
  assert.equal(
    runAtInstant("2026-03-30T09:00", "Europe/Berlin").toISOString(),
    "2026-03-30T07:00:00.000Z"
  )
})

test("honors an explicit offset", () => {
  assert.equal(
    runAtInstant("2026-12-22T17:00:00+01:00", "Asia/Kolkata").toISOString(),
    "2026-12-22T16:00:00.000Z"
  )
})

test("rejects text that is not a time", () => {
  assert.throws(() => runAtInstant("tomorrow at five", "UTC"), /not a date and time/)
})

test("describes a schedule in its own time zone", () => {
  assert.equal(
    localTime("2026-12-28T03:30:00Z", "Asia/Kolkata"),
    "Mon, 28 Dec 2026, 09:00 Asia/Kolkata"
  )
  const description = describeSchedule(
    {
      name: "go-digest",
      agent_name: "helper",
      workflow_name: "go-digest",
      schedule: "0 9 * * 1",
      time_zone: "Asia/Kolkata",
      inputs: null,
      timeout_seconds: 3600,
      suspend: true,
      successful_runs_history_limit: 3,
      failed_runs_history_limit: 3,
      created_at: "2026-12-21T00:00:00Z",
      delivery: { session_id: "ses_1" },
    },
    "ses_1"
  )
  assert.match(description, /cron "0 9 \* \* 1" in Asia\/Kolkata/)
  assert.match(
    description,
    /paused: true, next run: none while paused, results: posted to this conversation/
  )
})

test("adopts a retried schedule only when its timing matches, time zone included", () => {
  const saved = {
    name: "digest",
    agent_name: "helper",
    workflow_name: "digest",
    schedule: "0 9 * * 1",
    time_zone: "Asia/Kolkata",
    inputs: null,
    timeout_seconds: 3600,
    suspend: false,
    successful_runs_history_limit: 3,
    failed_runs_history_limit: 3,
    created_at: "2026-12-21T00:00:00Z",
  }
  assert.equal(sameTiming(saved, "digest", "0 9 * * 1", undefined, "Asia/Kolkata"), true)
  assert.equal(sameTiming(saved, "digest", "0 9 * * 1", undefined, "Europe/Berlin"), false)
  assert.equal(sameTiming(saved, "digest", "0 9 * * 1", undefined, undefined), false)
  const utc = { ...saved, time_zone: "UTC" }
  assert.equal(sameTiming(utc, "digest", "0 9 * * 1", undefined, undefined), true)
})
