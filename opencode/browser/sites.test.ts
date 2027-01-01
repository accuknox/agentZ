import { test, type TestContext } from "node:test"
import assert from "node:assert/strict"
import { mkdir, mkdtemp, readdir, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { DatabaseSync } from "node:sqlite"
import { Control } from "./control.ts"
import { Sites, type Browser } from "./sites.ts"

const stopped = (pages: string[] = []): Browser => ({
  lifecycle: new Control(),
  pages: () => pages,
  running: () => undefined,
  launch: () => Promise.reject(new Error("Chromium must stay idle")),
})

async function profile(t: TestContext) {
  const root = await mkdtemp(join(tmpdir(), "sites-"))
  t.after(() => rm(root, { recursive: true, force: true }))
  const sites = new Sites(root)
  await mkdir(join(sites.profile, "Default", "Local Storage"), {
    recursive: true,
  })
  for (const file of ["Local State", "Default/Preferences", "Default/Web Data", "Default/History"])
    await writeFile(join(sites.profile, file), "")
  return { root, sites }
}

test("listing survives a restart without starting Chromium", async (t) => {
  const { root, sites } = await profile(t)
  for (const url of [
    "https://shop.test/cart?id=1",
    "https://shop.test/account",
    "http://localhost:3000/",
    "about:blank",
    "data:text/html,secret",
    "chrome://settings",
  ])
    await sites.visit(url)
  const restarted = new Sites(root)
  assert.deepEqual(await restarted.manage({ operation: "sites" }, stopped()), [
    "https://shop.test",
    "http://localhost:3000",
  ])
})

test("listing reads cookies and databases from the stopped profile", async (t) => {
  const root = await mkdtemp(join(tmpdir(), "sites-"))
  t.after(() => rm(root, { recursive: true, force: true }))
  const sites = new Sites(root)
  await mkdir(join(sites.profile, "Default", "IndexedDB", "https_mail.test_0.indexeddb.leveldb"), {
    recursive: true,
  })
  const database = new DatabaseSync(join(sites.profile, "Default", "Cookies"))
  database.exec(
    "CREATE TABLE cookies (host_key TEXT, name TEXT, source_scheme INTEGER, source_port INTEGER, is_persistent INTEGER, expires_utc INTEGER)"
  )
  const later = (Date.now() + 11644473600000 + 60000) * 1000
  const insert = database.prepare("INSERT INTO cookies VALUES (?, ?, ?, ?, ?, ?)")
  insert.run("www.shop.test", "cart", 2, 443, 1, later)
  insert.run(".shop.test", "session", 2, 443, 1, later)
  insert.run("login.idp.test", "sso", 2, 443, 1, later)
  insert.run("localhost", "dev", 1, 3000, 1, later)
  insert.run("old.test", "session", 2, 443, 1, 1)
  insert.run("closed.test", "session", 2, 443, 0, later)
  database.close()
  await sites.visit("https://www.shop.test/")
  assert.deepEqual(await sites.manage({ operation: "sites" }, stopped()), [
    "https://www.shop.test",
    "https://mail.test",
    "https://login.idp.test",
    "http://localhost:3000",
  ])
})

test("clearing browsing data keeps settings and refuses while the browser is in use", async (t) => {
  const { root, sites } = await profile(t)
  await sites.visit("https://shop.test/")
  await assert.rejects(
    sites.manage({ operation: "clearData" }, stopped(["https://news.test/"])),
    /in use/
  )
  assert.deepEqual((await readdir(join(sites.profile, "Default"))).sort(), [
    "History",
    "Local Storage",
    "Preferences",
    "Web Data",
  ])
  for (let attempt = 0; attempt < 2; attempt++)
    assert.deepEqual(await sites.manage({ operation: "clearData" }, stopped()), [])
  assert.deepEqual((await readdir(sites.profile)).sort(), ["Default", "Local State"])
  assert.deepEqual(await readdir(join(sites.profile, "Default")), ["Preferences"])
  assert.deepEqual(await new Sites(root).list(), [])
})

test("resetting the profile removes its settings too", async (t) => {
  const { sites } = await profile(t)
  await sites.visit("https://shop.test/")
  assert.deepEqual(await sites.manage({ operation: "resetProfile" }, stopped()), [])
  assert.deepEqual(await readdir(sites.profile), [])
})

test("clearing a site accepts only an exact website origin", async (t) => {
  const { sites } = await profile(t)
  for (const origin of [undefined, "https://shop.test/cart", "file:///etc", "shop.test"])
    await assert.rejects(sites.manage({ operation: "clearSite", origin }, stopped()), /origin/)
})
