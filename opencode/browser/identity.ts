import { setTimeout as delay } from "node:timers/promises"
import type { Page } from "./chromium"

/** Sign-in state: cookies by `[domain, path, name]`, and local storage read from open pages, by origin. */
export interface Snapshot {
  cookies: Map<string, string>
  storage: Map<string, Map<string, string>>
}

// Websites keep sign-ins in cookies page scripts cannot read, or under names like these.
const signInName =
  /auth|token|sess|sid|login|logged|user|account|jwt|credential|identity|oidc|saml/i

/**
 * Notices when one conversation changes a website's sign-in under another conversation's pages.
 * It reads the profile only when someone other than the acting conversation was active.
 */
export class Identity<T extends { session: string }> {
  private baseline?: Snapshot
  private active = new Set<string>()
  private queue = Promise.resolve()

  constructor(
    private readonly read: (tabs: T[]) => Promise<Snapshot | undefined>,
    private readonly url: (tab: T) => string
  ) {}

  /** Call before `session` acts. Resolves to the pages whose website sign-in someone else changed. */
  enter(session: string, controlled: Iterable<string>, tabs: Iterable<T>) {
    const pages = [...tabs]
    const result = this.queue.then(() => this.check(session, new Set(controlled), pages))
    this.queue = result.then(
      () => {},
      () => {}
    )
    return result
  }

  private async check(session: string, controlled: Set<string>, tabs: T[]) {
    const others = new Set([...this.active, ...controlled])
    others.delete(session)
    this.active = new Set([session, ...controlled])
    if (!tabs.some((tab) => tab.session !== session)) {
      // No other conversation has a page that a change could mislead.
      this.baseline = undefined
      return []
    }
    if (this.baseline && !others.size) return []
    const before = this.baseline
    const after = await this.read(tabs).catch(() => undefined)
    this.baseline = after
    if (!before || !after) return []
    const affected = changes(before, after)
    // With several people or conversations active, the change cannot be attributed to one.
    const [only] = others.size === 1 ? others : []
    return tabs.filter((tab) => tab.session !== only && affected(this.url(tab)))
  }
}

function changes(before: Snapshot, after: Snapshot) {
  const domains = new Set<string>()
  for (const key of new Set([...before.cookies.keys(), ...after.cookies.keys()]))
    if (before.cookies.get(key) !== after.cookies.get(key)) domains.add(JSON.parse(key)[0])
  const origins = new Set<string>()
  for (const [origin, items] of after.storage) {
    const previous = before.storage.get(origin)
    if (!previous) continue
    for (const key of new Set([...previous.keys(), ...items.keys()]))
      if (previous.get(key) !== items.get(key)) origins.add(origin)
  }
  return (url: string) => {
    const page = URL.parse(url)
    if (!page) return false
    return (
      origins.has(page.origin) || domains.values().some((domain) => sentTo(domain, page.hostname))
    )
  }
}

export function sentTo(domain: string, hostname: string) {
  return domain.startsWith(".")
    ? hostname === domain.slice(1) || hostname.endsWith(domain)
    : hostname === domain
}

/** Reads the sign-in state of the profile and of the websites open in `pages`. */
export async function readSnapshot(pages: { cdp: Page; url: string }[]): Promise<Snapshot> {
  const snapshot: Snapshot = { cookies: new Map(), storage: new Map() }
  const [first] = pages
  if (!first) return snapshot
  const byOrigin = new Map<string, Page>()
  for (const { cdp, url } of pages) {
    const origin = URL.parse(url)?.origin
    if (origin?.startsWith("http")) byOrigin.set(origin, cdp)
  }
  const { cookies } = await first.cdp.chrome.send("Storage.getCookies", {})
  for (const { domain, path, name, value, httpOnly } of cookies)
    if (httpOnly || signInName.test(name))
      snapshot.cookies.set(JSON.stringify([domain, path, name]), value)
  await Promise.all(
    byOrigin.entries().map(async ([origin, cdp]) => {
      // A busy page cannot answer. Its website is then left out of this comparison.
      const items = await Promise.race([
        cdp.send("DOMStorage.getDOMStorageItems", {
          storageId: { securityOrigin: origin, isLocalStorage: true },
        }),
        delay(1000, undefined, { ref: false }),
      ]).catch(() => undefined)
      if (!items) return
      snapshot.storage.set(
        origin,
        new Map(
          items.entries.flatMap(([key, value]) => (signInName.test(key) ? [[key, value]] : []))
        )
      )
    })
  )
  return snapshot
}
