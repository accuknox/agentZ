import { test } from "node:test"
import assert from "node:assert/strict"
import { mkdtemp, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { Receipts } from "./receipts.ts"

test("restart preserves completed and uncertain actions without permitting a replay", async () => {
  const root = await mkdtemp(join(tmpdir(), "browser-receipts-"))
  try {
    const first = new Receipts(root)
    first.begin("completed")
    first.complete("completed")
    first.begin("uncertain")
    first.close()

    const next = new Receipts(root)
    assert.equal(next.completed("completed"), true)
    assert.equal(next.completed("uncertain"), false)
    assert.equal(next.completed("new"), false)
    assert.throws(() => next.begin("uncertain"), /already submitted/)
    assert.throws(() => next.begin("completed"), /already submitted/)
    next.begin("new")
    next.close()
  } finally {
    await rm(root, { recursive: true, force: true })
  }
})
