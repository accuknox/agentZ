import { mkdir, rm } from "node:fs/promises"
import { join } from "node:path"
import type { WebSocket } from "ws"
import type {
  BrowserArtifact,
  BrowserInput,
  BrowserResult,
  BrowserTab,
} from "../config/lib/gateway/client/types.gen"
import type { AgentBrowser } from "./agent-browser"
import { Artifacts } from "./artifacts"
import type { Page, Viewport } from "./chromium"
import { Control } from "./control"
import type { Login } from "./login"
import type { References } from "./references"
import type { Screencast } from "./screencast"

export const root = process.env.BROWSER_DATA ?? "/var/lib/browser"
export const scratch = "/tmp/browser"
export const maxFileBytes = 90 * 1024 * 1024
await rm(scratch, { recursive: true, force: true })
await mkdir(scratch, { recursive: true, mode: 0o700 })

export const tabs = new Map<string, Tab>()
/** One for each conversation. Its agents and viewers take turns on all its tabs. */
export const controls = new Map<string, Control>()
export const artifacts = new Artifacts(join(root, "artifacts"))
await artifacts.load()
setInterval(() => void artifacts.prune(), 60 * 60 * 1000).unref()

export interface Viewer {
  socket: WebSocket
  publish: () => void
  screencast?: Screencast
  pointer?: boolean
}

export interface Owner {
  session: string
  /** The agent whose turn the page belongs to. Every agent of the conversation may use it. */
  caller: string
  /** The person who opened the page. Nobody else sees it until they release control. */
  user?: string
  control: Control
}

export interface Tab extends Owner, Viewport {
  id: string
  help?: Login
  kept: boolean
  finished: boolean
  /** Files on their way to the page. */
  uploading: number
  /** Changed by the person now in control. */
  privateWork: boolean
  /** A person's input reached the page since its private fields were last checked. */
  touched: boolean
  /** Settles once the page has handled all input Chromium received. */
  inputHandled: Promise<void>
  /** Holds human input that no navigation has replaced. */
  unsaved: boolean
  signInChanged: boolean
  cdp: Page
  driver?: AgentBrowser
  recording?: { path: string; timer: NodeJS.Timeout }
  status?: number
  closed: boolean
  frames: Set<string>
  uploads: string[]
  viewers: Map<string, Viewer>
  refs?: References
  dialog?: BrowserTab["dialog"]
  chooser?: number
  used: number
  error?: string
  opener?: string
  title: string
  loading: boolean
  unseenLoad: boolean
  canGoBack: boolean
  canGoForward: boolean
  metadataPending: boolean
  snapshot: number
  /** Documents someone typed in, by the session that reports them. */
  privateContexts: Map<Page, Set<number>>
  /** Frames from other websites that report what is typed in them, by target. */
  privateFrames: Map<string, Promise<Page>>
  reveal: number
  cursor?: BrowserTab["cursor"]
  keys: Map<string, BrowserInput>
  buttons: Set<NonNullable<BrowserInput["button"]>>
  navigation?: AbortController
}

export interface Download {
  tab: Tab
  name: string
  user?: string
  received: number
  /** When it last received anything. */
  changed: number
  reason?: string
}

/** Files Chromium is still writing to scratch, by download GUID. */
export const pending = new Map<string, Download>()

export const userOf = (viewer: string) => viewer.slice(0, viewer.lastIndexOf(":"))

/** The user whose private work on the page must stay hidden from everyone else. */
export function privateUser({ control, user }: Tab) {
  return control.viewer ? userOf(control.viewer) : user
}

export function canView(tab: Tab, viewer: string) {
  if (tab.user && tab.user !== userOf(viewer)) return false
  return !tab.control.viewer || tab.control.viewer === viewer
}

export function controlsElsewhere({ control }: Tab, viewer: string) {
  return !!control.viewer && control.viewer !== viewer && userOf(control.viewer) === userOf(viewer)
}

