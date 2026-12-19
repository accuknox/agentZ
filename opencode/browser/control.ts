// Agent mutations are ordered per tab. Human input shares one queue across tabs.
const humanInput = "human"

export class Control {
  generation = 0
  viewer: string | null = null
  private readonly queues = new Map<string, { tail: Promise<void>; revision: number }>()
  private switching = false

  ready(viewer: string) {
    return !this.switching && (this.viewer === viewer || (!this.viewer && !this.queues.size))
  }

  interrupt(tab: string) {
    const queue = this.queues.get(this.viewer ? humanInput : tab)
    if (queue) queue.revision++
  }

  run<T>(
    viewer: string | null,
    action: () => Promise<T>,
    deadline = Infinity,
    tab = ""
  ): Promise<T> {
    if (viewer !== this.viewer || this.switching)
      return Promise.reject(
        new Error("Browser paused for human input. Wait for Done, then inspect the page.")
      )
    const key = viewer ? humanInput : tab
    const queue = this.queues.get(key) ?? { tail: Promise.resolve(), revision: 0 }
    this.queues.set(key, queue)
    const revision = queue.revision
    const result = queue.tail
      .then(() => {
        if (revision !== queue.revision)
          throw new Error("Previous action interrupted. Inspect the page before retrying.")
        if (Date.now() >= deadline) throw new Error("Browser action expired before it could start")
        return action()
      })
      .finally(() => {
        if (queue.tail === tail) this.queues.delete(key)
      })
    // Do not retain response bodies or let a failed action poison the queue.
    const tail = result.then(
      () => {},
      () => {}
    )
    queue.tail = tail
    return result
  }

  begin(viewer: string) {
    if (!this.ready(viewer)) throw new Error("Browser is busy. Check the page before trying again.")
    if (this.viewer === viewer) return false
    this.viewer = viewer
    this.generation++
    return true
  }

  async release(viewer: string, reset: () => Promise<void>) {
    if (!this.viewer) return
    if (this.viewer !== viewer || this.switching) throw new Error("Browser is busy")
    this.switching = true
    try {
      await this.queues.get(humanInput)?.tail
      await reset()
      this.viewer = null
      this.generation++
    } finally {
      this.switching = false
    }
  }
}
