import { spawn } from "node:child_process"
import { Writable } from "node:stream"
import { rm, stat } from "node:fs/promises"
import { createCanvas, Path2D } from "@napi-rs/canvas"
import type { BrowserTab } from "../config/lib/gateway/client/types.gen"

// Use Chromium capture times to smooth out bursts on the DevTools transport.
// The viewer continues to receive every frame immediately.
const fps = 60
const interval = 1000 / fps
const bufferMs = 8 * interval
const limit = 50 * 1024 * 1024
const arrow = new Path2D(
  "M4.037 4.688a.495.495 0 0 1 .651-.651l16 6.5a.5.5 0 0 1-.063.947l-6.124 1.58a2 2 0 0 0-1.438 1.435l-1.579 6.126a.5.5 0 0 1-.947.063z"
)
type Cursor = NonNullable<BrowserTab["cursor"]>
type Point = Pick<Cursor, "x" | "y">
type Frame = { data: Buffer; width: number; height: number; time: number }
type CursorEvent = Cursor & { at: number; animate: boolean }

// IVF carries a timestamp per packet, so holding a static frame costs no
// encoder work. The two inputs share the same 60 Hz clock.
function header(codec: string, width: number, height: number) {
  const data = Buffer.alloc(32)
  data.write("DKIF")
  data.writeUInt16LE(32, 6)
  data.write(codec, 8)
  data.writeUInt16LE(width, 12)
  data.writeUInt16LE(height, 14)
  data.writeUInt32LE(fps, 16)
  data.writeUInt32LE(1, 20)
  return data
}

function packet(stream: Writable, pixels: Buffer, tick: number, wait = true) {
  const data = Buffer.alloc(12)
  data.writeUInt32LE(pixels.length)
  data.writeBigUInt64LE(BigInt(tick), 4)
  stream.write(data)
  if (!wait) {
    stream.write(pixels)
    return
  }
  return new Promise<void>((resolve, reject) => {
    stream.write(pixels, (error) => (error ? reject(error) : resolve()))
  })
}

export class Recording {
  private readonly canvas
  private readonly context
  private readonly encoder
  private readonly closed
  private failure?: Error
  private readonly video: Writable
  private readonly overlay: Writable
  private image?: Frame
  private queue: Frame[] = []
  private start = 0
  private readonly first = Promise.withResolvers<void>()
  private count = 0
  private lastOverlay = 0
  private readonly pixels: Buffer
  private dirty = true
  private pending?: Promise<void>
  private pointer: Point
  private motion?: Point & { dx: number; dy: number; at: number }
  private ring?: Point & { at: number }
  private timer?: NodeJS.Timeout
  private readonly events: CursorEvent[] = []
  private stopping = false

  constructor(
    readonly file: string,
    width: number,
    height: number,
    cursor: Point
  ) {
    this.pointer = cursor
    const scale = Math.min(1, 1920 / Math.max(width, height))
    this.canvas = createCanvas(
      Math.ceil((width * scale) / 2) * 2,
      Math.ceil((height * scale) / 2) * 2
    )
    this.context = this.canvas.getContext("2d")
    this.pixels = Buffer.alloc(this.canvas.width * this.canvas.height * 4)
    const size = this.canvas.width + ":" + this.canvas.height
    const input = (codec: string, fd: number) => [
      "-threads",
      "1",
      "-f",
      "ivf",
      "-c:v",
      codec,
      "-probesize",
      "32",
      "-i",
      "pipe:" + fd,
    ]
    this.encoder = spawn(
      "ffmpeg",
      [
        "-nostdin",
        "-loglevel",
        "error",
        "-thread_queue_size",
        "32",
        ...input("mjpeg", 0),
        ...input("rawvideo", 3),
        "-filter_complex_threads",
        "1",
        "-filter_complex",
        `[0:v]scale=${size}:force_original_aspect_ratio=decrease:force_divisible_by=2,` +
          `pad=${size}:(ow-iw)/2:(oh-ih)/2,setsar=1,format=yuv420p[page];[page][1:v]overlay`,
        "-fps_mode",
        "passthrough",
        "-enc_time_base",
        "1:" + fps,
        "-an",
        "-c:v",
        "libx264",
        "-preset",
        "superfast",
        "-threads",
        "1",
        "-tune",
        "animation",
        "-crf",
        "28.5",
        "-x264-params",
        "bframes=3:ref=2:mbtree=1:subme=0:8x8dct=0:rc-lookahead=8:sync-lookahead=0",
        "-pix_fmt",
        "yuv420p",
        "-movflags",
        "+faststart",
        "-fs",
        String(limit),
        "-f",
        "mp4",
        file,
      ],
      { env: { PATH: process.env.PATH }, stdio: ["pipe", "ignore", "inherit", "pipe"] }
    )
    this.closed = new Promise<number | null>((resolve) => {
      this.encoder.once("close", (code) => {
        if (!this.stopping) this.fail(new Error("Video encoder stopped early or exceeded 50 MiB"))
        resolve(code)
      })
    })
    this.encoder.once("error", () => this.fail(new Error("Could not start the video encoder")))
    const overlay = this.encoder.stdio[3]
    if (!this.encoder.stdin || !(overlay instanceof Writable)) {
      this.discard()
      throw new Error("Could not open video encoder pipes")
    }
    this.video = this.encoder.stdin
    this.overlay = overlay
    for (const stream of [this.video, this.overlay])
      stream.on("error", () =>
        this.fail(new Error("Recording stopped before all frames were saved"))
      )
    this.video.write(header("MJPG", this.canvas.width, this.canvas.height))
    this.overlay.write(header("RGBA", this.canvas.width, this.canvas.height))
  }

