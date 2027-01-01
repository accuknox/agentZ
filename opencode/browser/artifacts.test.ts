import assert from "node:assert/strict"
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { afterEach, beforeEach, test } from "node:test"
import { Artifacts } from "./artifacts.ts"

let root: string
beforeEach(async () => {
  root = await mkdtemp(join(tmpdir(), "artifacts-"))
})
afterEach(() => rm(root, { recursive: true, force: true }))

const details = (sizeBytes: number) => ({
  fileName: "tickets.pdf",
  mimeType: "application/pdf",
  sizeBytes,
})
async function scratch(text: string) {
  const path = join(root, crypto.randomUUID())
  await writeFile(path, text)
  return path
}

test("files and their owners survive a restart", async () => {
  const store = new Artifacts(join(root, "store"))
  await store.load()
  const agent = await store.add(await scratch("agent"), { session: "s1" }, details(5))
  const mine = await store.add(await scratch("private"), { session: "s1", user: "u1" }, details(7))

  const restarted = new Artifacts(join(root, "store"))
  await restarted.load()
  assert.deepEqual([...restarted.keys()], [agent.id, mine.id])
  assert.equal(restarted.get(mine.id)?.user, "u1")
  assert.equal(restarted.get(agent.id)?.user, undefined)
  assert.equal(await readFile(restarted.get(agent.id)!.path, "utf8"), "agent")
  assert.equal(restarted.bytes, 12)
})

test("expired, incomplete and orphaned files are removed on load", async () => {
  const directory = join(root, "store")
  const store = new Artifacts(directory, undefined, undefined, 1000)
  await store.load()
  const old = await store.add(await scratch("old"), { session: "s1" }, details(3))
  const cut = await store.add(await scratch("cut"), { session: "s1" }, details(3))
  await writeFile(join(directory, cut.id), "c")
  await writeFile(join(directory, "orphan"), "x")
  await writeFile(join(directory, "half.tmp"), "{")

  const later = new Artifacts(directory, undefined, undefined, 1000)
  const now = Date.now
  Date.now = () => now() + 500
  await later.load()
  Date.now = now
  assert.deepEqual([...later.keys()], [old.id])
  assert.deepEqual((await readdir(directory)).sort(), [old.id, `${old.id}.json`].sort())

  Date.now = () => now() + 2000
  await later.prune()
  Date.now = now
  assert.equal(later.size, 0)
  assert.deepEqual(await readdir(directory), [])
})

test("the oldest files make room and deletion removes stored copies", async () => {
  const directory = join(root, "store")
  const store = new Artifacts(directory, 10, 2)
  await store.load()
  const first = await store.add(await scratch("aaaa"), { session: "s1" }, details(4))
  const second = await store.add(await scratch("bbbb"), { session: "s2" }, details(4))
  const third = await store.add(await scratch("cccc"), { session: "s1" }, details(4))
  assert.deepEqual([...store.keys()], [second.id, third.id])
  await store.drop(third.id)
  assert.deepEqual((await readdir(directory)).sort(), [second.id, `${second.id}.json`].sort())
  assert.equal(store.bytes, 4)
  assert.equal(store.has(first.id), false)
})
