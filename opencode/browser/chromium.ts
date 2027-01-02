import { spawn, type ChildProcess } from "node:child_process"
import { createInterface } from "node:readline"
import { EventEmitter } from "node:events"
import type { Readable, Writable } from "node:stream"
import type { ProtocolMapping } from "devtools-protocol/types/protocol-mapping"
import { WebSocket } from "ws"

type Commands = ProtocolMapping.Commands
type Events = ProtocolMapping.Events
type Target = Events["Target.targetCreated"][0]["targetInfo"]
export type Command = {
  [M in keyof Commands]: { method: M; params: Commands[M]["paramsType"][0] }
}[keyof Commands] & { id: number; sessionId?: string }
type Notification = {
  [M in keyof Events]: { method: M; params: Events[M][0] }
}[keyof Events] & { sessionId?: string }
type Reply = {
  id: number
  sessionId?: string
  result?: unknown
  error?: { message: string }
}

/** Fails when a page is too busy to reply. */
export function answerWithin<T>(reply: Promise<T>, ms = 3000) {
  const timeout = Promise.withResolvers<never>()
  const error = new Error("The page is not responding. Wait for it to load, then try again.")
  const timer = setTimeout(timeout.reject, ms, error)
  return Promise.race([reply, timeout.promise]).finally(() => clearTimeout(timer))
}

const replyStart = '{"id":'
const exited = (id: number) => JSON.stringify({ id, error: { message: "Chromium exited" } })

// Both X11 selections are shared across conversations. Paste from the viewer
// arrives separately as Input.insertText and never reads the display clipboard.
function pastesFromDisplay({ method, params }: Command) {
  if (method === "Input.dispatchMouseEvent") return params.button === "middle"
  if (method !== "Input.dispatchKeyEvent") return false
  const modifiers = params.modifiers ?? 0
  if (params.key === "Insert" || params.windowsVirtualKeyCode === 45) return !!(modifiers & 8)
  if (params.key?.toLowerCase() === "v" || params.windowsVirtualKeyCode === 86)
    return !!(modifiers & 2)
  return params.key === "Paste" || params.commands?.includes("Paste")
}

// The pod shares localhost with untrusted agent code. Keep Chrome on a pipe
// and give each agent-browser daemon a connection scoped to its own page.
export class Chromium extends EventEmitter<Events & { closed: [] }> {
  private readonly child
  readonly display: string
  private readonly exited: Promise<void>
  private readonly pipe: Writable
  private sequence = 0
  private readonly replies = new Map<number, (text: string) => void>()
  private readonly pages = new Map<string, Page>()
  private readonly routes = new Map<string, WebSocket>()
  private readonly attached = new Map<string, string>()
  readonly targets = new Map<string, Target>()

  // Start Xvfb separately so only Chromium holds the DevTools pipe and its
  // exit always closes it.
  static async launch(directory: string) {
    const display = spawn(
      "/usr/bin/Xvfb",
      ["-displayfd", "3", "-screen", "0", "1280x900x24", "-nolisten", "tcp", "-nolisten", "local"],
      { stdio: ["ignore", "ignore", "ignore", "pipe"] }
    )
    const ready = display.stdio[3] as Readable
    const number = await new Promise<string>((resolve, reject) => {
      display.once("error", reject)
      display.once("exit", () => reject(new Error("Xvfb exited")))
      // Xvfb writes the number and newline separately. Closing early kills the display.
      createInterface({ input: ready }).once("line", resolve)
    }).finally(() => ready.destroy())
    return new Chromium(directory, display, number)
  }