  private fail(error: Error) {
    this.failure ??= error
    this.discard()
  }

  discard() {
    this.stopping = true
    this.first.resolve()
    clearInterval(this.timer)
    this.queue = []
    if (this.encoder.exitCode === null && this.encoder.signalCode === null)
      this.encoder.kill("SIGKILL")
    void rm(this.file, { force: true }).catch(() => {})
  }

  frame(data: Buffer, width: number, height: number, timestamp?: number) {
    if (this.stopping) return
    const time = timestamp ? timestamp * 1000 - performance.timeOrigin : performance.now()
    this.queue.push({ data, width, height, time })
    if (this.queue.length > 24) this.queue.shift()
    if (!this.image) this.first.resolve()
  }

  async ready(signal: AbortSignal) {
    const abort = () => this.first.resolve()
    signal.addEventListener("abort", abort, { once: true })
    if (!signal.aborted) await this.first.promise
    signal.removeEventListener("abort", abort)
    signal.throwIfAborted()
    if (this.failure) throw this.failure
    const latest = this.queue.at(-1)
    if (!latest) throw new Error("Recording stopped before the first frame")
    this.image = latest
    this.start = performance.now()
    this.queue = []
    this.timer = setInterval(() => {
      this.pending ??= this.flush().finally(() => {
        this.pending = undefined
      })
    }, interval)
  }

  cursor({ x, y, click }: Cursor, animate: boolean) {
    if (this.stopping) return
    this.events.push({ x, y, at: performance.now(), click, animate })
    if (this.events.length > 128) this.events.shift()
  }

  private move({ x, y, at, click, animate }: CursorEvent) {
    const dx = this.pointer.x - x
    const dy = this.pointer.y - y
    this.motion = animate && (dx || dy) ? { x, y, dx, dy, at } : undefined
    if (!this.motion) this.pointer = { x, y }
    if (click) this.ring = { x, y, at }
    this.dirty = true
  }

  // Prefer the nearest capture, reserving frames for upcoming ticks when
  // Chromium briefly falls behind. Never move a frame more than two ticks ahead.
  private takeFrame(time: number) {
    const available = (until: number) => {
      const n = this.queue.findIndex((frame) => frame.time > until)
      return n < 0 ? this.queue.length : n
    }
    let count = available(time + interval / 2)
    if (!count) return this.queue[0]?.time <= time + 2 * interval ? this.queue.shift() : undefined
    for (let i = 1; i <= 6 && count > 1; i++) {
      const spare = available(time + (i + 0.5) * interval) - i
      if (spare < count && this.queue[count - 2].time >= time - 2 * interval) count--
    }
    return this.queue.splice(0, count).at(-1)
  }

