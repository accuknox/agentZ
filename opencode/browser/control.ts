import { setTimeout as delay } from "node:timers/promises"

export class BrowserPaused extends Error {
  constructor(
    message = "A person is using the browser. Wait for them to return control, then take a fresh snapshot."
  ) {
    super(message)
  }
}

const settleMs = 150
const recoveryMs = 2 * 60 * 1000

export class Control {
  viewer: string | null = null
  private readonly queues = new Map<string, { tail: Promise<void>; revision: number }>()
  private switching = false
  private interruption = new AbortController()
  private recovery?: NodeJS.Timeout

  /** Calls changed after every completed or failed switch between viewer and agent. */
  constructor(private readonly changed = () => {}) {}

  get paused() {
    return this.switching || this.viewer !== null
  }

  ready(viewer: string) {
    return !this.switching && (this.viewer === null || this.viewer === viewer)
  }

  busy(tab: string) {
    return this.queues.has(tab)
  }

  interrupt(tab: string) {
    const queue = this.queues.get(tab)
    if (queue) queue.revision++
  }

  /** The action's signal aborts when a viewer takes control before it settles. */
  async run<T>(
    viewer: string | null,
    action: (signal: AbortSignal) => Promise<T>,
    tab = "",
    deadline = Infinity
  ): Promise<T> {
    if (viewer !== this.viewer || this.switching) throw new BrowserPaused()
    const { signal } = this.interruption
    const queue = this.queues.get(tab) ?? { tail: Promise.resolve(), revision: 0 }
    const { tail, revision } = queue
    const done = Promise.withResolvers<void>()
    queue.tail = done.promise
    this.queues.set(tab, queue)
    try {
      await tail
      if (revision !== queue.revision) {
        if (this.paused) throw new BrowserPaused()
        throw new Error("Previous action interrupted. Inspect the page before retrying.")
      }
      if (Date.now() >= deadline) throw new Error("Browser action expired before it could start")
      return await action(signal)
    } catch (error) {
      throw signal.aborted ? signal.reason : error
    } finally {
      done.resolve()
      if (queue.tail === done.promise) this.queues.delete(tab)
    }
  }

  async begin(viewer: string, prepare?: () => Promise<void>) {
    if (!this.ready(viewer)) throw new Error("Someone else is controlling the browser.")
    if (this.viewer === viewer) return false
    this.switching = true
    try {
      for (const queue of this.queues.values()) queue.revision++
      const settled = this.settled()
      await Promise.race([settled, delay(settleMs)])
      this.interruption.abort(
        new BrowserPaused(
          "A person took control while this action was running. It may have completed. Wait for them to return control, then check the page before doing anything else."
        )
      )
      this.interruption = new AbortController()
      await settled
      await prepare?.()
      this.viewer = viewer
      return true
    } finally {
      this.switching = false
      this.changed()
    }
  }

  /** Moves control to another window of the same person. */
  async transfer(viewer: string) {
    if (this.switching || !this.viewer) throw new Error("Browser is busy")
    this.switching = true
    try {
      await this.settled()
      clearTimeout(this.recovery)
      this.viewer = viewer
    } finally {
      this.switching = false
      this.changed()
    }
  }

  async release(viewer: string, reset: () => Promise<void>) {
    if (!this.viewer) return false
    if (!this.ready(viewer)) throw new Error("Browser is busy")
    this.switching = true
    try {
      await this.settled()
      await reset()
      clearTimeout(this.recovery)
      this.viewer = null
      return true
    } finally {
      this.switching = false
      this.changed()
    }
  }

  /** Keeps the browser private while its controller is away, then discards the private work. */
  recover(
    viewer: string,
    connected: () => boolean,
    expire: () => Promise<void>,
    grace = recoveryMs
  ) {
    if (this.viewer !== viewer) return
    clearTimeout(this.recovery)
    this.recovery = setTimeout(() => {
      if (connected()) return
      void this.release(viewer, expire).catch(() =>
        this.recover(viewer, connected, expire, Math.min(grace, 5000))
      )
    }, grace)
    this.recovery.unref()
  }

  private async settled() {
    await Promise.all(this.queues.values().map((queue) => queue.tail))
  }
}
