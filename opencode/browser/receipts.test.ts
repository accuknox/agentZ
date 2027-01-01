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
    first.begin("chat", "completed")
    first.complete("chat", "completed")
    first.begin("chat", "uncertain")
    first.close()

    const next = new Receipts(root)
    assert.equal(next.completed("chat", "completed"), true)
    assert.equal(next.completed("chat", "uncertain"), false)
    assert.equal(next.completed("chat", "new"), false)
    assert.throws(() => next.begin("chat", "uncertain"), /already submitted/)
    assert.throws(() => next.begin("chat", "completed"), /already submitted/)
    next.begin("chat", "new")
    next.begin("other", "completed")
    next.complete("other", "completed")
    next.forget("chat")
    assert.equal(next.completed("chat", "completed"), false)
    assert.equal(next.completed("other", "completed"), true)
    next.close()
  } finally {
    await rm(root, { recursive: true, force: true })
  }
})
