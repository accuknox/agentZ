import { spawn, type ChildProcess } from "node:child_process"
import { EventEmitter } from "node:events"
import type { Readable, Writable } from "node:stream"
import type { ProtocolMapping } from "devtools-protocol/types/protocol-mapping"
import { WebSocket } from "ws"

type Commands = ProtocolMapping.Commands
type Events = ProtocolMapping.Events
type Target = Events["Target.targetCreated"][0]["targetInfo"]
type Command = {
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

// The pod shares localhost with untrusted agent code. Keep Chrome on a pipe
// and give each agent-browser daemon a connection scoped to its own page.
export class Chromium extends EventEmitter<Events & { closed: [] }> {
  private readonly child
  private readonly exited: Promise<void>
  private readonly pipe: Writable
  private sequence = 0
  private readonly replies = new Map<number, (reply: Reply) => void>()
  private readonly pages = new Map<string, Page>()
  private readonly routes = new Map<string, WebSocket>()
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
      ready.setEncoding("utf8").once("data", (line: string) => resolve(line.trim()))
    }).finally(() => ready.destroy())
    return new Chromium(directory, display, number)
  }

  private constructor(directory: string, display: ChildProcess, number: string) {
    super()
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
        env: { HOME: "/tmp", PATH: process.env.PATH, DISPLAY: ":" + number },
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
        this.receive(JSON.parse(text), text)
        start = end + 1
      }
      partial += chunk.slice(start)
    })
    this.pipe.on("error", () => this.child.kill())
    this.child.once("error", (error) => console.error("Chromium startup failed", error))
    this.exited = new Promise((resolve) =>
      this.child.once("close", () => {
        display.kill()
        for (const [id, reply] of this.replies) reply({ id, error: { message: "Chromium exited" } })
        this.replies.clear()
        this.emit("closed")
        resolve()
      })
    )
    this.on("Target.detachedFromTarget", ({ sessionId }) => {
      this.pages.delete(sessionId)
      this.routes.delete(sessionId)
    })
    this.on("Target.targetCreated", ({ targetInfo }) =>
      this.targets.set(targetInfo.targetId, targetInfo)
    )
    this.on("Target.targetInfoChanged", ({ targetInfo }) =>
      this.targets.set(targetInfo.targetId, targetInfo)
    )
    this.on("Target.targetDestroyed", ({ targetId }) => this.targets.delete(targetId))
  }

  private receive(message: Notification | Reply, text: string) {
    if ("id" in message) {
      this.replies.get(message.id)?.(message)
      this.replies.delete(message.id)
      return
    }
    const { sessionId, method, params } = message
    const emitter: EventEmitter | undefined = sessionId ? this.pages.get(sessionId) : this
    emitter?.emit(method, params)
    if (!sessionId) return
    const socket = this.routes.get(sessionId)
    if (!socket) return
    if (method === "Target.attachedToTarget") this.routes.set(params.sessionId, socket)
    if (method === "Target.detachedFromTarget") this.routes.delete(params.sessionId)
    if (socket.readyState === WebSocket.OPEN) socket.send(text)
  }

  private request(message: object, reply: (response: Reply) => void) {
    const id = ++this.sequence
    if (this.pipe.destroyed) return reply({ id, error: { message: "Chromium exited" } })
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
      this.request({ sessionId, method, params }, ({ result, error }) =>
        error ? reject(new Error(error.message)) : resolve(result as Commands[M]["returnType"])
      )
    )
  }

  connect(
    socket: WebSocket,
    targetId: string,
    onInput: (x: number, y: number, click: boolean) => void
  ) {
    const respond = (message: Reply) => {
      if (socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify(message))
    }
    socket.on("message", (raw) => {
      const command: Command = JSON.parse(raw.toString())
      const { id, method, params, sessionId } = command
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
      if (method === "Input.dispatchMouseEvent")
        onInput(params.x, params.y, params.type === "mousePressed")
      this.request(command, (reply) => {
        if (method === "Target.attachToTarget" && reply.result) {
          const attached = reply.result as Commands["Target.attachToTarget"]["returnType"]
          this.routes.set(attached.sessionId, socket)
        }
        respond({ ...reply, id })
      })
    })
    socket.once("close", () => {
      for (const [sessionId, owner] of this.routes)
        if (owner === socket) {
          this.routes.delete(sessionId)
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

export class Page extends EventEmitter<Events & { closed: [] }> {
  constructor(
    readonly chrome: Chromium,
    readonly sessionId: string
  ) {
    super()
  }
  send<M extends keyof Commands>(method: M, ...[params]: Commands[M]["paramsType"]) {
    return this.chrome.call(this.sessionId, method, params)
  }
}