  private constructor(directory: string, display: ChildProcess, number: string) {
    super()
    this.display = ":" + number
    this.child = spawn(
      "/usr/lib/chromium/chromium",
      [
        "--remote-debugging-pipe",
        // Cloudflare rejects clearances from clients advertising navigator.webdriver.
        "--disable-blink-features=AutomationControlled",
        // Render WebGL on the CPU because the pod has no GPU.
        "--enable-unsafe-swiftshader",
        "--no-first-run",
        "--disable-background-networking",
        "--disable-backgrounding-occluded-windows",
        "--disable-renderer-backgrounding",
        "--disable-popup-blocking",
        "--disable-sync",
        "--disable-smooth-scrolling",
        "--password-store=basic",
        "--window-size=1280,800",
        "--no-startup-window",
        "--user-data-dir=" + directory,
      ],
      {
        stdio: ["ignore", "ignore", "ignore", "pipe", "pipe"],
        // Without a UTF-8 character set Chromium drops upload paths that are not ASCII.
        env: { HOME: "/tmp", PATH: process.env.PATH, DISPLAY: this.display, LC_CTYPE: "C.UTF-8" },
      }
    )
    display.once("exit", () => this.child.kill("SIGKILL"))
    this.pipe = this.child.stdio[3] as Writable
    const output = this.child.stdio[4] as Readable
    let partial = ""
    output.setEncoding("utf8").on("data", (chunk: string) => {
      let start = 0
      for (let end = chunk.indexOf("\0"); end !== -1; end = chunk.indexOf("\0", start)) {
        const text = partial + chunk.slice(start, end)
        partial = ""
        this.receive(text)
        start = end + 1
      }
      partial += chunk.slice(start)
    })
    this.pipe.on("error", () => this.child.kill())
    this.child.once("error", (error) => console.error("Chromium startup failed", error))
    this.exited = new Promise((resolve) =>
      this.child.once("close", () => {
        for (const [id, reply] of this.replies) reply(exited(id))
        this.replies.clear()
        const finish = () => {
          this.emit("closed")
          resolve()
        }
        // An exiting Xvfb deletes its socket, even if a replacement already reused the path.
        if (display.exitCode !== null || display.signalCode !== null) return finish()
        display.once("exit", finish)
        display.kill()
      })
    )
    this.on("Target.detachedFromTarget", ({ sessionId }) => {
      this.pages.delete(sessionId)
      this.forget(sessionId)
    })
    this.on("Target.targetCreated", ({ targetInfo }) =>
      this.targets.set(targetInfo.targetId, targetInfo)
    )
    this.on("Target.targetInfoChanged", ({ targetInfo }) =>
      this.targets.set(targetInfo.targetId, targetInfo)
    )
    this.on("Target.targetDestroyed", ({ targetId }) => this.targets.delete(targetId))
  }

  private receive(text: string) {
    // Replies can hold megabytes. Parsing one meant for a driver would stall every live view.
    if (text.startsWith(replyStart)) {
      const id = parseInt(text.slice(replyStart.length), 10)
      this.replies.get(id)?.(text)
      this.replies.delete(id)
      return
    }
    const { sessionId, method, params }: Notification = JSON.parse(text)
    const emitter: EventEmitter | undefined = sessionId ? this.pages.get(sessionId) : this
    emitter?.emit(method, params)
    if (!sessionId) return
    const socket = this.routes.get(sessionId)
    if (!socket) return
    if (method === "Target.attachedToTarget") {
      this.routes.set(params.sessionId, socket)
      this.attached.set(params.sessionId, text)
    }
    if (method === "Target.detachedFromTarget") this.forget(params.sessionId)
    if (socket.readyState === WebSocket.OPEN) socket.send(text)
  }

  private forget(sessionId: string) {
    this.routes.delete(sessionId)
    this.attached.delete(sessionId)
  }

  // agent-browser misses the iframes and workers a page already had, because
  // Chromium reports them while it is still launching.
  replayAttached(socket: WebSocket) {
    for (const [sessionId, text] of this.attached)
      if (this.routes.get(sessionId) === socket) socket.send(text)
  }

  private request(message: object, reply: (text: string) => void) {
    const id = ++this.sequence
    if (this.pipe.destroyed) return reply(exited(id))
    this.replies.set(id, reply)
    this.pipe.write(JSON.stringify({ ...message, id }) + "\0")
  }

  async attach(targetId: string) {
    const { sessionId } = await this.send("Target.attachToTarget", { targetId, flatten: true })
    const page = new Page(this, sessionId)
    this.pages.set(sessionId, page)
    page.once("closed", () => this.pages.delete(sessionId))
    return page
  }

