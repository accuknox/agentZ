import { gatewayAuthenticatedFetch, getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import {
  runBrowser,
  type BrowserArtifact,
  type BrowserRequest,
  type BrowserResult,
  type BrowserTab,
} from "@/lib/gateway/client"
import { useQueryClient, type UseQueryResult } from "@tanstack/react-query"
import { useEffect, useEffectEvent, useRef, useState } from "react"
import { toast } from "sonner"
import { browserQueryOptions } from "./browser-query"
import { useBrowserStream } from "./use-browser-stream"

export type BrowserProps = {
  agentName: string
  sessionId: string
  workspaceId: string
  visible: boolean
  query: UseQueryResult<BrowserResult>
}

export function useBrowser(
  { agentName, sessionId, workspaceId, visible, query }: BrowserProps,
  fullscreen: boolean
) {
  const queryClient = useQueryClient()
  const { queryKey: key } = browserQueryOptions(workspaceId, agentName, sessionId)
  const [viewer] = useState(() => {
    const key = "agentz.browser.viewer"
    try {
      const id = sessionStorage.getItem(key) ?? crypto.randomUUID()
      sessionStorage.setItem(key, id)
      return id
    } catch {
      return crypto.randomUUID()
    }
  })
  const [selected, setSelected] = useState<string>()
  const textInput = useRef<HTMLTextAreaElement>(null)
  const [pending, setPending] = useState(0)

  const tabs = query.data?.tabs ?? []
  const tab =
    tabs.find((item) => item.id === selected) ??
    tabs.reduce<BrowserTab | undefined>(
      (current, item) => (!current || (item.reveal ?? 0) > (current.reveal ?? 0) ? item : current),
      undefined
    )
  const tabId = tab?.id

  const endpoint = `/api/agent/${encodeURIComponent(agentName)}/browser/${encodeURIComponent(sessionId)}`
  const stream = useBrowserStream({ workspaceId, agentName, key, viewer, visible, tabId, endpoint })
  const { canvas, send } = stream
  const canOperate = stream.ready && (stream.hasFrame || !!tab?.dialog)
  const inControl = canOperate && tab?.owner === "human"
  const control = fullscreen && inControl
  const [dismissed, setDismissed] = useState<string>()
  const files = query.data?.downloads ?? []
  const downloads = files.slice(files.findIndex((file) => file.id === dismissed) + 1)
  async function download(file: BrowserArtifact) {
    const base = await getGatewayBaseURL()
    const response = await gatewayAuthenticatedFetch(`${base}${endpoint}?artifact=${file.id}`, {
      headers: { "X-AgentZ-Workspace-ID": workspaceId },
    })
    if (!response.ok) throw new Error("Browser download is unavailable")
    const url = URL.createObjectURL(await response.blob())
    const link = document.createElement("a")
    link.href = url
    link.download = file.fileName
    link.click()
    setTimeout(() => URL.revokeObjectURL(url), 60000)
  }

  async function action(body: BrowserRequest) {
    setPending((count) => count + 1)
    try {
      const { data, error } = await runBrowser({
        path: { agentName, sessionId },
        query: { viewer },
        body: { tabId, ...body },
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
      })
      if (error) throw new Error(error.message)
      queryClient.setQueryData(key, data)
    } catch (error) {
      toast.error(error instanceof Error ? error.message : "Browser action failed")
    } finally {
      setPending((count) => count - 1)
    }
  }

  const wheel = useEffectEvent((event: WheelEvent) => {
    if (!control || !tab || !canvas.current) return
    event.preventDefault()
    let deltaX = event.deltaX
    let deltaY = event.deltaY
    switch (event.deltaMode) {
      case WheelEvent.DOM_DELTA_LINE:
        deltaX *= 16
        deltaY *= 16
        break
      case WheelEvent.DOM_DELTA_PAGE:
        deltaX *= tab.width
        deltaY *= tab.height
        break
    }
    send({
      type: "wheel",
      ...pageCoordinates(event, canvas.current, tab),
      deltaX,
      deltaY,
    })
  })
  useEffect(() => {
    const node = canvas.current
    if (!node) return
    const listener = (event: WheelEvent) => wheel(event)
    node.addEventListener("wheel", listener, { passive: false })
    return () => node.removeEventListener("wheel", listener)
  }, [canvas, tabId])

  async function takeOver() {
    const narrow = window.innerWidth < 768
    await action({
      operation: "takeControl",
      ...(narrow && {
        viewerWidth: Math.max(240, window.innerWidth - 16),
        viewerHeight: Math.max(240, Math.min(1000, window.innerHeight - 104)),
      }),
    })
  }

  return {
    ...stream,
    workspaceId,
    viewer,
    fullscreen,
    textInput,
    inControl,
    control,
    busy: pending > 0,
    tab,
    tabs,
    setSelected,
    action,
    keyboard: () => textInput.current?.focus({ preventScroll: true }),
    release: () => send({ type: "releaseControl" }),
    clearDownloads: () => setDismissed(files.at(-1)?.id),
    downloads,
    endpoint,
    download,
    takeOver,
    canOperate,
  }
}

export function pageCoordinates(
  event: Pick<MouseEvent, "clientX" | "clientY">,
  canvas: HTMLCanvasElement,
  tab: BrowserTab
) {
  const rect = canvas.getBoundingClientRect()
  return {
    x: ((event.clientX - rect.left) * tab.width) / rect.width,
    y: ((event.clientY - rect.top) * tab.height) / rect.height,
  }
}
