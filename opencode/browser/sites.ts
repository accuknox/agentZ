import { readdir, readFile, rename, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { z } from "zod"
import type { BrowserRequest } from "../config/lib/gateway/client/types.gen"
import type { Chromium } from "./chromium"
import type { Control } from "./control"

export interface Browser {
  lifecycle: Control
  /** URLs of the open tabs. */
  pages(): string[]
  running(): Promise<Chromium> | undefined
  launch(): Promise<Chromium>
}

/** Tracks which websites keep data in the profile, so listing them never starts Chromium. */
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
        return this.list()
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

  async list() {
    return [...(await this.load())]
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
    return [...origins]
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

function sentTo(domain: string, hostname: string) {
  return domain.startsWith(".")
    ? hostname === domain.slice(1) || hostname.endsWith(domain)
    : hostname === domain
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
