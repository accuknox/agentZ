import { gatewayAuthenticatedFetch, getGatewayBaseURL } from "@/lib/gateway/browser-runtime"
import {
  runBrowser,
  type BrowserArtifact,
  type BrowserRequest,
  type BrowserTab,
} from "@/lib/gateway/client"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { useRef, useState } from "react"
import { toast } from "sonner"
import { browserQueryOptions, browserViewer } from "./browser-query"
import { useBrowserStream } from "./use-browser-stream"

export type BrowserView = "hidden" | "card" | "panel" | "fullscreen"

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

const frameRates: Record<BrowserView, number> = { hidden: 0, card: 8, panel: 20, fullscreen: 30 }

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
      if (working && !state.data?.tabs.length) return 1000
      return view === "hidden" && !working ? 30000 : 3000
    },
  })
  const [viewer] = useState(browserViewer)
  const [choice, setChoice] = useState<{ id: string; revealed: number }>()
  const [pending, setPending] = useState(0)
  const [uploading, setUploading] = useState(false)
  const textInput = useRef<HTMLTextAreaElement>(null)

  const tabs = query.data?.tabs ?? []
  const revealed = newestTab(tabs)?.reveal ?? 0
  const chosen = choice && tabs.find((item) => item.id === choice.id)
  const agentTab =
    tabs.find((item) => item.id === agentTabId) ?? newestTab(tabs.filter((item) => !item.manual))
  const controlling = tabs.some((item) => item.owner === "human" && !item.private)
  // While this viewer is in control, only their own actions reveal a tab, such
  // as a sign-in popup. Otherwise a choice holds until they follow the agent.
  const popup = controlling && choice && revealed > choice.revealed ? newestTab(tabs) : undefined
  const tab = popup ?? chosen ?? agentTab ?? newestTab(tabs)
  const tabId = tab?.id
  const recordingTab = tab?.recording ? tab : tabs.find((item) => item.recording)
  const transfers = tabs.flatMap(({ downloadingBytes }) => downloadingBytes ?? [])
  const downloadingBytes = transfers.length
    ? transfers.reduce((total, bytes) => total + bytes, 0)
    : undefined
  const [savingRecording, setSavingRecording] = useState(false)
  const [recording, setRecording] = useState<BrowserArtifact>()
  const isPrivate = query.data?.private || tab?.private || false

  const endpoint = `/api/agent/${encodeURIComponent(agentName)}/browser/${encodeURIComponent(sessionId ?? "")}`
  const stream = useBrowserStream({
    workspaceId,
    agentName,
    key: options.queryKey,
    viewer,
    // A controller stays connected behind a closed panel, because losing the
    // connection starts the private recovery timer.
    visible: enabled && Boolean(sessionId) && (controlling || view !== "hidden"),
    tabId,
    endpoint,
    fps: frameRates[view],
  })
  const canOperate = stream.ready && (stream.hasFrame || Boolean(tab?.dialog))

  const [dismissed, setDismissed] = useState<string>()
  const files = query.data?.downloads ?? []
  const downloads = files.slice(files.findIndex((file) => file.id === dismissed) + 1)
  async function download(file: BrowserArtifact) {
    try {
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
    } catch {
      toast.error("Browser download is unavailable")
    }
  }

  async function upload(files: File[]) {
    if (!files.length || !tab) return
    const bytes = files.reduce((total, file) => total + file.size, 0)
    if (files.length > 20 || bytes > 90 * 1024 * 1024) {
      toast.error("Choose at most 20 files totalling 90 MiB")
      return
    }
    const form = new FormData()
    for (const file of files) form.append("files", file, file.name)
    setUploading(true)
    try {
      const base = await getGatewayBaseURL()
      const params = new URLSearchParams({ viewer, tabId: tab.id })
      const response = await gatewayAuthenticatedFetch(`${base}${endpoint}?${params}`, {
        method: "PUT",
        headers: { "X-AgentZ-Workspace-ID": workspaceId },
        body: form,
      })
      if (!response.ok) toast.error("Upload failed")
    } catch {
      toast.error("Upload failed")
    } finally {
      setUploading(false)
    }
  }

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
  async function run(body: BrowserRequest) {
    setPending((count) => count + 1)
    try {
      return await request(body)
    } finally {
      setPending((count) => count - 1)
    }
  }
  const action = (body: BrowserRequest) => run({ tabId, ...body })

  // Encoding a long recording takes a while. It must not hold up taking control.
  async function stopRecording() {
    if (!recordingTab) return
    setSavingRecording(true)
    const result = await request({ operation: "recordingStop", tabId: recordingTab.id })
    setSavingRecording(false)
    setRecording(result?.artifact)
  }

  async function openPage() {
    const result = await run({ operation: "open", reuseExistingTab: false })
    if (result?.tabId)
      setChoice({ id: result.tabId, revealed: newestTab(result.tabs)?.reveal ?? 0 })
  }

  async function takeControl() {
    if (!tabId) return
    setChoice({ id: tabId, revealed })
    await action({ operation: "takeControl" })
  }

  async function returnControl(shareTab?: boolean) {
    const result = await action({ operation: "releaseControl", shareTab })
    if (result) setChoice(undefined)
    return Boolean(result)
  }

  return {
    ...stream,
    query,
    tab,
    tabs,
    isPrivate,
    controlling,
    canOperate,
    following: !chosen || chosen.id === agentTab?.id,
    agentTab,
    busy: pending > 0 || uploading,
    uploading,
    textInput,
    select: (id: string) => setChoice({ id, revealed }),
    follow: () => setChoice(undefined),
    action,
    openPage,
    takeControl,
    returnControl,
    isRecording: Boolean(recordingTab) || savingRecording,
    savingRecording,
    stopRecording,
    // The file from a recording this viewer stopped.
    recording,
    downloadingBytes,
    downloads,
    clearDownloads: () => setDismissed(files.at(-1)?.id),
    download,
    upload,
  }
}
