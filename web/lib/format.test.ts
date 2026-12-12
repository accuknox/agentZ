import assert from "node:assert/strict"
import { test } from "node:test"
import { timeZoneNames } from "./format"

test("timeZoneNames lists sorted unique IANA names including UTC", () => {
  const names = timeZoneNames()
  assert.ok(names.includes("UTC"))
  assert.ok(names.includes("Asia/Kolkata"))
  assert.ok(names.includes("Europe/Kyiv"))
  assert.ok(!names.includes("Asia/Calcutta"))
  assert.ok(!names.includes("Europe/Kiev"))
  assert.deepEqual(names, [...new Set(names)].sort())
})
