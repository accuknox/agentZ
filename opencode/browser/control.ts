export class Control {
  viewer: string | null = null
  private readonly queues = new Map<string, { tail: Promise<void>; revision: number }>()
  private switching = false

  ready(viewer: string) {
    return !this.switching && (this.viewer === viewer || (!this.viewer && !this.queues.size))
  }

  interrupt(tab: string) {
    const queue = this.queues.get(tab)
    if (queue) queue.revision++
  }

  async run<T>(
    viewer: string | null,
    action: () => Promise<T>,
    deadline = Infinity,
    tab = ""
  ): Promise<T> {
    if (viewer !== this.viewer || this.switching)
      throw new Error(
        "Browser paused for human input. Wait for the user to return control, then inspect the page."
      )
    const queue = this.queues.get(tab) ?? { tail: Promise.resolve(), revision: 0 }
    const { tail, revision } = queue
    const done = Promise.withResolvers<void>()
    queue.tail = done.promise
    this.queues.set(tab, queue)
    try {
      await tail
      if (revision !== queue.revision)
        throw new Error("Previous action interrupted. Inspect the page before retrying.")
      if (Date.now() >= deadline) throw new Error("Browser action expired before it could start")
      return await action()
    } finally {
      done.resolve()
      if (queue.tail === done.promise) this.queues.delete(tab)
    }
  }

  async begin(viewer: string, prepare?: () => Promise<void>) {
    if (!this.ready(viewer)) throw new Error("Browser is busy. Check the page before trying again.")
    if (this.viewer === viewer) return false
    this.switching = true
    try {
      await prepare?.()
      this.viewer = viewer
      return true
    } finally {
      this.switching = false
    }
  }

  async release(viewer: string, reset: () => Promise<void>) {
    if (!this.viewer) return
    if (this.viewer !== viewer || this.switching) throw new Error("Browser is busy")
    this.switching = true
    try {
      await Promise.all(this.queues.values().map((queue) => queue.tail))
      await reset()
      this.viewer = null
    } finally {
      this.switching = false
    }
  }
}
