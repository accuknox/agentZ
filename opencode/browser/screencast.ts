import type { Protocol } from "devtools-protocol"
import type { Chromium, Page, Viewport } from "./chromium"
import type { Link } from "./link"

// Share is the size of a frame compared with the first level.
const levels = [
  { quality: 85, scale: 1, share: 1 },
  { quality: 60, scale: 1, share: 0.65 },
  { quality: 60, scale: 0.75, share: 0.4 },
  { quality: 50, scale: 0.5, share: 0.17 },
]
// Milliseconds a moving frame may occupy the connection, and the margin to sharpen again.
const frameTime = 33
const spareTime = 20
// A page that has not changed for this long is shown without compression loss.
const stillAfter = 180
const stillTime = 300
// Chromium can still deliver the previous size for a moment after a resize.
const resizeTime = 500

/** Shows one page to one viewer, as fast and as sharp as that viewer's connection allows. */
export class Screencast {
  private page?: Page
  private closed = false
  private level = 0
  private average = 0
  private latest = ""
  private held?: Buffer
  private captures: number[] = []
  private next = 0
  private resized = -resizeTime
  private timer?: NodeJS.Timeout
  private still?: NodeJS.Timeout

  constructor(
    private readonly chrome: Chromium,
    private readonly targetId: string,
    private viewport: Viewport,
    public fps: number,
    private readonly link: Link,
    private readonly deliver: (frame: Buffer) => void
  ) {}

  async start() {
    const page = await this.chrome.attach(this.targetId)
    if (this.closed) return this.detach(page)
    this.page = page
    page.on("Page.screencastFrame", (frame) => this.receive(frame))
    await this.capture()
  }

  async resize(viewport: Viewport) {
    this.viewport = viewport
    this.resized = performance.now()
    await this.capture()
  }

  close() {
    this.closed = true
    clearTimeout(this.timer)
    clearTimeout(this.still)
    if (this.page) this.detach(this.page)
  }

  /** Call after the viewer acknowledged a frame on the link. */
  advance() {
    this.adapt()
    this.flush()
  }

  private detach({ sessionId }: Page) {
    void this.chrome.send("Target.detachFromTarget", { sessionId }).catch(() => {})
  }

  private async capture() {
    const { quality, scale } = levels[this.level]
    const { width, height, deviceScaleFactor } = this.viewport
    const size = (length: number) => Math.round(length * deviceScaleFactor * scale)
    this.latest = ""
    // Chromium refuses to start over. Sending both at once keeps overlapping changes in order.
    void this.page?.send("Page.stopScreencast").catch(() => {})
    await this.page?.send("Page.startScreencast", {
      format: "jpeg",
      quality,
      maxWidth: size(width),
      maxHeight: size(height),
    })
  }

  private receive({ data, metadata, sessionId }: Protocol.Page.ScreencastFrameEvent) {
    if (this.closed) return
    this.captures.push(sessionId)
    const { width, height } = this.viewport
    const shape = metadata.deviceWidth / metadata.deviceHeight
    const outdated = Math.abs(shape - width / height) > 0.01
    if (outdated && performance.now() - this.resized < resizeTime) return this.resume()
    // A screenshot repaints the page, which reports the same picture again.
    if (data === this.latest) return this.held ? undefined : this.resume()
    this.latest = data
    this.held = Buffer.from(data, "base64")
    this.average = this.average ? this.average * 0.8 + this.held.length * 0.2 : this.held.length
    clearTimeout(this.still)
    this.still = setTimeout(() => void this.sharpen().catch(() => {}), stillAfter)
    this.flush()
  }

  /** Lets Chromium capture again. It stops by itself once a few frames are unanswered. */
  private resume() {
    for (const sessionId of this.captures.splice(0))
      void this.page?.send("Page.screencastFrameAck", { sessionId }).catch(() => {})
  }

  private flush() {
    clearTimeout(this.timer)
    if (!this.held || this.closed) return
    const now = performance.now()
    const wait = Math.max(this.link.delay(now), this.next - now)
    if (wait > 0) {
      if (Number.isFinite(wait)) this.timer = setTimeout(() => this.flush(), wait)
      return
    }
    this.next = now + 1000 / this.fps - 4
    this.link.send(this.held.length, now)
    this.deliver(this.held)
    this.held = undefined
    this.resume()
  }

  private adapt() {
    const { rate } = this.link
    if (!rate || !this.average) return
    const full = this.average / levels[this.level].share / rate
    const fits = (limit: number) => {
      const level = levels.findIndex(({ share }) => full * share <= limit)
      return level < 0 ? levels.length - 1 : level
    }
    const level = Math.max(fits(frameTime), Math.min(this.level, fits(spareTime)))
    if (level === this.level) return
    this.average *= levels[level].share / levels[this.level].share
    this.level = level
    void this.capture().catch(() => {})
  }

  /** Replaces the last moving frame, and catches any change Chromium skipped while it waited. */
  private async sharpen() {
    const shown = this.latest
    const shoot = async (format: "png" | "jpeg") => {
      const shot = await this.page?.send("Page.captureScreenshot", {
        format,
        quality: format === "jpeg" ? 90 : undefined,
        optimizeForSpeed: true,
      })
      if (shot && !this.closed && this.latest === shown) return Buffer.from(shot.data, "base64")
    }
    let frame = await shoot("png")
    if (frame && frame.length > this.link.rate * stillTime) frame = await shoot("jpeg")
    if (!frame) return
    this.held = frame
    this.flush()
  }
}
