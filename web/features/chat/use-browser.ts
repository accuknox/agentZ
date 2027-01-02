import {
  runBrowser,
  type BrowserArtifact,
  type BrowserRequest,
  type BrowserTab,
} from "@/lib/gateway/client"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { useEffect, useRef, useState } from "react"
import { toast } from "sonner"
import { browserQueryOptions, browserViewer } from "./browser-query"
import { useBrowserFiles } from "./use-browser-files"
import { maskDelay, useBrowserStream } from "./use-browser-stream"

export type BrowserView = "hidden" | "card" | "panel"

type ViewerSize = Pick<BrowserRequest, "viewerWidth" | "viewerHeight" | "viewerScale">

export type BrowserProps = { agentName: string; workspaceId: string; visible: boolean }
type BrowserOptions = Omit<BrowserProps, "visible"> & {
  sessionId?: string
  // Only a running Agent can report its browser. Asking must not wake it.
  enabled: boolean
  view: BrowserView
  working: boolean
  agentTabId?: string
  startSession: () => Promise<string>
}

const frameRates: Record<BrowserView, number> = { hidden: 0, card: 15, panel: 30 }

// These keep their own controls from being pressed twice. Everything else responds at once.
const answers: BrowserRequest["operation"][] = ["dialog", "upload", "submitLogin", "cancelLogin"]

const without = <T>(entries: Record<string, T>, key: string) =>
  Object.fromEntries(Object.entries(entries).filter(([name]) => name !== key))

const newestTab = (tabs: BrowserTab[]) =>
  tabs.reduce<BrowserTab | undefined>(
    (newest, tab) => (!newest || (tab.reveal ?? 0) > (newest.reveal ?? 0) ? tab : newest),
    undefined
  )

