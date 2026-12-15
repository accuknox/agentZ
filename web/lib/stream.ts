export type Page = EventTarget & { readonly hidden: boolean }

// A dropped stream retries quietly. It counts as an outage only once it stays down.
const outageAfterMs = 3000

/**
 * follow yields the events of the streams open returns until signal aborts
 * or its caller stops reading. It opens a new stream whenever the last one
 * ends or fails. Every stream must start with what a reconnect needs to resync.
 * Retries back off from 1s to 10s and start over once a stream delivers.
 * onOutage(true) reports a stream that stayed down for 3s, and onOutage(false)
 * reports its recovery. Generated SSE clients must not retry themselves
 * (sseMaxRetryAttempts: 1) because their backoff never resets.
 *
 * A hidden page holds no stream because browsers share a few connections per
 * host across tabs. Its stream closes and reopens once the page shows again.
 */
export async function* follow<T>(
  signal: AbortSignal,
  open: (signal: AbortSignal) => Promise<AsyncIterable<T>>,
  onOutage: (down: boolean) => void = () => {},
  page: Page = document
): AsyncGenerator<T> {
  let failures = 0
  let outage: ReturnType<typeof setTimeout> | undefined
  let connection = new AbortController()
  try {
    while (!signal.aborted) {
      await shown(page, signal)
      if (signal.aborted) return
      connection = new AbortController()
      const hide = () => {
        if (page.hidden) connection.abort()
      }
      const stop = () => connection.abort()
      page.addEventListener("visibilitychange", hide)
      signal.addEventListener("abort", stop)
      try {
        for await (const event of await open(connection.signal)) {
          failures = 0
          if (outage !== undefined) {
            clearTimeout(outage)
            outage = undefined
            onOutage(false)
          }
          yield event
        }
      } catch {
        // A failed stream retries like one that ended.
      } finally {
        page.removeEventListener("visibilitychange", hide)
        signal.removeEventListener("abort", stop)
      }
      if (signal.aborted) return
      if (connection.signal.aborted) continue
      outage ??= setTimeout(() => onOutage(true), outageAfterMs)
      await new Promise<void>((resolve) => {
        const done = () => {
          clearTimeout(timer)
          signal.removeEventListener("abort", done)
          resolve()
        }
        const timer = setTimeout(done, Math.min(1000 * 1.5 ** failures++, 10_000))
        signal.addEventListener("abort", done)
      })
    }
  } finally {
    clearTimeout(outage)
    // A follower that stops reading leaves no stream open.
    connection.abort()
  }
}

// shown resolves once the page is visible or signal aborts.
function shown(page: Page, signal: AbortSignal) {
  return new Promise<void>((resolve) => {
    const check = () => {
      if (page.hidden && !signal.aborted) return
      page.removeEventListener("visibilitychange", check)
      signal.removeEventListener("abort", check)
      resolve()
    }
    page.addEventListener("visibilitychange", check)
    signal.addEventListener("abort", check)
    check()
  })
}
