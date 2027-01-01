import { readdir, readFile, rename, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { DatabaseSync } from "node:sqlite"
import { z } from "zod"
import type { BrowserRequest } from "../config/lib/gateway/client/types.gen"
import type { Chromium } from "./chromium"
import type { Control } from "./control"
import { sentTo } from "./identity"

const sqliteCannotOpen = 14

export interface Browser {
  lifecycle: Control
  /** URLs of the open tabs. */
  pages(): string[]
  running(): Promise<Chromium> | undefined
  launch(): Promise<Chromium>
}

/** Finds the websites that keep data in the profile without starting Chromium. */
export class Sites {
  readonly profile: string
  private readonly file: string
  private origins?: Promise<Set<string>>
  private saving = Promise.resolve()

  constructor(root: string) {
    this.profile = join(root, "default")
    this.file = join(root, "sites.json")
  }

  async manage(input: BrowserRequest, browser: Browser): Promise<string[]> {
    switch (input.operation) {
      case "sites":
        return this.list(browser.running())
      case "clearSite": {
        const origin = input.origin && webOrigin(input.origin)
        if (!origin || origin !== input.origin) throw new Error("Choose a website origin")
        return browser.lifecycle.run(null, () => this.clearSite(origin, browser))
      }
      case "clearData":
        // Preferences hold settings such as site permissions, not site data.
        return browser.lifecycle.run(null, () =>
          this.clearProfile(browser, ["Local State", join("Default", "Preferences")])
        )
      case "resetProfile":
        return browser.lifecycle.run(null, () => this.clearProfile(browser, []))
      default:
        throw new Error("Unsupported site operation")
    }
  }

  /** Never rejects, so callers can leave it unawaited. */
  async visit(url: string) {
    const origin = webOrigin(url)
    if (!origin) return
    try {
      const origins = await this.load()
      if (origins.has(origin)) return
      origins.add(origin)
      await this.save(origins)
    } catch (error) {
      console.error("Browser site list could not be saved", error)
    }
  }

  /** Pages the browser opened, plus websites that kept cookies or databases, such as sign-in redirects. */
  async list(running?: Promise<Chromium>) {
    const origins = new Set(await this.load())
    const [cookies, databases] = await Promise.all([
      running ? running.then(liveCookies).catch(() => []) : this.savedCookies(),
      readdir(join(this.profile, "Default", "IndexedDB")).catch(() => []),
    ])
    for (const name of databases) {
      const [, scheme, host, port] = /^(https?)_(.+)_(\d+)\.indexeddb\.leveldb$/.exec(name) ?? []
      const origin = scheme && originOf(scheme, host, port)
      if (origin) origins.add(origin)
    }
    for (const { domain, secure, port } of cookies) {
      const host = domain.replace(/^\./, "")
      if (origins.values().some((origin) => sentTo(domain, new URL(origin).hostname))) continue
      const origin = originOf(secure ? "https" : "http", host, port)
      if (origin) origins.add(origin)
    }
    return [...origins]
  }

  /** Chromium saves cookies to disk lazily, so the file is only current while it is stopped. */
  private savedCookies() {
    try {
      const database = new DatabaseSync(join(this.profile, "Default", "Cookies"), {
        readOnly: true,
      })
      try {
        // Chromium counts microseconds from 1601.
        const now = (Date.now() + 11644473600000) * 1000
        return database
          .prepare(
            "SELECT DISTINCT host_key, source_scheme, source_port FROM cookies WHERE is_persistent = 1 AND expires_utc > ?"
          )
          .all(now)
          .map((row) => ({
            domain: String(row.host_key),
            secure: row.source_scheme !== 1,
            port: String(row.source_port),
          }))
      } finally {
        database.close()
      }
    } catch (error) {
      // A profile Chromium never opened has no cookie database.
      if (!(error instanceof Error && "errcode" in error && error.errcode === sqliteCannotOpen))
        console.error("Browser cookies could not be listed", error)
      return []
    }
  }

  private async clearSite(origin: string, browser: Browser) {
    const { hostname } = new URL(origin)
    const chrome = await browser.launch()
    try {
      const { cookies } = await chrome.send("Storage.getCookies", {})
      const stored = cookies.filter((cookie) => sentTo(cookie.domain, hostname))
      const inUse = browser.pages().some((url) => {
        const page = URL.parse(url)
        return (
          page &&
          (page.origin === origin || stored.some((cookie) => sentTo(cookie.domain, page.hostname)))
        )
      })
      if (inUse) throw new Error(`${hostname} is open in the browser. Try again after it closes.`)
      // Storage commands need a page session, but apply to the whole profile.
      const { targetId } = await chrome.send("Target.createTarget", {
        url: "about:blank",
      })
      try {
        const page = await chrome.attach(targetId)
        await Promise.all(
          stored.map(({ name, domain, path, partitionKey }) =>
            page.send("Network.deleteCookies", {
              name,
              domain,
              path,
              partitionKey,
            })
          )
        )
        await page.send("Storage.clearDataForOrigin", {
          origin,
          storageTypes: "all",
        })
      } finally {
        await chrome.send("Target.closeTarget", { targetId }).catch(() => {})
      }
    } finally {
      if (!browser.pages().length) await chrome.close()
    }
    const origins = await this.load()
    if (origins.delete(origin)) await this.save(origins)
    return this.list(browser.running())
  }

  private async clearProfile(browser: Browser, keep: string[]) {
    if (browser.pages().length) throw new Error("The browser is in use. Try again after it closes.")
    await (await browser.running())?.close()
    await removeExcept(this.profile, keep)
    const origins = await this.load()
    origins.clear()
    await this.save(origins)
    return []
  }

  private load() {
    this.origins ??= this.read().catch((error) => {
      this.origins = undefined
      throw error
    })
    return this.origins
  }

  private async read() {
    let text: string
    try {
      text = await readFile(this.file, "utf8")
    } catch (error) {
      if (missing(error)) return new Set<string>()
      throw error
    }
    try {
      return new Set(z.array(z.string()).parse(JSON.parse(text)))
    } catch (error) {
      console.error("Browser site list is unreadable", error)
      return new Set<string>()
    }
  }

  private save(origins: Set<string>) {
    const saved = this.saving.then(async () => {
      const next = this.file + ".next"
      await writeFile(next, JSON.stringify([...origins]), { mode: 0o600 })
      await rename(next, this.file)
    })
    this.saving = saved.catch(() => {})
    return saved
  }
}

function webOrigin(url: string) {
  const parsed = URL.parse(url)
  return parsed?.protocol === "https:" || parsed?.protocol === "http:" ? parsed.origin : undefined
}

function missing(error: unknown) {
  return error instanceof Error && "code" in error && error.code === "ENOENT"
}

async function liveCookies(chrome: Chromium) {
  const { cookies } = await chrome.send("Storage.getCookies", {})
  return cookies.map(({ domain, sourceScheme, sourcePort }) => ({
    domain,
    secure: sourceScheme !== "NonSecure",
    port: String(sourcePort),
  }))
}

function originOf(scheme: string, host: string, port: string) {
  const parsed = URL.parse(`${scheme}://${host}`)
  if (parsed && Number(port) > 0) parsed.port = port
  return parsed?.origin
}

async function removeExcept(directory: string, keep: string[], prefix = "") {
  const entries = await readdir(directory).catch((error: unknown) => {
    if (missing(error)) return []
    throw error
  })
  await Promise.all(
    entries.map((entry) => {
      const path = join(prefix, entry)
      if (keep.includes(path)) return
      if (keep.some((kept) => kept.startsWith(path + "/")))
        return removeExcept(join(directory, entry), keep, path)
      return rm(join(directory, entry), { recursive: true, force: true })
    })
  )
}
