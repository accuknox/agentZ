import assert from "node:assert/strict"
import { link, mkdir, mkdtemp, readdir, readFile, rm, symlink, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { afterEach, beforeEach, test } from "node:test"

import { multipart, openUploads, safeFileName, saveOnce } from "./browser-files"

let root: string
let directory: string
let staging: string
beforeEach(async () => {
  root = await mkdtemp(join(tmpdir(), "browser-files-"))
  directory = join(root, "Downloads")
  staging = join(root, ".agentz", "browser", "root")
})
afterEach(() => rm(root, { recursive: true, force: true }))

const bytes = Buffer.from("cinema,time,price\nPVR ICON,19:30,450\n")
const file = () => ({
  id: "a1",
  name: "showtimes.csv",
  size: bytes.length,
  directory,
  staging,
})
async function* chunks(data = bytes) {
  yield data.subarray(0, 5)
  yield data.subarray(5)
}
const visible = async () => (await readdir(directory)).sort()

test("file names stay inside the destination and visible", () => {
  assert.equal(safeFileName("../../etc/passwd"), "passwd")
  assert.equal(safeFileName("..\\..\\boot.ini"), "boot.ini")
  assert.equal(safeFileName(".bashrc"), "bashrc")
  assert.equal(safeFileName(".."), "download")
  assert.equal(safeFileName("invoice\u202Efdp.exe"), "invoicefdp.exe")
  assert.equal(safeFileName("a\nb\0c.pdf"), "abc.pdf")
})

test("exports preserve existing files and retries never recreate a removed download", async () => {
  await mkdir(directory, { recursive: true })
  await writeFile(join(directory, "showtimes.csv"), "mine")
  await symlink("/nonexistent", join(directory, "showtimes (1).csv"))
  const path = await saveOnce(file(), async () => chunks(), AbortSignal.timeout(5000))
  assert.equal(path, join(directory, "showtimes (2).csv"))
  assert.equal(await readFile(join(directory, "showtimes.csv"), "utf8"), "mine")
  assert.deepEqual(await readFile(path), bytes)
  await rm(path)
  const retry = await saveOnce(
    file(),
    async () => assert.fail("downloaded twice"),
    AbortSignal.timeout(5000)
  )
  assert.equal(retry, path)
  assert.deepEqual(await visible(), ["showtimes (1).csv", "showtimes.csv"])
})

test("a failed or short transfer publishes nothing and keeps no partial data", async () => {
  async function* broken() {
    yield bytes.subarray(0, 5)
    throw new Error("connection reset")
  }
  await assert.rejects(saveOnce(file(), async () => broken(), AbortSignal.timeout(5000)))
  await assert.rejects(
    saveOnce(file(), async () => chunks(bytes.subarray(0, 8)), AbortSignal.timeout(5000)),
    /ended early/
  )
  assert.deepEqual(await visible(), [])
  assert.deepEqual(await readdir(staging), [])
  const path = await saveOnce(file(), async () => chunks(), AbortSignal.timeout(5000))
  assert.deepEqual(await readFile(path), bytes)
})

test("an export interrupted after choosing its name finishes without a duplicate", async () => {
  await mkdir(directory, { recursive: true })
  await mkdir(staging, { recursive: true })
  const claimed = join(directory, "showtimes.csv")
  await writeFile(join(staging, "a1.partial"), bytes)
  await writeFile(join(staging, "a1"), claimed)
  const fail = async (): Promise<AsyncIterable<Uint8Array>> => {
    throw new Error("must not download again")
  }
  assert.equal(await saveOnce(file(), fail, AbortSignal.timeout(5000)), claimed)
  assert.deepEqual(await readFile(claimed), bytes)

  // Interrupted after linking, before removing the staged copy.
  await link(claimed, join(staging, "a1.partial"))
  assert.equal(await saveOnce(file(), fail, AbortSignal.timeout(5000)), claimed)
  assert.deepEqual(await visible(), ["showtimes.csv"])
})

test("uploads open only allowed regular files and stream them as multipart", async () => {
  const allowed = join(root, "checkout")
  await mkdir(allowed)
  await writeFile(join(allowed, "receipt march.txt"), bytes)
  await writeFile(join(root, "secret"), "token")
  await symlink(join(root, "secret"), join(allowed, "link"))
  await mkdir(join(allowed, "folder"))
  const limit = 90 * 1024 * 1024
  await assert.rejects(openUploads(["link"], allowed, [allowed], limit), /outside/)
  await assert.rejects(openUploads(["../secret"], allowed, [allowed], limit), /outside/)
  await assert.rejects(openUploads(["folder"], allowed, [allowed], limit), /regular files/)
  await assert.rejects(openUploads(["receipt march.txt"], allowed, [allowed], 4), /at most/)

  const files = await openUploads(["receipt march.txt"], allowed, [allowed], limit)
  const body = await new Response(multipart(files, "b0undary"), {
    headers: { "content-type": "multipart/form-data; boundary=b0undary" },
  }).formData()
  const upload = body.get("files")
  assert.ok(upload instanceof File)
  assert.equal(upload.name, "receipt march.txt")
  assert.deepEqual(Buffer.from(await upload.arrayBuffer()), bytes)
})
