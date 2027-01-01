import { readFileSync } from "node:fs"
import { freemem } from "node:os"
import { workingSet } from "../config/lib/working-set.ts"

const cgroup = "/sys/fs/cgroup"
const MiB = 1024 * 1024
// Measured locally with Chrome 159: Chromium and its first light page take about
// 275 MiB and each further one about 50 MiB. Reserving 128 or 192 MiB let
// concurrent 400 MiB pages exhaust a 2 GiB pod. A page that keeps growing can
// still exceed its reservation and the headroom.
const launchCost = 128 * MiB
const pageCost = 256 * MiB
const headroom = 256 * MiB
const checkInterval = 250
const reclaimInterval = 1_000
const assumedLimit = 2048 * MiB
const reportLifetime = 10_000
const popupBurst = 10
const popupInterval = 5_000

export interface Memory {
  limit: number
  used?: number
  nodeFree: number
}

interface Host {
  pages(): number
  /** Closes the least recently used page that is safe to lose, if there is one. */
  reclaim(): Promise<void>
}

type Release = () => void
type Waiter = (release: Release) => void

function readMemory(): Memory {
  const read = (name: string) => readFileSync(`${cgroup}/memory.${name}`, "utf8")
  const nodeFree = freemem()
  try {
    // Kubelet gives a container without its own limit the limit of its pod.
    const limit = Number(read("max")) || assumedLimit
    return { limit, used: workingSet(read("current"), read("stat")), nodeFree }
  } catch {
    return { limit: assumedLimit, nodeFree }
  }
}

/**
 * Admits pages against the memory the browser shares with the agent container.
 * The browser cannot see that container's cgroup, so the agent reports its own.
 * The agent runs untrusted code, and a false report can only harm its own pod.
 */
export class Capacity {
  private reserved = 0
  private report?: { used: number; at: number }
  // Callers take turns, so one opening many pages cannot starve another.
  private readonly queue = new Map<string, Set<Waiter>>()
  private readonly popups = new Map<string, number>()
  private timer?: NodeJS.Timeout
  private reclaiming = false
  private settled = 0
  private readonly host: Host
  private readonly read: () => Memory

  constructor(host: Host, read = readMemory) {
    this.host = host
    this.read = read
  }

  reportAgent(used: number) {
    this.report = { used, at: Date.now() }
    this.admit()
  }

  /** Waits for room for one page. Release once the page has loaded or failed. */
  async acquire(caller: string, signal: AbortSignal, timeout: number) {
    signal.throwIfAborted()
    const { promise, resolve, reject } = Promise.withResolvers<Release>()
    const waiters = this.queue.get(caller) ?? new Set()
    this.queue.set(caller, waiters.add(resolve))
    const leave = (reason: unknown) => {
      // Leave before rejecting, so that nobody grants room to an abandoned wait.
      waiters.delete(resolve)
      if (!waiters.size && this.queue.get(caller) === waiters) this.queue.delete(caller)
      reject(reason)
    }
    const cancel = () => leave(signal.reason)
    signal.addEventListener("abort", cancel, { once: true })
    const timer = setTimeout(
      leave,
      timeout,
      new Error(
        "Browser memory is low. Close tabs you no longer need or stop other running work, then try again."
      )
    )
    this.check()
    try {
      return await promise
    } finally {
      clearTimeout(timer)
      signal.removeEventListener("abort", cancel)
    }
  }

  /** Admits a popup Chromium already opened. Close the popup when this returns undefined. */
  admitPopup(caller: string) {
    const now = Date.now()
    for (const [key, at] of this.popups) if (at <= now) this.popups.delete(key)
    const next = (this.popups.get(caller) ?? now) + popupInterval
    if (next - now > popupBurst * popupInterval || !this.fits(pageCost)) return
    this.popups.set(caller, next)
    return this.reserve()
  }

  /** Accounts for a page about to grow without waiting, such as one navigating elsewhere. */
  reserve(cost = pageCost): Release {
    this.reserved += cost
    this.timer ??= setInterval(() => this.check(), checkInterval).unref()
    let held = true
    return () => {
      if (!held) return
      held = false
      this.reserved -= cost
      this.admit()
    }
  }

  private available() {
    const { limit, used, nodeFree } = this.read()
    const pages = this.host.pages()
    const browser = used ?? (pages && launchCost + pages * pageCost)
    const fresh = this.report && Date.now() - this.report.at < reportLifetime
    // Without a current report, leave half of the budget to the agent.
    const agent = fresh && this.report ? this.report.used : limit / 2
    return Math.min(limit - browser - agent, nodeFree)
  }

  private fits(cost: number) {
    return this.available() - this.reserved - cost >= headroom
  }

  private admit() {
    for (const [caller, waiters] of this.queue) {
      const cost = this.host.pages() ? pageCost : launchCost + pageCost
      if (!this.fits(cost)) return
      const [grant] = waiters
      waiters.delete(grant)
      this.queue.delete(caller)
      if (waiters.size) this.queue.set(caller, waiters)
      grant(this.reserve(cost))
    }
  }

  private check() {
    this.admit()
    if (this.queue.size) this.timer ??= setInterval(() => this.check(), checkInterval).unref()
    else if (!this.reserved && !this.host.pages()) {
      clearInterval(this.timer)
      this.timer = undefined
      return
    }
    if (this.reclaiming || Date.now() < this.settled) return
    if (!this.queue.size && this.available() >= headroom) return
    this.reclaiming = true
    void this.host
      .reclaim()
      .catch((error) => console.error("Browser page could not be reclaimed", error))
      .finally(() => {
        this.reclaiming = false
        // Chromium returns a closed page's memory over the next few hundred milliseconds.
        this.settled = Date.now() + reclaimInterval
      })
  }
}