export function useBrowser({
  agentName,
  workspaceId,
  sessionId,
  enabled,
  view,
  working,
  agentTabId,
  startSession,
}: BrowserOptions) {
  const queryClient = useQueryClient()
  const options = browserQueryOptions(workspaceId, agentName, sessionId)
  const query = useQuery({
    ...options,
    enabled: enabled && Boolean(sessionId),
    refetchInterval: ({ state }) => {
      // The agent is opening a page. Show it as soon as it exists.
      if (working && !state.data?.tabs.length) return 400
      if (view !== "hidden") return 3000
      // Without a live connection, a request for help is only noticed here.
      return working ? 1000 : 30000
    },
  })
  const [viewer] = useState(browserViewer)
  const [choice, setChoice] = useState<{ id: string; revealed: number; yields?: boolean }>()
  const [pending, setPending] = useState(0)
  // What the person asked for shows at once. The browser's answer then replaces it.
  const [switching, setSwitching] = useState<"take" | "release">()
  const [opening, setOpening] = useState<{ tab: BrowserTab; known: string[] }>()
  const [navigating, setNavigating] = useState<Record<string, { url?: string }>>({})
  const [closing, setClosing] = useState<string[]>([])
  // A page keeps the key it was shown under before the browser had opened it.
  const [keys, setKeys] = useState<Record<string, string>>({})
  const openedTabs = useRef(new Map<string, string>())
  const turn = useRef<Promise<unknown>>(Promise.resolve())
  const textInput = useRef<HTMLTextAreaElement>(null)
  const addressInput = useRef<HTMLInputElement>(null)

  // A check for a saved login hides the page for a moment. Only show it as private if that lasts.
  const masked = query.data?.private ?? false
  const [openView, setOpenView] = useState(query.data)
  const [settled, setSettled] = useState(false)
  if (!masked && openView !== query.data) setOpenView(query.data)
  if (!masked && settled) setSettled(false)
  useEffect(() => {
    if (!masked) return
    const timer = setTimeout(() => setSettled(true), maskDelay)
    return () => clearTimeout(timer)
  }, [masked])
  const current = masked && !settled && openView ? openView : query.data
  // A sleeping agent has no pages, whatever it last reported.
  const reported = (enabled && current?.tabs) || []
  const tabKey = (id: string) => keys[id] ?? id
  const shownTabs = reported.filter(
    ({ id }) => !closing.includes(id) && (!opening || opening.known.includes(id))
  )
  if (opening) shownTabs.push(opening.tab)
  const tabs = shownTabs.map((item) => {
    const next = navigating[tabKey(item.id)]
    return next ? { ...item, url: next.url ?? item.url, loading: true } : item
  })
  const revealed = newestTab(tabs)?.reveal ?? 0
  const agentTab =
    tabs.find((item) => item.id === agentTabId) ?? newestTab(tabs.filter((item) => !item.manual))
  const held = reported.some((item) => item.owner === "human" && !item.private)
  const controlling = switching ? switching === "take" : held
  // A page just handed to the agent stays in view until the agent moves to another one.
  const moved = choice?.yields && !controlling && revealed > choice.revealed
  const chosen = moved ? undefined : tabs.find((item) => item.id === choice?.id)
  // While this viewer is in control, only their own actions reveal a tab, such
  // as a sign-in popup. Otherwise a choice holds until they follow the agent.
  const popup = controlling && choice && revealed > choice.revealed ? newestTab(tabs) : undefined
  const help = working && !controlling ? tabs.find((item) => item.needsHelp) : undefined
  const tab = popup ?? help ?? chosen ?? agentTab ?? newestTab(tabs)
  const tabId = tab?.id
  const openedId = tabId === opening?.tab.id ? undefined : tabId
  const recordingTab = tab?.recording ? tab : tabs.find((item) => item.recording)
  const transfers = tabs.flatMap(({ downloadingBytes }) => downloadingBytes ?? [])
  const downloadingBytes = transfers.length
    ? transfers.reduce((total, bytes) => total + bytes, 0)
    : undefined
  const [savingRecording, setSavingRecording] = useState(false)
  const [recording, setRecording] = useState<BrowserArtifact>()
  const isPrivate = current?.private || tab?.private || false

  const endpoint = `/api/agent/${encodeURIComponent(agentName)}/browser/${encodeURIComponent(sessionId ?? "")}`
  const stream = useBrowserStream({
    workspaceId,
    agentName,
    key: options.queryKey,
    viewer,
    // A controller stays connected behind a closed panel, because losing the
    // connection starts the private recovery timer.
    visible: enabled && Boolean(sessionId) && (held || view !== "hidden"),
    tabId: openedId,
    endpoint,
    // Watching tolerates fewer frames than steering.
    fps: controlling && view === "panel" ? 60 : frameRates[view],
  })
  const canOperate = stream.ready && (stream.hasFrame || Boolean(tab?.dialog))

  const files = useBrowserFiles({
    endpoint,
    workspaceId,
    viewer,
    tabId: tab?.id,
    reported: query.data?.downloads,
  })

  async function request(body: BrowserRequest, session = sessionId) {
    try {
      const id = session ?? (await startSession())
      const { data, error } = await runBrowser({
        path: { agentName, sessionId: id },
        query: { viewer },
        body,
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
      })
      if (error) throw new Error(error.message)
      queryClient.setQueryData(browserQueryOptions(workspaceId, agentName, id).queryKey, data)
      return data
    } catch (error) {
      toast.error(error instanceof Error ? error.message : "Browser action failed")
      return undefined
    }
  }

  /** Later actions wait for a switch of control or a new page, so none is refused meanwhile. */
  function inTurn<T>(work: () => Promise<T>) {
    const result = turn.current.then(work)
    turn.current = result.catch(() => {})
    return result
  }

  async function action(body: BrowserRequest) {
    const target = body.tabId ?? tabId
    const key = target && tabKey(target)
    const perform = () =>
      request({ ...body, tabId: target && (openedTabs.current.get(target) ?? target) })
    if (!key) return perform()
    switch (body.operation) {
      case "navigate":
      case "history":
      case "reload": {
        const next = { url: body.url }
        setNavigating((current) => ({ ...current, [key]: next }))
        await turn.current
        const result = await perform()
        setNavigating((current) => (current[key] === next ? without(current, key) : current))
        return result
      }
      case "stopLoading":
        setNavigating((current) => without(current, key))
        return perform()
      case "close": {
        const index = tabs.findIndex((item) => item.id === target)
        const neighbour = tabs[index + 1] ?? tabs[index - 1]
        if (target === tabId && neighbour) setChoice({ id: neighbour.id, revealed })
        setClosing((current) => [...current, target])
        await turn.current
        const result = await perform()
        setClosing((current) => current.filter((id) => id !== target))
        return result
      }
      default: {
        const answering = body.operation && answers.includes(body.operation)
        if (answering) setPending((count) => count + 1)
        await turn.current
        const result = await perform()
        if (answering) setPending((count) => count - 1)
        return result
      }
    }
  }

  // Encoding a long recording takes a while. It must not hold up taking control.
  async function stopRecording() {
    if (!recordingTab) return
    setSavingRecording(true)
    const result = await request({ operation: "recordingStop", tabId: recordingTab.id })
    setSavingRecording(false)
    setRecording(result?.artifact)
  }

  async function openPage(size?: ViewerSize, url?: string) {
    if (opening) return
    const id = crypto.randomUUID()
    const { viewerWidth: width = 1280, viewerHeight: height = 800 } = size ?? {}
    const page = { url: "about:blank", title: "New tab", width, height, loading: false }
    setOpening({
      tab: { ...page, id, owner: "human", manual: true, fileChooser: false },
      known: reported.map((item) => item.id),
    })
    setChoice({ id, revealed })
    if (url) setNavigating((current) => ({ ...current, [id]: { url } }))
    if (!held) setSwitching("take")
    const result = await inTurn(() =>
      request({ operation: "open", reuseExistingTab: false, ...size })
    )
    const opened = result?.tabId
    if (opened) {
      openedTabs.current.set(id, opened)
      setKeys((current) => ({ ...current, [opened]: id }))
      const next = { id: opened, revealed: newestTab(result.tabs)?.reveal ?? 0 }
      setChoice((current) => (current?.id === id ? next : current))
    }
    setOpening(undefined)
    setSwitching(undefined)
    if (opened && url) await request({ operation: "navigate", tabId: opened, url })
    if (url) setNavigating((current) => without(current, id))
  }

  async function takeControl(size?: ViewerSize) {
    if (!openedId) return
    setChoice({ id: openedId, revealed })
    setSwitching("take")
    const result = await inTurn(() =>
      request({ operation: "takeControl", tabId: openedId, ...size })
    )
    setSwitching(undefined)
    return result
  }

  async function releaseControl() {
    if (!openedId) return false
    setSwitching("release")
    const result = await inTurn(() => request({ operation: "releaseControl", tabId: openedId }))
    setSwitching(undefined)
    if (result) setChoice(tab?.manual ? { id: openedId, revealed, yields: true } : undefined)
    return Boolean(result)
  }

  return {
    ...stream,
    ...files,
    query,
    tab,
    tabs,
    isPrivate,
    controlling,
    // Confirmed control of a page that is not changing hands.
    held: held && !switching,
    switching,
    tabKey,
    canOperate,
    busy: pending > 0 || files.uploading,
    textInput,
    addressInput,
    // Choosing the agent's own page follows it to the next one.
    select: (id: string) =>
      setChoice(!controlling && id === agentTab?.id ? undefined : { id, revealed }),
    action,
    openPage,
    takeControl,
    releaseControl,
    isRecording: Boolean(recordingTab) || savingRecording,
    savingRecording,
    stopRecording,
    // The file from a recording this viewer stopped.
    recording,
    downloadingBytes,
  }
}
