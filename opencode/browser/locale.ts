import type { Protocol } from "devtools-protocol"
import type { BrowserRequest } from "../config/lib/gateway/client/types.gen"
import type { Page as ChromiumPage } from "./chromium"

type Page = Pick<ChromiumPage, "send">
type Locale = Pick<BrowserRequest, "language" | "timezone">
type Coordinates = Pick<BrowserRequest, "latitude" | "longitude">

const locales = new WeakMap<Page, Locale>()

/**
 * Applies the given preferences from the next page load, keeping earlier ones. An empty language
 * or timezone restores the default.
 *
 * agent-browser sets only Intl's locale and its overrides end with its process, so the worker
 * holds them on its own session instead.
 */
export async function setLocale(page: Page, input: Locale) {
  const { language, timezone } = input
  const [locale] = language ? Intl.getCanonicalLocales(language) : [""]
  // Chromium ignores an unknown timezone without reporting it.
  if (timezone) new Intl.DateTimeFormat("en", { timeZone: timezone })
  const earlier = locales.get(page)
  locales.set(page, {
    language: language ?? earlier?.language,
    timezone: timezone ?? earlier?.timezone,
  })
  if (language !== undefined) {
    const base = locale.split("-")[0]
    await page.send("Emulation.setUserAgentOverride", {
      userAgent: "",
      acceptLanguage: base === locale ? locale : `${locale},${base}`,
    })
    await page.send("Emulation.setLocaleOverride", { locale })
  }
  if (timezone !== undefined)
    await page.send("Emulation.setTimezoneOverride", { timezoneId: timezone })
}

/** Gives a popup the language and timezone of its opener. It never receives a location. */
export async function inheritLocale(page: Page, opener: Page) {
  const { language, timezone } = locales.get(opener) ?? {}
  for (const preference of [{ language }, { timezone }])
    await setLocale(page, preference).catch((error: Error) => {
      // A popup sharing its opener's process already has the opener's override.
      if (!error.message.includes("already in effect")) throw error
    })
}

// Permission covers every tab in the profile while coordinates cover every site in a tab. With a
// single permitted origin, no site can read the coordinates meant for another.
let permitted: { origin: string; pages: Map<ChromiumPage, () => void> } | undefined

/** Reports the location as unavailable, so a permitted site cannot learn where the host is. */
export function hideLocation(page: Pick<ChromiumPage, "send">) {
  return page.send("Emulation.setGeolocationOverride", {})
}

/** Shares coordinates with the exact origin of a URL until the page leaves it or closes. */
export async function shareLocation(
  page: ChromiumPage,
  url: URL,
  { latitude, longitude }: Coordinates
) {
  if (latitude === undefined || longitude === undefined)
    throw new Error("Supply both latitude and longitude")
  const { origin, protocol, hostname } = url
  if (protocol !== "https:" && !["localhost", "127.0.0.1", "[::1]"].includes(hostname))
    throw new Error("A location can only be shared with an HTTPS website")
  const sharing = permitted?.pages.keys().some((other) => other !== page)
  if (sharing && permitted?.origin !== origin)
    throw new Error(
      "Another tab is sharing a location with a different website. Wait for it to finish, or continue without a location."
    )
  // Reserve the origin before waiting, so two tabs cannot both claim one. Chromium handles
  // commands in order, so the previous site loses access before the new coordinates arrive.
  const revoked = clearLocation(page)
  const clear = () => void clearLocation(page).catch(() => {})
  const moved = ({ frame }: Protocol.Page.FrameNavigatedEvent) => {
    if (!frame.parentId && URL.parse(frame.url)?.origin !== origin) clear()
  }
  page.on("Page.frameNavigated", moved)
  page.once("closed", clear)
  permitted ??= { origin, pages: new Map() }
  permitted.pages.set(page, () => {
    page.off("Page.frameNavigated", moved)
    page.off("closed", clear)
  })
  await Promise.all([
    revoked,
    setPermission(page, origin, "granted"),
    page.send("Emulation.setGeolocationOverride", { latitude, longitude, accuracy: 100 }),
  ])
}

export function sharesLocation(page: ChromiumPage) {
  return !!permitted?.pages.has(page)
}

export async function clearLocation(page: ChromiumPage) {
  const stop = permitted?.pages.get(page)
  if (!permitted || !stop) return
  stop()
  const { origin, pages } = permitted
  pages.delete(page)
  if (!pages.size) permitted = undefined
  await Promise.all([
    // A closed page has no location left to hide.
    hideLocation(page).catch(() => {}),
    permitted ? undefined : setPermission(page, origin, "prompt"),
  ])
}

function setPermission({ chrome }: ChromiumPage, origin: string, setting: "granted" | "prompt") {
  return chrome.send("Browser.setPermission", {
    permission: { name: "geolocation" },
    setting,
    origin,
  })
}
