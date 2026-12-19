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
import { useFileWorkspace } from "./file-workspace-store"
import { useBrowserStream } from "./use-browser-stream"

export type BrowserProps = {
  agentName: string
  sessionId: string
  workspaceId: string
  visible: boolean
  query: UseQueryResult<BrowserResult>
  floating: boolean
  reveal?: Pick<BrowserTab, "id" | "reveal">
  onFloat: (tabId: string) => void
  onDock: () => void
  onClosePreview: () => void
}

export type TabActions = {
  floating: boolean
  control: boolean
  busy: boolean
  tab?: BrowserTab
  action: (request: BrowserRequest) => Promise<BrowserResult | undefined>
}
export type ProfileDialog = "create" | "rename" | null
export type ProfileActions = {
  profile: string
  setProfileDialog: (dialog: ProfileDialog) => void
  setProfileName: (name: string) => void
}

function panelSize(bounds: DOMRect) {
  return {
    width: Math.max(240, Math.min(3840, Math.floor(bounds.width - 16))),
    height: Math.max(240, Math.min(2160, Math.floor(bounds.height - 16))),
  }
}

export function useBrowser({
  agentName,
  sessionId,
  workspaceId,
  visible,
  query,
  floating,
  reveal,
  onFloat,
  onDock,
  onClosePreview,
}: BrowserProps) {
  const queryClient = useQueryClient()
  const { addBrowserContext } = useFileWorkspace()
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
  const [selected, setSelected] = useState<string | undefined>(reveal?.id)
  const [lastReveal, setLastReveal] = useState(reveal)
  if (reveal && reveal !== lastReveal) {
    setLastReveal(reveal)
    setSelected(reveal.id)
  }
  const [viewportDialog, setViewportDialog] = useState(false)
  const viewportWidth = useRef<HTMLInputElement>(null)
  const viewportHeight = useRef<HTMLInputElement>(null)
  const viewport = useRef<HTMLDivElement>(null)
  const textInput = useRef<HTMLTextAreaElement>(null)
  const composingRef = useRef(false)
  const clicksRef = useRef(1)
  const [address, setAddress] = useState("")
  const [editingAddress, setEditingAddress] = useState(false)
  const touchRef = useRef<{ x: number; y: number; moved: boolean }>(null)

  const [deviceToolbar, setDeviceToolbar] = useState(false)
  const [aspectLocked, setAspectLocked] = useState(false)
  const [fitPanel, setFitPanel] = useState(false)
  const [picking, setPicking] = useState(false)
  const pickingGestureRef = useRef(false)
  const forwardedKeys = useRef(new Set<string>())

  const [profileDialog, setProfileDialog] = useState<ProfileDialog>(null)
  const [profileName, setProfileName] = useState("")
  const [busy, setBusy] = useState(false)
  const pendingActions = useRef(0)

  const addressInput = useRef<HTMLInputElement>(null)
  const input = useRef<HTMLInputElement>(null)
  const profile = query.data?.defaultProfileId ?? "default"
  const tab = query.data?.tabs.find((tab) => tab.id === selected) ?? query.data?.tabs[0]
  const tabId = tab?.id

  const endpoint = `/api/agent/${encodeURIComponent(agentName)}/browser/${encodeURIComponent(sessionId)}`
  const {
    connected,
    hasFrame,
    streamError,
    viewChanged,
    tabChanged,
    setReconnect,
    control,
    canvas,
    send,
  } = useBrowserStream({ workspaceId, agentName, key, viewer, visible, tabId, endpoint })
  let url = address
  if (tab && !editingAddress) url = tab.url === "about:blank" ? "" : tab.url
  const canNavigate = !!url.trim() && !busy && (!tabId || control)
  const [downloadShelf, setDownloadShelf] = useState<{
    source: BrowserArtifact[] | undefined
    files: BrowserArtifact[]
  }>({ source: query.data?.downloads, files: [] })
  if (downloadShelf.source !== query.data?.downloads || (!visible && downloadShelf.files.length)) {
    const previous = new Set(downloadShelf.source?.map((file) => file.id))
    const available = new Set(query.data?.downloads?.map((file) => file.id))
    // Status includes old artifacts. Only new arrivals belong in this
    // temporary shelf. Reopening the panel starts with no download history.
    const added = downloadShelf.source
      ? (query.data?.downloads?.filter((file) => !previous.has(file.id)) ?? [])
      : []
    setDownloadShelf({
      source: query.data?.downloads,
      files: visible
        ? [...downloadShelf.files.filter((file) => available.has(file.id)), ...added]
        : [],
    })
  }
  const downloads = downloadShelf.files
  if (viewChanged) {
    setPicking(false)
    if (tabChanged) {
      setAddress("")
      setEditingAddress(false)
    }
  }
  useEffect(() => {
    if (visible && !floating && (!tabId || (control && tab?.url === "about:blank")))
      addressInput.current?.focus({ preventScroll: true })
  }, [visible, floating, tabId, control, tab?.url])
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
    pendingActions.current++
    setBusy(true)
    if (body.operation === "resize" && body.mode) setFitPanel(body.mode === "fill")
    try {
      if (body.operation === "open") {
        const bounds = viewport.current?.getBoundingClientRect()
        if (bounds)
          body = {
            ...panelSize(bounds),
            ...body,
          }
      }
      const { data, error } = await runBrowser({
        path: { agentName, sessionId },
        query: { viewer },
        body: { tabId, ...body },
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
      })
      if (error) throw new Error(error.message)
      queryClient.setQueryData(key, data)
      const updated = data.tabs.find((item) => item.id === data.tabId)
      if (updated) setSelected(updated.id)
      if (body.operation === "close" && body.tabId === tabId) {
        const index = query.data?.tabs.findIndex((item) => item.id === body.tabId) ?? 0
        setSelected(data.tabs[Math.min(Math.max(0, index), data.tabs.length - 1)]?.id)
      }
      if (data.artifact) await download(data.artifact)

      return data
    } catch (error) {
      toast.error(error instanceof Error ? error.message : "Browser action failed")
      return undefined
    } finally {
      pendingActions.current--
      setBusy(pendingActions.current > 0)
    }
  }

  const resizeToPanel = useEffectEvent(() => {
    const rect = viewport.current?.getBoundingClientRect()
    if (rect && control && !busy)
      void action({
        operation: "resize",
        mode: "fill",
        ...panelSize(rect),
      })
  })
  useEffect(() => {
    if (
      tab?.owner !== "human" ||
      !fitPanel ||
      !visible ||
      floating ||
      !control ||
      !tabId ||
      !viewport.current
    )
      return
    let timer: ReturnType<typeof setTimeout>
    const observer = new ResizeObserver(() => {
      clearTimeout(timer)
      timer = setTimeout(() => resizeToPanel(), 200)
    })
    observer.observe(viewport.current)
    return () => {
      observer.disconnect()
      clearTimeout(timer)
    }
  }, [fitPanel, visible, floating, control, tabId, tab?.owner])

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

  async function addContext(text: string, message: string) {
    const page = hasFrame ? canvas.current : null
    const blob = page && (await new Promise<Blob | null>((resolve) => page.toBlob(resolve)))
    const image = blob ? new File([blob], "browser.png", { type: blob.type }) : undefined
    addBrowserContext({ sessionId, text, image })
    toast.success(message)
  }

  async function inspectElement(x: number, y: number) {
    const result = await action({
      operation: "evaluate",
      expression: `(() => {
      const element = document.elementFromPoint(${x}, ${y});
      if (!element) return null;
      const parts = []; let node = element;
      for (let depth = 0; node && depth < 6; depth++, node = node.parentElement) {
        if (node.id) { parts.unshift('#' + CSS.escape(node.id)); break; }
        const siblings = node.parentElement ? Array.from(node.parentElement.children).filter(item => item.tagName === node.tagName) : [];
        parts.unshift(node.tagName.toLowerCase() + (siblings.length > 1 ? ':nth-of-type(' + (siblings.indexOf(node) + 1) + ')' : ''));
      }
      return { tag: element.tagName.toLowerCase(), selector: parts.join(' > '),
        role: element.getAttribute('role'), label: element.getAttribute('aria-label'),
        text: (element.innerText ?? element.textContent ?? '').slice(0, 2000) };
    })()`,
    })
    if (!result?.value) return
    await addContext(
      `Browser element on ${tab?.url}\n${JSON.stringify(result.value, null, 2)}`,
      "Element added to chat"
    )
    setPicking(false)
  }

  async function clipboard(cut: boolean) {
    const data = await action({
      operation: "evaluate",
      expression: `(() => {
        const element = document.activeElement;
        if (element instanceof HTMLInputElement || element instanceof HTMLTextAreaElement) {
          const start = element.selectionStart ?? 0, end = element.selectionEnd ?? 0;
          return element.value.slice(start, end);
        }
        return window.getSelection()?.toString() ?? "";
      })()`,
    })
    if (typeof data?.value !== "string") return
    try {
      await navigator.clipboard.writeText(data.value)
      if (cut && data.value) await action({ operation: "press", key: "ControlOrMeta+X" })
    } catch {
      toast.error("Clipboard access was denied")
    }
  }

  const activeProfile = query.data?.profiles.find((item) => item.id === tab?.profileId)
  let status = control ? "Click or type to interact" : "Waiting for the browser…"
  if (tab?.owner === "human") status = control ? "Agent paused" : "Browser busy…"

  return {
    query,
    floating,
    onDock,
    onClosePreview,
    viewport,
    textInput,
    composingRef,
    clicksRef,
    touchRef,
    connected,
    hasFrame,
    streamError,
    setReconnect,
    picking,
    pickingGestureRef,
    forwardedKeys,
    control,
    busy,
    canvas,
    addressInput,
    input,
    tab,
    send,
    action,
    inspectElement,
    clipboard,
    navigation: {
      tabs: query.data?.tabs,
      profiles: query.data?.profiles,
      floating,
      onFloat,
      setSelected,
      composingRef,
      setAddress,
      editingAddress,
      setEditingAddress,
      deviceToolbar,
      setDeviceToolbar,
      control,
      setProfileDialog,
      setProfileName,
      busy,
      addressInput,
      profile,
      tab,
      url,
      canNavigate,
      action,
    },
    devices: {
      presets: query.data?.presets,
      floating,
      setViewportDialog,
      deviceToolbar,
      aspectLocked,
      setAspectLocked,
      fitPanel,
      setFitPanel,
      control,
      busy,
      tab,
      action,
    },
    controls: {
      workspaceId,
      floating,
      viewer,
      viewportDialog,
      setViewportDialog,
      viewportWidth,
      viewportHeight,
      connected,
      hasFrame,
      aspectLocked,
      picking,
      setPicking,
      control,
      profileDialog,
      setProfileDialog,
      profileName,
      setProfileName,
      busy,
      profile,
      tab,
      clearDownloads: () => setDownloadShelf((current) => ({ ...current, files: [] })),
      downloads,
      endpoint,
      download,
      send,
      action,
      addContext,
      activeProfile,
      status,
    },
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
