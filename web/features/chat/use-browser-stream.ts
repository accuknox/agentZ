import { useEffect, useEffectEvent, useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { wakeAgent, type BrowserResult, type BrowserInput } from "@/lib/gateway/client"
import { zBrowserStreamEvent } from "@/lib/gateway/client/zod.gen"
import { getGatewayBaseURL, getGatewayToken } from "@/lib/gateway/browser-runtime"
import type { browserQueryOptions } from "./browser-query"
import { type BrowserProps } from "./use-browser"

export function useBrowserStream({
  workspaceId,
  agentName,
  key,
  viewer,
  visible,
  tabId,
  endpoint,
}: Pick<BrowserProps, "workspaceId" | "visible" | "agentName"> & {
  key: ReturnType<typeof browserQueryOptions>["queryKey"]
  viewer: string
  tabId?: string
  endpoint: string
}) {
  const queryClient = useQueryClient()

  const [connected, setConnected] = useState(false)
  const [hasFrame, setHasFrame] = useState(false)
  const [streamError, setStreamError] = useState<string>()
  const [reconnect, setReconnect] = useState(0)

  const [control, setControl] = useState(false)

  const socket = useRef<WebSocket>(null)
  const canvas = useRef<HTMLCanvasElement>(null)

  const [lastView, setLastView] = useState({ tabId, visible, reconnect })
  const tabChanged = lastView.tabId !== tabId
  const viewChanged = tabChanged || lastView.visible !== visible || lastView.reconnect !== reconnect
  if (viewChanged) {
    setLastView({ tabId, visible, reconnect })
    setConnected(false)
    setHasFrame(false)
    setControl(false)
    setStreamError(undefined)
  }
  const lastActivity = useRef(0)
  function send(input: BrowserInput) {
    if (socket.current?.readyState !== WebSocket.OPEN) return
    socket.current.send(JSON.stringify(input))
    if (Date.now() - lastActivity.current < 60000) return
    if (
      input.type !== "text" &&
      input.type !== "key" &&
      input.type !== "wheel" &&
      !(input.type === "mouse" && input.action === "down")
    )
      return
    lastActivity.current = Date.now()
    void wakeAgent({
      path: { agentName },
      headers: { "X-AgentZ-Workspace-ID": workspaceId },
    }).catch(() => {})
  }

  const receiveEvent = useEffectEvent((data: string) => {
    const message = zBrowserStreamEvent.parse(JSON.parse(data))
    if (message.type === "error") {
      toast.error(message.message)
      return
    }
    if (message.type === "cursor") {
      canvas.current?.toggleAttribute("data-page-pointer", message.pointer)
      return
    }
    if (!message.canOperate) canvas.current?.removeAttribute("data-page-pointer")
    queryClient.setQueryData<BrowserResult>(key, (previous) => {
      if (!previous) return previous
      return {
        ...previous,
        tabs: previous.tabs.map((item) =>
          item.id === message.state.id
            ? { ...message.state, ownedByCaller: item.ownedByCaller }
            : item
        ),
      }
    })
    setControl(message.canOperate)
    return message
  })

  const refreshTabs = useEffectEvent(() =>
    queryClient.invalidateQueries({ queryKey: key, exact: true })
  )

  useEffect(() => {
    if (!visible || !tabId) return
    const pageCanvas = canvas.current
    const abort = new AbortController()
    let ws: WebSocket | undefined
    let retry: ReturnType<typeof setTimeout> | undefined
    let watchdog: ReturnType<typeof setInterval> | undefined
    let stopSizing: (() => void) | undefined
    let attempts = 0
    let maxSize = 1440
    function scheduleRetry() {
      if (abort.signal.aborted) return
      clearTimeout(retry)
      const delay = Math.min(250 * 2 ** attempts++, 10000)
      retry = setTimeout(() => void connect(), delay * (0.8 + Math.random() * 0.4))
    }
    async function connect() {
      try {
        const [base, token] = await Promise.all([getGatewayBaseURL(), getGatewayToken(workspaceId)])
        if (abort.signal.aborted) return
        const url = new URL(endpoint, base)
        url.protocol = url.protocol === "https:" ? "wss:" : "ws:"
        const params = new URLSearchParams({ tabId: tabId ?? "", viewer })
        let size = captureSize(canvas.current, maxSize)
        if (size) {
          params.set("captureWidth", String(size.captureWidth))
          params.set("captureHeight", String(size.captureHeight))
        }
        url.search = params.toString()
        const connection = new WebSocket(url, ["agentz.pty", `agentz.bearer.${token}`])
        ws = connection
        socket.current = ws
        const started = Date.now()
        let lastMessage = started
        let lastState = ""
        let rendered = false
        let decoding = false
        let pending: Blob | undefined
        let discarded = 0
        const ack = JSON.stringify({ type: "ack" })
        const isCurrent = () =>
          socket.current === connection && connection.readyState === WebSocket.OPEN

        async function drawFrames() {
          decoding = true
          try {
            while (isCurrent() && pending) {
              const frame = pending
              pending = undefined
              const image = await createImageBitmap(frame)
              try {
                if (!isCurrent()) return
                const target = canvas.current
                if (!target) return
                if (target.width !== image.width) target.width = image.width
                if (target.height !== image.height) target.height = image.height
                const renderer = target.getContext("bitmaprenderer")
                if (renderer) renderer.transferFromImageBitmap(image)
                else {
                  const context = target.getContext("2d")
                  if (!context) throw new Error("Browser canvas is unavailable")
                  context.drawImage(image, 0, 0)
                }
              } finally {
                image.close()
              }
              if (!rendered) {
                rendered = true
                setHasFrame(true)
                setStreamError(undefined)
              }
              // Ack in delivery order. The worker uses the credits to bound
              // bytes in flight, including frames we skipped during decode.
              const consumed = 1 + discarded
              discarded = 0
              for (let i = 0; i < consumed; i++) connection.send(ack)
            }
          } catch {
            // Reconnect to request a fresh frame even if the page is static.
            if (isCurrent()) connection.close()
          } finally {
            decoding = false
          }
        }
        // State heartbeats distinguish a static page from a silent connection.
        // Receiving bytes alone does not mean the first frame was displayed.
        watchdog = setInterval(() => {
          if (Date.now() - (rendered ? lastMessage : started) < 10000) return
          // A broken link may never finish the WebSocket close handshake.
          // Replacing the effect reconnects without waiting for onclose.
          setReconnect((value) => value + 1)
        }, 2000)
        ws.onopen = () => {
          if (connection === socket.current) setConnected(true)
        }
        ws.onmessage = (event: MessageEvent<string | Blob>) => {
          if (!isCurrent()) return
          lastMessage = Date.now()
          if (typeof event.data === "string") {
            if (event.data === lastState) return
            try {
              const message = receiveEvent(event.data)
              if (!message) return
              lastState = event.data
              if (canvas.current && !stopSizing) {
                let settle: ReturnType<typeof setTimeout>
                const observer = new ResizeObserver(() => {
                  clearTimeout(settle)
                  // Keep the same stream and control while docking or resizing.
                  settle = setTimeout(() => {
                    const next = captureSize(canvas.current, maxSize)
                    if (
                      !isCurrent() ||
                      !next ||
                      (next.captureWidth === size?.captureWidth &&
                        next.captureHeight === size.captureHeight)
                    )
                      return
                    size = next
                    const input: BrowserInput = { type: "captureSize", ...next }
                    connection.send(JSON.stringify(input))
                  }, 150)
                })
                observer.observe(canvas.current)
                stopSizing = () => {
                  observer.disconnect()
                  clearTimeout(settle)
                }
              }
            } catch {
              connection.close()
            }
            return
          }
          if (pending) discarded++
          pending = event.data
          if (!decoding) void drawFrames()
        }
        ws.onclose = (event) => {
          if (abort.signal.aborted || connection !== socket.current) return
          clearInterval(watchdog)
          stopSizing?.()
          stopSizing = undefined
          pageCanvas?.removeAttribute("data-page-pointer")
          setConnected(false)
          setControl(false)
          setHasFrame(false)
          if (event.code === 4409) {
            setStreamError("This page is open in another window.")
            return
          }
          void refreshTabs()
          if (event.code === 4404) {
            setStreamError("This tab closed.")
            return
          }
          if (event.code === 4408) maxSize = Math.max(512, Math.floor(maxSize / 2))
          if (rendered && Date.now() - started > 10000) attempts = 0
          setStreamError("Reconnecting…")
          scheduleRetry()
        }
        ws.onerror = () => connection.close()
      } catch (error) {
        if (abort.signal.aborted) return
        setStreamError(error instanceof Error ? error.message : "Browser connection failed")
        scheduleRetry()
      }
    }
    void connect()
    return () => {
      abort.abort()
      clearTimeout(retry)
      clearInterval(watchdog)
      stopSizing?.()
      pageCanvas?.removeAttribute("data-page-pointer")
      socket.current = null
      ws?.close()
    }
  }, [visible, tabId, viewer, endpoint, workspaceId, reconnect])

  return {
    connected,
    hasFrame,
    streamError,
    viewChanged,
    tabChanged,
    setReconnect,
    control: connected && hasFrame && control,
    canvas,
    send,
  }
}
function captureSize(canvas: HTMLCanvasElement | null, maxSize: number) {
  if (!canvas?.clientWidth || !canvas.clientHeight) return
  // Quantize in display pixels so small layout changes don't restart capture.
  const scale = window.devicePixelRatio
  return {
    captureWidth: Math.min(maxSize, Math.ceil((canvas.clientWidth * scale) / 128) * 128),
    captureHeight: Math.min(maxSize, Math.ceil((canvas.clientHeight * scale) / 128) * 128),
  }
}
