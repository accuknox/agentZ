import { useEffect, useEffectEvent, useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { wakeAgent, type BrowserResult, type BrowserInput } from "@/lib/gateway/client"
import { zBrowserStreamEvent } from "@/lib/gateway/client/zod.gen"
import { getGatewayBaseURL, getGatewayToken } from "@/lib/gateway/browser-runtime"
import type { browserQueryOptions } from "./browser-query"
import type { BrowserProps } from "./use-browser"

export function useBrowserStream({
  workspaceId,
  agentName,
  key,
  viewer,
  visible,
  tabId,
  endpoint,
  fps,
}: Pick<BrowserProps, "workspaceId" | "visible" | "agentName"> & {
  key: ReturnType<typeof browserQueryOptions>["queryKey"]
  viewer: string
  tabId?: string
  endpoint: string
  fps?: number
}) {
  const queryClient = useQueryClient()

  const [phase, setPhase] = useState<"disconnected" | "connected" | "streaming">("disconnected")
  const [streamError, setStreamError] = useState<{ message: string; retrying: boolean }>()
  const [reconnect, setReconnect] = useState(0)
  const [ready, setReady] = useState(false)

  const socket = useRef<WebSocket>(null)
  const canvas = useRef<HTMLCanvasElement>(null)

  const [lastView, setLastView] = useState({ tabId, visible, reconnect })
  if (
    lastView.tabId !== tabId ||
    lastView.visible !== visible ||
    lastView.reconnect !== reconnect
  ) {
    setLastView({ tabId, visible, reconnect })
    setPhase("disconnected")
    setReady(false)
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
    if (message.type === "clipboard") {
      if (message.text)
        void navigator.clipboard
          .writeText(message.text)
          .catch(() => toast.error("Clipboard access was denied"))
      return
    }
    if (message.type === "cursor") {
      canvas.current?.toggleAttribute("data-page-pointer", message.pointer)
      return
    }
    if (!message.canOperate) canvas.current?.removeAttribute("data-page-pointer")
    queryClient.setQueryData<BrowserResult>(
      key,
      (previous) =>
        previous && {
          ...previous,
          private: message.state.private,
          tabs: message.tabs,
          downloads: message.downloads,
        }
    )
    setReady(message.canOperate)
    return message.state
  })

  const suspended = useEffectEvent(() => document.hidden || fps === 0)
  const acknowledge = useEffectEvent((connection: WebSocket) => {
    const input: BrowserInput = { type: "ack", fps: suspended() ? 0 : fps }
    connection.send(JSON.stringify(input))
  })

  const paused = fps === 0
  useEffect(() => {
    if (!visible) return
    const update = () => {
      const connection = socket.current
      if (connection?.readyState === WebSocket.OPEN) acknowledge(connection)
    }
    update()
    document.addEventListener("visibilitychange", update)
    return () => document.removeEventListener("visibilitychange", update)
  }, [visible, paused])

  const refreshTabs = useEffectEvent(() =>
    queryClient.invalidateQueries({ queryKey: key, exact: true })
  )

  useEffect(() => {
    const pageCanvas = canvas.current
    const renderer = pageCanvas?.getContext("bitmaprenderer")
    if (!visible || !tabId || !pageCanvas || !renderer) return
    const params = new URLSearchParams({ tabId, viewer })
    let disposed = false
    let retry: ReturnType<typeof setTimeout> | undefined
    let watchdog: ReturnType<typeof setInterval> | undefined
    let attempts = 0
    function scheduleRetry() {
      if (disposed) return
      clearTimeout(retry)
      const delay = Math.min(250 * 2 ** attempts++, 10000)
      retry = setTimeout(() => void connect(), delay * (0.8 + Math.random() * 0.4))
    }
    const connect = async () => {
      try {
        const [base, token] = await Promise.all([getGatewayBaseURL(), getGatewayToken(workspaceId)])
        if (disposed) return
        const url = new URL(endpoint, base)
        url.protocol = url.protocol === "https:" ? "wss:" : "ws:"
        url.search = params.toString()
        const connection = new WebSocket(url, ["agentz.pty", `agentz.bearer.${token}`])
        socket.current = connection
        const started = Date.now()
        let lastMessage = started
        let awaitingFrame = started
        let lastState = ""
        let dialog = false
        let masked = false
        let generation = 0
        let rendered = false
        const isCurrent = () =>
          socket.current === connection && connection.readyState === WebSocket.OPEN

        const drawFrame = async (frame: Blob) => {
          if (masked || suspended()) return
          const current = generation
          let image: ImageBitmap | undefined
          try {
            image = await createImageBitmap(frame)
            if (!isCurrent() || generation !== current || suspended()) return
            if (pageCanvas.width !== image.width) pageCanvas.width = image.width
            if (pageCanvas.height !== image.height) pageCanvas.height = image.height
            renderer.transferFromImageBitmap(image)
            if (!rendered) {
              rendered = true
              setPhase("streaming")
              setStreamError(undefined)
            }
            acknowledge(connection)
          } catch {
            if (isCurrent()) connection.close()
          } finally {
            image?.close()
          }
        }
        // State heartbeats distinguish a static page from a silent connection.
        // Receiving bytes alone does not mean the first frame was displayed.
        watchdog = setInterval(() => {
          if (suspended()) awaitingFrame = Date.now()
          const since = rendered || dialog || masked ? lastMessage : awaitingFrame
          if (Date.now() - since < 10000) return
          // A broken link may never finish the WebSocket close handshake.
          // Replacing the effect reconnects without waiting for onclose.
          setReconnect((value) => value + 1)
        }, 2000)
        connection.onopen = () => {
          if (!isCurrent()) return
          setPhase("connected")
          if (suspended()) acknowledge(connection)
        }
        connection.onmessage = (event: MessageEvent<string | Blob>) => {
          if (!isCurrent()) return
          lastMessage = Date.now()
          if (typeof event.data === "string") {
            if (event.data === lastState) return
            try {
              const state = receiveEvent(event.data)
              if (!state) return
              dialog = !!state.dialog
              if (masked && !state.private) awaitingFrame = Date.now()
              masked = !!state.private
              if (masked) {
                generation++
                rendered = false
                renderer.transferFromImageBitmap(null)
                setPhase("connected")
              }
              lastState = event.data
            } catch {
              connection.close()
            }
            return
          }
          void drawFrame(event.data)
        }
        connection.onclose = (event) => {
          if (disposed || connection !== socket.current) return
          clearInterval(watchdog)
          pageCanvas.removeAttribute("data-page-pointer")
          renderer.transferFromImageBitmap(null)
          setPhase("disconnected")
          setReady(false)
          if (event.code === 4409) {
            setStreamError({ message: "This page is open in another window.", retrying: false })
            return
          }
          void refreshTabs()
          if (event.code === 4404) {
            setStreamError({ message: "This tab closed.", retrying: false })
            return
          }
          if (rendered && Date.now() - started > 10000) attempts = 0
          setStreamError({ message: "Reconnecting...", retrying: true })
          scheduleRetry()
        }
        connection.onerror = () => connection.close()
      } catch (error) {
        if (disposed) return
        setStreamError({
          message: error instanceof Error ? error.message : "Browser connection failed",
          retrying: true,
        })
        scheduleRetry()
      }
    }
    void connect()
    return () => {
      disposed = true
      clearTimeout(retry)
      clearInterval(watchdog)
      pageCanvas.removeAttribute("data-page-pointer")
      renderer.transferFromImageBitmap(null)
      socket.current?.close()
      socket.current = null
    }
  }, [visible, tabId, viewer, endpoint, workspaceId, reconnect])

  return {
    connected: phase !== "disconnected",
    hasFrame: phase === "streaming",
    streamError,
    setReconnect,
    ready,
    canvas,
    send,
  }
}
