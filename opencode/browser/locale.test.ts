import { test } from "node:test"
import assert from "node:assert/strict"
import type { Page } from "./chromium.ts"
import { inheritLocale, setLocale } from "./locale.ts"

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
  await assert.rejects(setLocale(target, { latitude: 1 }), /both latitude and longitude/)
  assert.deepEqual(sent, [])
})

test("popups inherit accumulated preferences and tolerate a shared process", async () => {
  const opener = page()
  await setLocale(opener.page, { language: "hi-in" })
  await setLocale(opener.page, { timezone: "Asia/Kolkata", latitude: 19, longitude: 72.8 })
  const popup = page("Timezone")
  await inheritLocale(popup.page, opener.page)
  assert.deepEqual(popup.sent, [
    ["UserAgentOverride", { userAgent: "", acceptLanguage: "hi-IN,hi" }],
    ["LocaleOverride", { locale: "hi-IN" }],
    ["TimezoneOverride", { timezoneId: "Asia/Kolkata" }],
    ["GeolocationOverride", { latitude: 19, longitude: 72.8, accuracy: 100 }],
  ])
  const plain = page()
  await inheritLocale(plain.page, page().page)
  assert.deepEqual(plain.sent, [])
})
