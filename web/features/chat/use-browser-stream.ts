import { useEffect, useEffectEvent, useRef, useState } from "react"
import { useQueryClient } from "@tanstack/react-query"
import { toast } from "sonner"
import { wakeAgent, type BrowserResult, type BrowserInput } from "@/lib/gateway/client"
import { zBrowserStreamEvent } from "@/lib/gateway/client/zod.gen"
import { getGatewayBaseURL, getGatewayToken } from "@/lib/gateway/browser-runtime"
import type { browserQueryOptions } from "./browser-query"
import { BrowserPicture, type PageSize } from "./browser-picture"
import type { BrowserProps } from "./use-browser"

const maxPictures = 4
/** How long a page may be private before its last picture is taken down. */
export const maskDelay = 300
const acknowledgment = JSON.stringify({ type: "ack" } satisfies BrowserInput)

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
  fps: number
}) {
  const queryClient = useQueryClient()

  const [hasFrame, setHasFrame] = useState(false)
  const [streamError, setStreamError] = useState<{ message: string; retrying: boolean }>()
  const [reconnect, setReconnect] = useState(0)
  const [ready, setReady] = useState(false)

  const socket = useRef<WebSocket>(null)
  const canvas = useRef<HTMLCanvasElement>(null)
  const picture = useRef<BrowserPicture>(null)
  // The last picture of each tab, shown while its connection opens again.
  const [pictures] = useState(() => new Map<string, { image: ImageBitmap; page: PageSize }>())

  const [lastView, setLastView] = useState({ tabId, visible, reconnect })
  if (
    lastView.tabId !== tabId ||
    lastView.visible !== visible ||
    lastView.reconnect !== reconnect
  ) {
    setLastView({ tabId, visible, reconnect })
    setHasFrame(visible && Boolean(tabId && pictures.has(tabId)))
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
  const setRate = useEffectEvent(() => {
    if (socket.current?.readyState !== WebSocket.OPEN) return
    const input: BrowserInput = { type: "view", fps: suspended() ? 0 : fps }
    socket.current.send(JSON.stringify(input))
  })

  useEffect(() => {
    if (!visible) return
    const update = () => setRate()
    update()
    document.addEventListener("visibilitychange", update)
    return () => document.removeEventListener("visibilitychange", update)
  }, [visible, fps])

  const refreshTabs = useEffectEvent(() =>
    queryClient.invalidateQueries({ queryKey: key, exact: true })
  )

  useEffect(() => {
    const pageCanvas = canvas.current
    const renderer = pageCanvas?.getContext("bitmaprenderer")
    if (!visible || !tabId || !pageCanvas || !renderer) return
    const shown = new BrowserPicture(pageCanvas, renderer)
    picture.current = shown
    const last = pictures.get(tabId)
    if (last) {
      pictures.delete(tabId)
      shown.draw(last.image)
      shown.report(last.page)
    }
    let disposed = false
    let retry: ReturnType<typeof setTimeout> | undefined
    let watchdog: ReturnType<typeof setInterval> | undefined
    let takeDown: ReturnType<typeof setTimeout> | undefined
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
        url.search = new URLSearchParams({ tabId, viewer }).toString()
        const connection = new WebSocket(url, ["agentz.pty", `agentz.bearer.${token}`])
        socket.current = connection
        const started = Date.now()
        let lastMessage = started
        let awaitingFrame = started
        let lastState = ""
        let dialog = false
        let masked = false
        let received = 0
        let drawn = 0
        let rendered = false
        const isCurrent = () =>
          socket.current === connection && connection.readyState === WebSocket.OPEN

        const drawFrame = async (frame: Blob) => {
          const order = ++received
          let image: ImageBitmap | undefined
          try {
            image = await createImageBitmap(frame)
            if (!isCurrent()) return
            // The worker measures the connection by when each frame is ready to show.
            connection.send(acknowledgment)
            // Decodes can finish out of order, and the page may have become private.
            if (order < drawn || masked || suspended()) return
            drawn = order
            shown.draw(image)
            if (!rendered) {
              rendered = true
              setHasFrame(true)
              setStreamError(undefined)
            }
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
        connection.onopen = () => setRate()
        connection.onmessage = (event: MessageEvent<string | Blob>) => {
          if (!isCurrent()) return
          lastMessage = Date.now()
          if (typeof event.data === "string") {
            if (event.data === lastState) return
            try {
              const state = receiveEvent(event.data)
              if (!state) return
              dialog = !!state.dialog
              shown.report(state)
              if (masked && !state.private) awaitingFrame = Date.now()
              masked = !!state.private
              if (masked) {
                drawn = received + 1
                rendered = false
                pictures.clear()
                takeDown ??= setTimeout(() => {
                  shown.clear()
                  setHasFrame(false)
                }, maskDelay)
              } else {
                clearTimeout(takeDown)
                takeDown = undefined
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
          setReady(false)
          // A dropped connection keeps the last picture on screen while it recovers.
          if (event.code === 4409) shown.clear()
          if (!shown.showing) setHasFrame(false)
          if (event.code === 4409) {
            setStreamError({ message: "This page is open in another window.", retrying: false })
            return
          }
          void refreshTabs()
          // The tab closed, and leaves the list as soon as that refreshes.
          if (event.code === 4404) return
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
      shown.close()
      clearTimeout(retry)
      clearTimeout(takeDown)
      clearInterval(watchdog)
      pageCanvas.removeAttribute("data-page-pointer")
      const { page, showing } = shown
      if (showing && page) {
        void createImageBitmap(pageCanvas).then((image) => {
          const [oldest] = pictures.keys()
          if (oldest && pictures.size >= maxPictures) pictures.delete(oldest)
          pictures.set(tabId, { image, page })
        })
      }
      renderer.transferFromImageBitmap(null)
      socket.current?.close()
      socket.current = null
    }
  }, [visible, tabId, viewer, endpoint, workspaceId, reconnect, pictures])

  return {
    hasFrame,
    streamError,
    setReconnect,
    ready,
    canvas,
    picture,
    send,
  }
}
