import type { BrowserRequest } from "../config/lib/gateway/client/types.gen"
import type { Page as ChromiumPage } from "./chromium"

type Page = Pick<ChromiumPage, "send">
type Locale = Pick<BrowserRequest, "language" | "timezone" | "latitude" | "longitude">

const locales = new WeakMap<Page, Locale>()

/**
 * Applies the given preferences from the next page load, keeping earlier ones. An empty language
 * or timezone restores the default. Coordinates never grant a site access to them.
 *
 * agent-browser sets only Intl's locale and its overrides end with its process, so the worker
 * holds them on its own session instead.
 */
export async function setLocale(page: Page, input: Locale) {
  const { language, timezone, latitude, longitude } = input
  if ((latitude === undefined) !== (longitude === undefined))
    throw new Error("Supply both latitude and longitude")
  const [locale] = language ? Intl.getCanonicalLocales(language) : [""]
  // Chromium ignores an unknown timezone without reporting it.
  if (timezone) new Intl.DateTimeFormat("en", { timeZone: timezone })
  const given = Object.entries({ language, timezone, latitude, longitude }).filter(
    ([, value]) => value !== undefined
  )
  locales.set(page, { ...locales.get(page), ...Object.fromEntries(given) })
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
  if (latitude !== undefined)
    await page.send("Emulation.setGeolocationOverride", { latitude, longitude, accuracy: 100 })
}

/** Gives a popup the preferences of the page that opened it. */
export async function inheritLocale(page: Page, opener: Page) {
  const { language, timezone, latitude, longitude } = locales.get(opener) ?? {}
  for (const preference of [{ language }, { timezone }, { latitude, longitude }])
    await setLocale(page, preference).catch((error: Error) => {
      // A popup sharing its opener's process already has the opener's override.
      if (!error.message.includes("already in effect")) throw error
    })
}
