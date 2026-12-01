// A dropped stream retries quietly; it counts as an outage only once it stays down.
const outageAfterMs = 3000

/**
 * follow yields the events of the streams open returns until signal aborts,
 * opening a new one whenever the last ends or fails. Every stream must start
 * with what a reconnect needs to resync. Retries back off from 1s to 10s and
 * start over once a stream delivers. onOutage(true) reports a stream that
 * stayed down for 3s; onOutage(false) its recovery. Generated SSE clients
 * must not retry themselves (sseMaxRetryAttempts: 1): their backoff never resets.
 */
export async function* follow<T>(
  signal: AbortSignal,
  open: () => Promise<AsyncIterable<T>>,
  onOutage: (down: boolean) => void = () => {}
): AsyncGenerator<T> {
  let failures = 0
  let outage: ReturnType<typeof setTimeout> | undefined
  try {
    while (!signal.aborted) {
      try {
        for await (const event of await open()) {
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
      }
      if (signal.aborted) return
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
  }
}
