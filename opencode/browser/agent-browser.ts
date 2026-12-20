import { spawn } from "node:child_process"
import { randomUUID } from "node:crypto"
import { readFile, rm } from "node:fs/promises"
import type { IncomingMessage } from "node:http"
import { connect } from "node:net"
import type { Duplex } from "node:stream"
import { setTimeout as delay } from "node:timers/promises"
import { WebSocket, WebSocketServer } from "ws"
import type { Chromium } from "./chromium"

const connections = new Map<string, (socket: WebSocket) => void>()
const relay = new WebSocketServer({ noServer: true })

export function attachDriver(req: IncomingMessage, socket: Duplex, head: Buffer) {
  const accept = connections.get(req.url ?? "")
  if (!accept || req.headers.origin || req.socket.remoteAddress !== "127.0.0.1") return false
  relay.handleUpgrade(req, socket, head, accept)
  return true
}

export class AgentBrowser {
  private readonly child
  private readonly endpoint = "/devtools/browser/" + randomUUID()
  private readonly directory = "/tmp/browser/" + randomUUID()
  private port = 0
  private readonly ready
  private socket?: WebSocket
  private stopped = false

  constructor(
    chrome: Chromium,
    targetId: string,
    onInput: (x: number, y: number, click: boolean) => void,
    onClose: () => void
  ) {
    this.child = spawn("agent-browser", [], {
      env: {
        PATH: process.env.PATH,
        HOME: this.directory,
        TOKIO_WORKER_THREADS: "2",
        AGENT_BROWSER_DAEMON: "1",
        AGENT_BROWSER_SOCKET_DIR: this.directory,
        AGENT_BROWSER_EXECUTABLE_PATH: "/bin/false",
        AGENT_BROWSER_NO_VERSION_CHECK: "1",
        AGENT_BROWSER_NO_AUTO_DIALOG: "1",
        AGENT_BROWSER_IDLE_TIMEOUT_MS: "0",
      },
      stdio: ["ignore", "ignore", "inherit"],
    })
    this.child.once("error", (error) => console.error("agent-browser startup failed", error))
    this.child.once("close", () => {
      this.stopped = true
      connections.delete(this.endpoint)
      this.socket?.terminate()
      onClose()
      void rm(this.directory, { recursive: true, force: true })
    })
    connections.set(this.endpoint, (socket) => {
      this.socket?.terminate()
      this.socket = socket
      socket.on("error", () => socket.terminate())
      chrome.connect(socket, targetId, onInput)
    })
    this.ready = this.launch()
  }

  private async launch() {
    for (let i = 0; i < 200 && !this.stopped; i++) {
      const port = await readFile(this.directory + "/default.stream", "utf8").catch(() => "")
      if (port) {
        this.port = Number(port)
        await this.send(
          { action: "launch", cdpUrl: "ws://127.0.0.1:4098" + this.endpoint, pinTab: true },
          AbortSignal.timeout(10000)
        )
        return
      }
      await delay(15)
    }
    throw new Error("agent-browser failed to start")
  }

  private async send(request: object, signal?: AbortSignal) {
    const socket = connect({ path: this.directory + "/default.sock", signal })
    try {
      socket.write(JSON.stringify({ id: randomUUID(), ...request }) + "\n")
      socket.setEncoding("utf8")
      let response = ""
      for await (const chunk of socket) {
        response += chunk
        if (response.length > 16 * 1024 * 1024) throw new Error("Browser response exceeds 16 MiB")
        if (response.endsWith("\n")) {
          const { success, data, error } = JSON.parse(response)
          if (!success)
            throw new Error(
              error.replaceAll(this.endpoint, "[browser]").replaceAll(this.directory, "[browser]")
            )
          return data
        }
      }
      throw new Error("Browser disconnected. Inspect the page before retrying.")
    } finally {
      socket.destroy()
    }
  }

  async run(action: string, params: object = {}, signal?: AbortSignal) {
    signal?.throwIfAborted()
    await this.ready
    signal?.throwIfAborted()
    return this.send({ action, ...params }, signal)
  }

  async view() {
    await this.ready
    const stream = new WebSocket(`ws://127.0.0.1:${this.port}/?pacing=ack&maxFps=30`)
    stream.on("error", () => stream.terminate())
    return stream
  }

  close() {
    if (this.stopped) return
    this.stopped = true
    connections.delete(this.endpoint)
    this.socket?.terminate()
    this.child.kill()
  }
}
