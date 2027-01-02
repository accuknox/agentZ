// How much queued video a viewer may have to wait through before the next frame.
const maxBacklog = 30
// Nothing acknowledged for this long means the viewer stalled, however fast it was before.
const stall = 500

/**
 * Estimates when a viewer's connection will have delivered everything sent to it.
 * Waiting for each acknowledgment instead would cut the frame rate as distance grows.
 * Times are in milliseconds.
 */
export class Link {
  private roundTrip?: number
  private bytes = 0
  private busy = 0
  private drained = 0
  private acknowledged = 0
  private readonly sent: { at: number; bytes: number }[] = []

  /** Bytes per millisecond, or 0 until a frame was acknowledged. */
  get rate() {
    return this.busy && this.bytes / this.busy
  }

  measure(roundTrip: number) {
    // Queueing only ever adds delay, so trust lower readings and follow higher ones slowly.
    const known = this.roundTrip ?? roundTrip
    this.roundTrip = Math.min(roundTrip, known + (roundTrip - known) * 0.1)
  }

  send(bytes: number, now: number) {
    this.sent.push({ at: now, bytes })
    this.drained = Math.max(this.drained, now) + bytes / this.rate
  }

  acknowledge(now: number) {
    const frame = this.sent.shift()
    if (!frame) return
    const arrived = now - Math.min(this.roundTrip ?? 0, now - frame.at)
    // Small frames say little about speed, so recent frames count by their size.
    this.bytes = this.bytes * 0.8 + frame.bytes
    this.busy = this.busy * 0.8 + Math.max(1, arrived - Math.max(this.acknowledged, frame.at))
    this.acknowledged = arrived
    const queued = this.sent.reduce((total, { bytes }) => total + bytes, 0)
    this.drained = Math.min(this.drained, now + queued / this.rate)
  }

  /** How long to hold the next frame. Infinity waits for an acknowledgment. */
  delay(now: number) {
    const [oldest] = this.sent
    if (!oldest) return 0
    if (now - oldest.at > stall + 2 * (this.roundTrip ?? 0)) return Infinity
    return Math.max(0, this.drained - now - maxBacklog)
  }
}
