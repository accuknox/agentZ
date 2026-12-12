import assert from "node:assert/strict"
import { test } from "node:test"
import { guessTimeZone, ianaTimeZone, timeZoneNames } from "./format"

test("ianaTimeZone replaces CLDR names that IANA superseded", () => {
  assert.equal(ianaTimeZone("Asia/Calcutta"), "Asia/Kolkata")
  assert.equal(ianaTimeZone("Europe/Kiev"), "Europe/Kyiv")
  assert.equal(ianaTimeZone("UTC"), "UTC")
  assert.equal(ianaTimeZone("Asia/Kolkata"), "Asia/Kolkata")
})

test("guessTimeZone reports the runtime zone by its IANA name", () => {
  const previous = process.env.TZ
  process.env.TZ = "Asia/Calcutta"
  try {
    assert.equal(guessTimeZone(), "Asia/Kolkata")
  } finally {
    if (previous === undefined) delete process.env.TZ
    else process.env.TZ = previous
  }
})

test("timeZoneNames lists sorted unique IANA names including UTC", () => {
  const names = timeZoneNames()
  assert.ok(names.includes("UTC"))
  assert.ok(names.includes("Asia/Kolkata"))
  assert.ok(names.includes("Europe/Kyiv"))
  assert.ok(!names.includes("Asia/Calcutta"))
  assert.ok(!names.includes("Europe/Kiev"))
  assert.deepEqual(names, [...new Set(names)].sort())
})