  private async flush(final = false) {
    try {
      const end = performance.now() - (this.timer ? bufferMs : 0)
      while (!this.stopping) {
        const time = this.start + this.count * interval
        if (time > end && !final) return
        if (end - time > 2000)
          return this.fail(new Error("Video encoder cannot keep up with the page"))
        while (this.events.length && (final || this.events[0].at <= time)) {
          this.move(this.events[0])
          this.events.shift()
        }
        if (final && this.motion) {
          this.pointer = this.motion
          this.motion = undefined
        }
        const latest = final ? this.queue.at(-1) : this.takeFrame(time)
        if (latest) {
          if (this.image?.width !== latest.width || this.image.height !== latest.height)
            this.dirty = true
          this.image = latest
        }
        if (!this.image) return
        const changed = final || this.dirty || this.motion || this.ring
        if (changed) {
          this.paint(this.image, time)
          this.dirty = false
        }
        // Keep both ends dense for MP4 decode timestamps with B-frames.
        const boundary = this.count < 3 || (!this.timer && end - time < 2 * interval)
        if (latest || changed || boundary) {
          // FFmpeg holds the last overlay until the next timestamp. Waiting on
          // video alone can deadlock while it waits for the next overlay.
          if (changed || this.count - this.lastOverlay >= 12) {
            this.lastOverlay = this.count
            await Promise.all([
              packet(this.video, this.image.data, this.count),
              packet(this.overlay, this.pixels, this.count),
            ])
          } else packet(this.video, this.image.data, this.count, false)
        }
        this.count++
        if (final) return
      }
    } catch {
      this.fail(new Error("Failed to encode a browser frame"))
    }
  }

  private paint(image: Frame, now: number) {
    const c = this.context
    const scale = Math.min(this.canvas.width / image.width, this.canvas.height / image.height)
    const offsetX = (this.canvas.width - image.width * scale) / 2
    const offsetY = (this.canvas.height - image.height * scale) / 2
    c.clearRect(0, 0, this.canvas.width, this.canvas.height)
    c.save()
    c.translate(offsetX, offsetY)
    c.scale(scale, scale)
    if (this.motion) {
      const { x, y, dx, dy, at } = this.motion
      const t = Math.min(1, Math.max(0, 1 - (now - at) / 120)) ** 2
      this.pointer = { x: x + t * dx, y: y + t * dy }
      if (!t) this.motion = undefined
    }
    if (this.ring) {
      const age = Math.max(0, (now - this.ring.at) / 400)
      if (age >= 1) this.ring = undefined
      else {
        c.beginPath()
        c.arc(this.ring.x, this.ring.y, 8 + 18 * age, 0, 2 * Math.PI)
        c.strokeStyle = "rgba(59,130,246," + 0.9 * (1 - age) + ")"
        c.lineWidth = 3
        c.stroke()
      }
    }
    const { x, y } = this.pointer
    c.translate(x, y)
    c.scale(x > image.width - 18 ? -0.83 : 0.83, y > image.height - 18 ? -0.83 : 0.83)
    c.translate(-4, -4)
    c.lineWidth = 2
    c.lineJoin = "round"
    c.fillStyle = "white"
    c.strokeStyle = "#2563eb"
    c.fill(arrow)
    c.stroke(arrow)
    c.restore()

    // Reading the full canvas creates several megabytes of garbage per move.
    this.pixels.fill(0)
    const copy = (point: Point) => {
      const left = Math.max(0, Math.floor(offsetX + (point.x - 30) * scale))
      const top = Math.max(0, Math.floor(offsetY + (point.y - 30) * scale))
      const side = Math.ceil(60 * scale) + 2
      const width = Math.min(side, this.canvas.width - left)
      const height = Math.min(side, this.canvas.height - top)
      if (width <= 0 || height <= 0) return
      const { data } = c.getImageData(left, top, width, height)
      for (let row = 0; row < height; row++)
        this.pixels.set(
          data.subarray(row * width * 4, (row + 1) * width * 4),
          ((row + top) * this.canvas.width + left) * 4
        )
    }
    copy(this.pointer)
    if (this.ring) copy(this.ring)
  }

  async stop(signal: AbortSignal) {
    clearInterval(this.timer)
    this.timer = undefined
    const abort = () => this.discard()
    signal.addEventListener("abort", abort, { once: true })
    try {
      signal.throwIfAborted()
      await this.pending
      await this.flush()
      await this.flush(true)
      if (this.failure) throw this.failure
      this.stopping = true
      this.video.end()
      this.overlay.end()
      const code = await this.closed
      signal.throwIfAborted()
      if (code !== 0 || this.failure) throw this.failure ?? new Error("Video encoding failed")
      const { size } = await stat(this.file)
      if (!size || size >= limit) throw new Error("Recording exceeds 50 MiB or produced no video")
      return size
    } catch (error) {
      this.discard()
      throw error
    } finally {
      signal.removeEventListener("abort", abort)
    }
  }
}
