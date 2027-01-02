import { WebSocket, type RawData } from "ws"
import type { BrowserInput } from "../config/lib/gateway/client/types.gen"
import { zBrowserInput } from "../config/lib/gateway/client/zod.gen"
import { answerWithin } from "./chromium"
import { inPage } from "./fields"
import { viewerDisconnected } from "./handoff"
import { dispatchInput, resetInput } from "./input"
import { Link } from "./link"
import { readSelection } from "./page-scripts"
import { Screencast } from "./screencast"
import { canView, result, state, type Tab, type Viewer } from "./tabs"

/** One window's live view of a tab, and what its person does there while in control. */
class LiveView implements Viewer {
  screencast?: Screencast
  pointer?: boolean
  private fps = 60
  private readonly link = new Link()
  private previous = ""
  private published = 0
  private heard = Date.now()
  private pinged = 0
  private copying?: Promise<void>
  private readonly status: NodeJS.Timeout

  constructor(
    private readonly tab: Tab,
    private readonly viewer: string,
    readonly socket: WebSocket
  ) {
    socket.on("pong", () => {
      this.heard = Date.now()
      this.link.measure(performance.now() - this.pinged)
    })
    socket.on("message", (data) => void this.receive(data).catch((error) => this.report(error)))
    socket.on("close", () => this.leave())
    this.status = setInterval(() => {
      // A lost network can leave the socket open and its viewer in control.
      if (Date.now() - this.heard > 15000) return socket.terminate()
      this.ping()
      this.publish()
    }, 4000)
  }

  ping() {
    this.pinged = performance.now()
    this.socket.ping()
  }

  publish() {
    if (this.socket.readyState !== WebSocket.OPEN) return
    const { tab, viewer } = this
    const canOperate = this.updateVisibility() && tab.control.ready(viewer)
    if (!canOperate) this.pointer = undefined
    const { tabs, downloads } = result(tab.session, tab.caller, viewer)
    const message = JSON.stringify({
      type: "state",
      state: state(tab, viewer),
      tabs,
      downloads,
      canOperate,
    })
    // Static pages still need traffic so viewers can detect a broken link.
    if (message === this.previous && Date.now() - this.published < 3500) return
    this.previous = message
    this.published = Date.now()
    this.socket.send(message)
  }

  private updateVisibility() {
    const visible = canView(this.tab, this.viewer)
    if (!visible || this.fps === 0) this.unwatch()
    else if (!this.screencast) this.watch()
    return visible
  }

  private watch() {
    const { cdp, id, width, height, deviceScaleFactor } = this.tab
    const screencast = new Screencast(
      cdp.chrome,
      id,
      { width, height, deviceScaleFactor },
      this.fps,
      this.link,
      (frame) => {
        if (this.socket.readyState !== WebSocket.OPEN || !this.updateVisibility()) return
        if (this.screencast === screencast) this.socket.send(frame)
      }
    )
    this.screencast = screencast
    // A popup shares its opener's window, and only the window's selected tab renders.
    void cdp.send("Page.bringToFront").catch(() => {})
    // The next status tick tries again.
    void screencast.start().catch(() => {
      if (this.screencast === screencast) this.unwatch()
    })
  }

  private unwatch() {
    this.screencast?.close()
    this.screencast = undefined
  }

  private async receive(data: RawData) {
    const { tab, viewer } = this
    if (tab.viewers.get(viewer) !== this) return
    const input = zBrowserInput.parse(JSON.parse(data.toString()))
    if (input.type === "ack") {
      this.link.acknowledge(performance.now())
      this.screencast?.advance()
      return
    }
    if (input.type === "view") {
      this.fps = input.fps ?? 60
      if (this.screencast) this.screencast.fps = this.fps
      this.updateVisibility()
      return
    }
    while (this.copying) await this.copying.catch(() => {})
    if (tab.dialog || tab.control.viewer !== viewer || !tab.control.ready(viewer)) return
    tab.used = Date.now()
    await this.operate(input)
  }

  private async operate(input: BrowserInput) {
    const { tab } = this
    switch (input.type) {
      case "copy":
        // A quick cut must not remove the selection before it is read.
        this.copying = this.copySelection().finally(() => (this.copying = undefined))
        return this.copying
      case "resetInput":
        return resetInput(tab)
      default: {
        const { x, y } = input
        dispatchInput(tab, {
          ...input,
          x: x && x * tab.deviceScaleFactor,
          y: y && y * tab.deviceScaleFactor,
        })
      }
    }
  }

  private async copySelection() {
    await answerWithin(this.tab.inputHandled)
    const { result } = await answerWithin(
      this.tab.cdp.send("Runtime.evaluate", { expression: inPage(readSelection) })
    )
    this.socket.send(JSON.stringify({ type: "clipboard", text: result.value }))
  }

  private report(error: unknown) {
    if (this.socket.readyState !== WebSocket.OPEN) return
    const message = error instanceof Error ? error.message : "Input failed"
    this.socket.send(JSON.stringify({ type: "error", message }))
  }

  private leave() {
    this.unwatch()
    clearInterval(this.status)
    const { tab, viewer } = this
    if (tab.viewers.get(viewer) !== this) return
    tab.viewers.delete(viewer)
    viewerDisconnected(tab, viewer)
  }
}

export function connectViewer(tab: Tab, viewer: string, socket: WebSocket) {
  socket.on("error", () => socket.terminate())
  if (tab.closed) return socket.close(4404, "Tab closed")
  const replaced = tab.viewers.get(viewer)
  const view = new LiveView(tab, viewer, socket)
  tab.viewers.set(viewer, view)
  if (replaced) {
    replaced.socket.close(4409, "Viewer reconnected")
    if (tab.control.viewer === viewer)
      void tab.control.run(viewer, () => resetInput(tab), tab.id).catch(() => {})
  }
  view.ping()
  view.publish()
}
