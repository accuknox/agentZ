import assert from "node:assert/strict"
import { test } from "node:test"
import { lazyResolver } from "./lazy-resolver"

test("a failed validator download blocks submission and can be retried", async () => {
  let attempts = 0
  const validate = lazyResolver(async () => {
    if (++attempts === 1) throw new Error("offline")
    return (await import("@/features/organizations/form-resolvers")).resolveWorkspace
  })
  const options = { fields: {}, shouldUseNativeValidation: false }
  const values = { name: "Example" }
  const offline = await validate(values, undefined, options)
  assert.deepEqual(offline.values, {})
  assert("root" in offline.errors)
  assert.deepEqual(await validate(values, undefined, options), { values, errors: {} })
  const invalid = await validate({ name: "" }, undefined, options)
  assert("name" in invalid.errors)
})
