import assert from "node:assert/strict"
import { test } from "node:test"
import { describeCron, describeTiming } from "./cron"

test("describeCron reads common schedules as a sentence", () => {
  for (const [expression, description] of Object.entries({
    "* * * * *": "Every minute",
    "*/10 * * * *": "Every 10 minutes",
    "0 * * * *": "Every hour",
    "15 * * * *": "Every hour at :15",
    "0 */6 * * *": "Every 6 hours",
    "0 6,18 * * *": "Every day at 06:00 and 18:00",
    "45 16 * * 1-5": "Weekdays at 16:45",
    "30 8 * * MON-FRI": "Weekdays at 08:30",
    "0 10 * * 0,6": "Weekends at 10:00",
    "0 12 * * 7": "Sundays at 12:00",
    "0 9 * * 1,3,5": "Mon, Wed and Fri at 09:00",
    "0 9 * * 2-4": "Tue to Thu at 09:00",
    "*/15 * * * 1-5": "Every 15 minutes on weekdays",
    "0 23 28-31 * *": "Days 28–31 of the month at 23:00",
    "0 2 1 * *": "Day 1 of the month at 02:00",
    "0 10 1 1,4,7,10 *": "Day 1 of Jan, Apr, Jul and Oct at 10:00",
    "0 9 * 12 *": "Every day in Dec at 09:00",
    "@daily": "Every day at 00:00",
  })) {
    assert.equal(describeCron(expression), description, expression)
  }
})

test("describeCron puts times of day in the schedule's time zone", () => {
  assert.equal(describeCron("45 16 * * 1-5", "Asia/Kolkata"), "Weekdays at 16:45 Asia/Kolkata")
  assert.equal(describeCron("*/10 * * * *", "Asia/Kolkata"), "Every 10 minutes")
})

test("describeCron leaves schedules it cannot say plainly to the expression", () => {
  for (const expression of ["5,35 9-17 * * 1-5", "0 9 1 * 1", "0 9 * * 1#2", "0 9 * *"]) {
    assert.equal(describeCron(expression), undefined, expression)
  }
})

test("describeTiming says a one-off schedule's time in its time zone", () => {
  assert.equal(
    describeTiming({ run_at: "2026-12-22T11:30:00Z", time_zone: "Asia/Kolkata" }),
    "Once on Tue, 22 Dec 2026, 17:00 Asia/Kolkata"
  )
  assert.equal(
    describeTiming({ schedule: "0 9 * * 1", time_zone: "Europe/Berlin" }),
    "Mondays at 09:00 Europe/Berlin"
  )
})
