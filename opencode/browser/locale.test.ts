import { test } from "node:test"
import assert from "node:assert/strict"
import { Page, type Chromium } from "./chromium.ts"
import { clearLocation, inheritLocale, setLocale, shareLocation, sharesLocation } from "./locale.ts"

function page(fail?: string) {
  const sent: [string, unknown][] = []
  const send = async (method: string, params: unknown) => {
    sent.push([method.replace("Emulation.set", ""), params])
    if (method.includes(fail ?? "none")) throw new Error("Timezone override is already in effect")
  }
  return { page: { send: send as Page["send"] }, sent }
}

test("invalid preferences change nothing", async () => {
  const { page: target, sent } = page()
  await assert.rejects(setLocale(target, { language: "!!" }))
  await assert.rejects(setLocale(target, { language: "hi-IN", timezone: "Mars/X" }))
  assert.deepEqual(sent, [])
})

test("popups inherit accumulated preferences and tolerate a shared process", async () => {
  const opener = page()
  await setLocale(opener.page, { language: "hi-in" })
  await setLocale(opener.page, { timezone: "Asia/Kolkata" })
  const popup = page("Timezone")
  await inheritLocale(popup.page, opener.page)
  assert.deepEqual(popup.sent, [
    ["UserAgentOverride", { userAgent: "", acceptLanguage: "hi-IN,hi" }],
    ["LocaleOverride", { locale: "hi-IN" }],
    ["TimezoneOverride", { timezoneId: "Asia/Kolkata" }],
  ])
  const plain = page()
  await inheritLocale(plain.page, page().page)
  assert.deepEqual(plain.sent, [])
})

const shop = new URL("https://shop.example/stores?near=me")
const maps = new URL("https://maps.example")
const mumbai = { latitude: 19, longitude: 72.8 }
const coordinates = { ...mumbai, accuracy: 100 }

// Records what Chromium receives from every tab, in order.
function profile() {
  const sent: unknown[][] = []
  const call = async (tab: string | undefined, method: string, params: Record<string, unknown>) => {
    if (method === "Browser.setPermission") sent.push([params.origin, params.setting])
    else sent.push([tab, params])
  }
  const chrome = {
    call,
    send: (method: string, params: Record<string, unknown>) => call(undefined, method, params),
  } as unknown as Chromium
  return { sent, tab: (id: string) => new Page(chrome, id) }
}

function visit(page: Page, url: string, parentId?: string) {
  page.emit("Page.frameNavigated", {
    frame: { url, parentId },
  } as Parameters<typeof page.emit<"Page.frameNavigated">>[1])
}

test("a location needs both coordinates and a secure website", async () => {
  const { sent, tab } = profile()
  const page = tab("a")
  await assert.rejects(shareLocation(page, shop, { latitude: 1 }), /both latitude and longitude/)
  for (const url of ["http://shop.example", "http://localhost.evil.example"])
    await assert.rejects(shareLocation(page, new URL(url), mumbai), /HTTPS/)
  assert.deepEqual(sent, [])
})

test("switching websites revokes the first before the new coordinates arrive", async () => {
  const { sent, tab } = profile()
  const page = tab("a")
  await shareLocation(page, shop, mumbai)
  await shareLocation(page, maps, mumbai)
  assert.deepEqual(sent, [
    [shop.origin, "granted"],
    ["a", coordinates],
    ["a", {}],
    [shop.origin, "prompt"],
    [maps.origin, "granted"],
    ["a", coordinates],
  ])
  await clearLocation(page)
})

test("only one website in the profile can have a location", async () => {
  const { sent, tab } = profile()
  const [first, second] = [tab("a"), tab("b")]
  const sharing = shareLocation(first, shop, mumbai)
  await assert.rejects(shareLocation(second, maps, mumbai), /different website/)
  await sharing
  await shareLocation(second, shop, { latitude: 1, longitude: 2 })
  sent.length = 0
  first.emit("closed")
  assert.deepEqual(sent, [["a", {}]])
  second.emit("closed")
  assert.deepEqual(sent.slice(1), [
    ["b", {}],
    [shop.origin, "prompt"],
  ])
  await shareLocation(first, maps, mumbai)
  await clearLocation(first)
})

test("leaving the exact origin clears the location", async () => {
  const { tab } = profile()
  const page = tab("a")
  for (const url of [
    "https://www.shop.example/",
    "http://shop.example/",
    "https://shop.example:8443/",
    "about:blank",
    "chrome-error://chromewebdata/",
    "",
  ]) {
    await shareLocation(page, shop, mumbai)
    visit(page, "https://shop.example/other")
    visit(page, "https://ads.example/", "main")
    assert.equal(sharesLocation(page), true)
    visit(page, url)
    assert.equal(sharesLocation(page), false, url)
  }
})