export function canRead(file: { user?: string }, viewer: string | null) {
  return !file.user || (viewer !== null && file.user === userOf(viewer))
}

export function pagesOf(control: Control) {
  return tabs
    .values()
    .filter((tab) => tab.control === control)
    .toArray()
}

export function controlFor(session: string) {
  const existing = controls.get(session)
  if (existing) return existing
  const control = new Control(() => publishSession(control))
  controls.set(session, control)
  return control
}

export function publishSession(control: Control) {
  for (const tab of pagesOf(control)) for (const view of tab.viewers.values()) view.publish()
}

export const pageUrl = (tab: Tab) => tab.cdp.chrome.targets.get(tab.id)?.url ?? ""

export async function refreshMetadata(tab: Tab) {
  if (tab.dialog || tab.metadataPending) return
  tab.metadataPending = true
  // The browser process answers this without the renderer, which Chromium
  // stops reaching while a navigation is pending.
  await tab.cdp
    .send("Page.getNavigationHistory")
    .then((history) => {
      tab.title = history.entries[history.currentIndex]?.title ?? tab.title
      tab.canGoBack = history.currentIndex > 0
      tab.canGoForward = history.currentIndex < history.entries.length - 1
    })
    .catch(() => {})
  tab.metadataPending = false
}

export function state(tab: Tab, viewer: string | null): BrowserTab {
  const { id, width, height } = tab
  if (viewer !== null && !canView(tab, viewer))
    return {
      id,
      url: "about:blank",
      title: "",
      owner: "human",
      private: true,
      controlledElsewhere: controlsElsewhere(tab, viewer) || undefined,
      loading: false,
      width,
      height,
      fileChooser: false,
    }
  const url = pageUrl(tab) || "about:blank"
  let downloadingBytes: number | undefined
  for (const file of pending.values()) {
    if (file.tab === tab && canRead(file, viewer))
      downloadingBytes = (downloadingBytes ?? 0) + file.received
  }
  return {
    id,
    manual: !!tab.user,
    needsHelp: !!tab.help,
    login: viewer && viewer === tab.control.viewer ? tab.help?.prompt(viewer) : undefined,
    kept: tab.kept,
    reveal: tab.reveal,
    cursor: tab.control.viewer || tab.recording ? undefined : tab.cursor,
    url: url.startsWith("data:") ? "data:" : url,
    title: tab.title,
    owner: tab.control.viewer ? "human" : "agent",
    loading: tab.loading,
    canGoBack: tab.canGoBack,
    canGoForward: tab.canGoForward,
    openerTabId: tab.opener,
    width,
    height,
    fileChooser: !!tab.chooser,
    recording: !!tab.recording,
    downloadingBytes,
    dialog: tab.dialog,
    error: tab.error,
  }
}

/** Describes the browser to one viewer, or to the agent when viewer is null. */
export function result(
  session: string,
  caller: string,
  viewer: string | null,
  extra: Partial<BrowserResult> = {}
): BrowserResult {
  const control = controls.get(session)
  const hidden =
    viewer === null ? !!control?.paused : !!control?.viewer && control.viewer !== viewer
  const user = viewer === null ? undefined : userOf(viewer)
  const pages: BrowserTab[] = []
  const downloads: BrowserArtifact[] = []
  if (viewer !== null || !hidden) {
    for (const tab of tabs.values()) {
      if (tab.session !== session || (tab.user && tab.user !== user)) continue
      const page = state(tab, viewer)
      if (viewer === null) page.ownedByCaller = tab.caller === caller
      pages.push(page)
    }
    for (const file of artifacts.values()) {
      if (file.session === session && canRead(file, viewer)) downloads.push(file.info)
    }
  }
  const needsHelp = pages.some((page) => page.needsHelp && (viewer || page.ownedByCaller))
  return { available: true, private: hidden, needsHelp, tabs: pages, downloads, ...extra }
}
