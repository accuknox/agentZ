import assert from "node:assert/strict"
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { test } from "node:test"
import { Artifacts } from "./artifacts.ts"

test("a restart preserves private file ownership and discards incomplete downloads", async (t) => {
  const root = await mkdtemp(join(tmpdir(), "artifacts-"))
  t.after(() => rm(root, { recursive: true, force: true }))
  const directory = join(root, "store")
  const store = new Artifacts(directory)
  await store.load()
  const add = async (user?: string) => {
    const path = join(root, "tickets.pdf")
    await writeFile(path, "tickets")
    return store.add(
      path,
      { session: "s1", user },
      {
        fileName: "tickets.pdf",
        mimeType: "application/pdf",
        sizeBytes: 7,
      }
    )
  }
  const mine = await add("u1")
  const cut = await add()
  const download = store.get(cut.id)
  assert.ok(download)
  await writeFile(download.path, "cut")

  const restarted = new Artifacts(directory)
  await restarted.load()
  const file = restarted.get(mine.id)
  assert.ok(file)
  assert.equal(file.session, "s1")
  assert.equal(file.user, "u1")
  assert.equal(await readFile(file.path, "utf8"), "tickets")
  assert.equal(restarted.has(cut.id), false)
})
