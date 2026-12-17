import assert from "node:assert/strict"
import { test } from "node:test"
import { pairingCountdown } from "./pairing-countdown"

test("the pairing countdown uses elapsed time and expires at five minutes", () => {
  const start = 1_000_000
  assert.equal(pairingCountdown(start, start), "5:00")
  assert.equal(pairingCountdown(start, start + 58_500), "4:02")
  assert.equal(pairingCountdown(start, start + 299_999), "0:01")
  assert.equal(pairingCountdown(start, start + 300_000), null)
  assert.equal(pairingCountdown(start, start + 600_000), null)
})