  send<M extends keyof Commands>(
    method: M,
    ...[params]: Commands[M]["paramsType"]
  ): Promise<Commands[M]["returnType"]> {
    return this.call(undefined, method, params)
  }

  call<M extends keyof Commands>(
    sessionId: string | undefined,
    method: M,
    params?: Commands[M]["paramsType"][0]
  ): Promise<Commands[M]["returnType"]> {
    return new Promise((resolve, reject) =>
      this.request({ sessionId, method, params }, (text) => {
        const { result, error }: Reply = JSON.parse(text)
        if (error) reject(new Error(error.message))
        else resolve(result as Commands[M]["returnType"])
      })
    )
  }

  connect(
    socket: WebSocket,
    targetId: string,
    onInput: (command: Command, handled: Promise<void>) => void
  ) {
    const send = (text: string) => {
      if (socket.readyState === WebSocket.OPEN) socket.send(text)
    }
    const respond = (message: Reply) => send(JSON.stringify(message))
    socket.on("message", (raw) => {
      const command: Command = JSON.parse(raw.toString())
      const { id, method, params, sessionId } = command
      const forward = (text: string) => send(replyStart + id + text.slice(text.indexOf(",")))
      const fail = () => respond({ id, sessionId, error: { message: "Target unavailable" } })
      if (sessionId && this.routes.get(sessionId) !== socket) return fail()
      if (method === "Target.getTargets") {
        const target = this.targets.get(targetId)
        if (!target) return fail()
        return respond({ id, result: { targetInfos: [target] } })
      }
      if (
        !sessionId &&
        [
          "Target.setDiscoverTargets",
          "Target.setAutoAttach",
          "Browser.setDownloadBehavior",
        ].includes(method)
      )
        return respond({ id, result: {} })
      if (method === "Target.attachToTarget" && params.targetId !== targetId) return fail()
      if (method === "Target.createTarget" || method === "Browser.close") return fail()
      if (pastesFromDisplay(command))
        return respond({
          id,
          sessionId,
          error: { message: "Use text input instead of the shared clipboard." },
        })
      const { promise: handled, resolve } = Promise.withResolvers<void>()
      if (method.startsWith("Input.")) onInput(command, handled)
      this.request(command, (text) => {
        resolve()
        if (method === "Target.attachToTarget") {
          const { result } = JSON.parse(text)
          if (result) this.routes.set(result.sessionId, socket)
        }
        forward(text)
      })
    })
    socket.once("close", () => {
      for (const [sessionId, owner] of this.routes)
        if (owner === socket) {
          this.forget(sessionId)
          void this.send("Target.detachFromTarget", { sessionId }).catch(() => {})
        }
    })
  }

  async close() {
    if (this.pipe.destroyed) return this.exited
    const kill = setTimeout(() => this.child.kill("SIGKILL"), 5000)
    void this.send("Browser.close").catch(() => {})
    await this.exited
    clearTimeout(kill)
  }
}

export type Viewport = { width: number; height: number; deviceScaleFactor: number }

export class Page extends EventEmitter<Events & { closed: [] }> {
  constructor(
    readonly chrome: Chromium,
    readonly sessionId: string
  ) {
    super()
  }

  /** Lays the page out in CSS pixels, in a window that holds every physical one. */
  async resize(targetId: string, { width, height, deviceScaleFactor }: Viewport) {
    const size = {
      width: Math.round(width * deviceScaleFactor),
      height: Math.round(height * deviceScaleFactor),
    }
    const { windowId } = await this.chrome.send("Browser.getWindowForTarget", { targetId })
    await Promise.all([
      this.send("Emulation.setVisibleSize", size),
      this.send("Emulation.setDeviceMetricsOverride", {
        width,
        height,
        deviceScaleFactor,
        scale: deviceScaleFactor,
        dontSetVisibleSize: true,
        mobile: false,
      }),
      this.chrome.send("Browser.setContentsSize", { windowId, ...size }),
    ])
  }

  send<M extends keyof Commands>(method: M, ...[params]: Commands[M]["paramsType"]) {
    return this.chrome.call(this.sessionId, method, params)
  }
}
