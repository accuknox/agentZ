import { randomUUID } from "node:crypto"
import { execFile } from "node:child_process"
import { on } from "node:events"
import { readFile, mkdir, rm, stat } from "node:fs/promises"
import { basename, join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { promisify } from "node:util"
import { Chromium, type Page } from "./chromium"
import { AgentBrowser } from "./agent-browser"
import { WebSocket, type RawData } from "ws"
import { zBrowserInput } from "../config/lib/gateway/client/zod.gen"
import type {
  BrowserRequest,
  BrowserResult,
  BrowserTab,
  BrowserArtifact,
  BrowserInput,
  BrowserCursorHint,
} from "../config/lib/gateway/client/types.gen"
import { BrowserPaused, Control } from "./control"
import { Artifacts } from "./artifacts"
import { Capacity } from "./capacity"
import {
  type Entry,
  Login,
  LoginsUnavailable,
  holdsSecret,
  privateField,
  trackEntries,
} from "./login"
import { Sites } from "./sites"
import { Identity, readSnapshot } from "./identity"
import {
  clearLocation,
  hideLocation,
  inheritLocale,
  setLocale,
  shareLocation,
  sharesLocation,
} from "./locale"
import {
  findText,
  prune,
  renderChanges,
  renderReferences,
  shortenData,
  type References,
  type Snapshot,
} from "./references"

export const root = process.env.BROWSER_DATA ?? "/var/lib/browser"
const sites = new Sites(root)
export const scratch = "/tmp/browser"
const run = promisify(execFile)
const lifecycle = new Control()
const unsavedTabMs = 30 * 60 * 1000
const idleTabMs = 5 * 60 * 1000
const viewport = { width: 1280, height: 800 }
export const tabs = new Map<string, Tab>()
export const capacity = new Capacity({
  pages: () => tabs.size,
  async reclaim() {
    let oldest: Tab | undefined
    for (const tab of tabs.values()) {
      if (retained(tab) || tab.control.busy(tab.id)) continue
      if (!tab.finished && Date.now() - tab.used < idleTabMs) continue
      if (!oldest || tab.used < oldest.used) oldest = tab
    }
    if (oldest) await closeTab(oldest)
  },
})
let browser: Promise<Chromium> | undefined
export const artifacts = new Artifacts(join(root, "artifacts"))
await artifacts.load()
setInterval(() => void artifacts.prune(), 60 * 60 * 1000).unref()
const controls = new Map<string, Control>()
const expired = new Map<string, Set<string>>()
/** Private values entered during control, so handback can prove that no page still holds them. */
const privateValues = new WeakMap<Control, Map<Tab, Map<string, string>>>()
export const maxFileBytes = 90 * 1024 * 1024
// The entrypoint holds an exclusive lock on the profile volume. Chromium's
// hostname-based lock survives a killed pod and prevents the new pod opening it.
await rm(join(sites.profile, "SingletonLock"), { force: true })
await rm(scratch, { recursive: true, force: true })
await mkdir(scratch, { recursive: true, mode: 0o700 })
interface Viewer {
  socket: WebSocket
  publish: () => void
  frame?: number
  pointer?: boolean
}

interface Owner {
  session: string
  /** The session allowed to automate the page. A manual page has none until a user shares it. */
  caller?: string
  /** The user who opened the page manually. */
  user?: string
  control: Control
}

export interface Tab extends Owner {
  id: string
  help?: Login
  kept: boolean
  finished: boolean
  transfers: number
  /** Changed by the person now in control. */
  privateWork: boolean
  /** Carries human input that may not have reached the page yet. */
  input?: WebSocket
  inputArrived?: { marker: number; resolve: () => void }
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
  width: number
  height: number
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
  keys: Set<string>
  buttons: Set<NonNullable<BrowserInput["button"]>>
  navigation?: AbortController
}

function chromium() {
  browser ??= Chromium.launch(sites.profile)
    .then(prepare)
    .catch((error) => {
      browser = undefined
      throw error
    })
  return browser
}

interface Download {
  tab: Tab
  name: string
  user?: string
  received: number
  cancel: (reason?: string) => void
  reason?: string
}

/** Files Chromium is still writing to scratch, by download GUID. */
const pending = new Map<string, Download>()

function endDownload(guid: string, download: Download) {
  pending.delete(guid)
  download.tab.transfers--
  if (!tabs.size) sleepWhenIdle()
}

/** Stops the session's unfinished downloads. Their partial files are removed. */
export function cancelDownloads(session: string) {
  for (const download of pending.values()) if (download.tab.session === session) download.cancel()
}

async function prepare(chrome: Chromium) {
  chrome.once("closed", () => {
    for (const [guid, download] of pending) {
      endDownload(guid, download)
      void rm(join(scratch, guid + ".crdownload"), { force: true })
    }
    for (const tab of tabs.values()) disposeTab(tab)
    browser = undefined
  })
  chrome.on("Browser.downloadWillBegin", ({ guid, frameId, suggestedFilename }) => {
    const tab = tabs.get(frameId) ?? tabs.values().find((tab) => tab.frames.has(frameId))
    if (!tab) {
      void chrome.send("Browser.cancelDownload", { guid }).catch(() => {})
      return
    }
    tab.transfers++
    const download: Download = {
      tab,
      name: basename(suggestedFilename),
      user: privateUser(tab),
      received: 0,
      cancel(reason = "Download canceled") {
        download.reason ??= reason
        void chrome.send("Browser.cancelDownload", { guid }).catch(() => {})
      },
    }
    pending.set(guid, download)
    publishSession(tab.control)
  })
  chrome.on("Browser.downloadProgress", ({ guid, state, receivedBytes }) => {
    const file = join(scratch, guid)
    const download = pending.get(guid)
    if (!download) {
      if (state !== "inProgress") void rm(file, { force: true })
      return
    }
    if (state === "inProgress") {
      download.received = receivedBytes
      let receiving = 0
      for (const { received } of pending.values()) receiving += received
      if (receivedBytes > maxFileBytes)
        download.cancel("Download stopped because browser downloads are limited to 90 MiB.")
      else if (receiving > artifacts.maxBytes)
        download.cancel(
          "Download stopped because other downloads are using the browser's 256 MiB download space. Retry once they finish."
        )
      publishSession(download.tab.control)
      return
    }
    endDownload(guid, download)
    const { tab, name, user, reason } = download
    if (state !== "completed" || reason) {
      void rm(file, { force: true })
      if (reason) tab.error = reason
      publishSession(tab.control)
      return
    }
    void artifact(tab, file, name, "application/octet-stream", receivedBytes, user).catch(() => {
      tab.error = "Download failed"
      publishSession(tab.control)
    })
  })
  chrome.on("Target.targetCreated", ({ targetInfo: { type, openerId, targetId } }) => {
    if (type !== "page" || !openerId) return
    const parent = tabs.get(openerId)
    const release =
      parent && capacity.admitPopup(`${parent.session}:${parent.user ?? parent.caller}`)
    if (!parent || !release) {
      if (parent) {
        parent.error = "The browser could not open another popup. Try again shortly."
        publishSession(parent.control)
      }
      void chrome.send("Target.closeTarget", { targetId }).catch(() => {})
      return
    }
    void attach(chrome, targetId, parent, parent.id)
      .catch(() => chrome.send("Target.closeTarget", { targetId }).catch(() => {}))
      .finally(() => setTimeout(release, 5000).unref())
  })
  chrome.on("Target.targetCreated", ({ targetInfo: { type, targetId } }) => {
    if (type !== "iframe") return
    const tab = frameOwner(chrome, targetId)
    if (tab?.control.paused) watchFrame(tab, targetId)
  })
  chrome.on("Target.targetDestroyed", ({ targetId }) => {
    const tab = tabs.get(targetId)
    if (tab) return disposeTab(tab)
    for (const { privateFrames, privateContexts } of tabs.values()) {
      const frame = privateFrames.get(targetId)
      if (!privateFrames.delete(targetId)) continue
      void frame?.then((page) => privateContexts.delete(page)).catch(() => {})
    }
  })
  try {
    await Promise.all([
      chrome.send("Target.setDiscoverTargets", { discover: true }),
      chrome.send("Browser.setPermission", {
        permission: { name: "clipboard-read" },
        setting: "denied",
      }),
      chrome.send("Browser.setDownloadBehavior", {
        behavior: "allowAndName",
        downloadPath: scratch,
        eventsEnabled: true,
      }),
    ])
  } catch (error) {
    await chrome.close()
    throw error
  }
  return chrome
}

function moveCursor(tab: Tab, x: number, y: number, click: boolean) {
  tab.cursor = {
    x: Math.max(0, Math.min(x, tab.width - 1)),
    y: Math.max(0, Math.min(y, tab.height - 1)),
    click,
  }
}

const userOf = (viewer: string) => viewer.slice(0, viewer.lastIndexOf(":"))

/** The user whose private work on the page must stay hidden from everyone else. */
function privateUser(tab: Tab) {
  if (tab.control.viewer) return userOf(tab.control.viewer)
  return tab.caller ? undefined : tab.user
}

export function canView(tab: Tab, viewer: string) {
  if (!tab.caller && tab.user !== userOf(viewer)) return false
  return !tab.control.viewer || tab.control.viewer === viewer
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
      loading: false,
      width,
      height,
      fileChooser: false,
    }
  const url = tab.cdp.chrome.targets.get(id)?.url ?? "about:blank"
  let downloadingBytes: number | undefined
  if (tab.transfers) {
    for (const file of pending.values()) {
      if (file.tab === tab && canRead(file, viewer))
        downloadingBytes = (downloadingBytes ?? 0) + file.received
    }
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
      if (tab.session !== session || (!tab.caller && tab.user !== user)) continue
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

export function canRead(file: { user?: string }, viewer: string | null) {
  return !file.user || (viewer !== null && file.user === userOf(viewer))
}

export class PrivateExpired extends Error {
  constructor() {
    super(
      "The person using the browser disconnected, so their unfinished work was discarded and its pages were closed. Tell the user which step is blocked and wait for them before continuing."
    )
  }
}

/** Keeps the agent out of private work, and tells each caller once when that work expired. */
export function admit(session: string, caller: string, operation?: BrowserRequest["operation"]) {
  if (operation === "finish" || operation === "closeSession") return
  if (controls.get(session)?.paused) {
    if (operation === "status") return
    throw new BrowserPaused()
  }
  if (expired.get(session)?.delete(caller)) throw new PrivateExpired()
}

async function refreshMetadata(tab: Tab) {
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

/** A page opened to get help signing in shares its promise of privacy. */
function helps(tab: Tab): boolean {
  const opener = tab.opener ? tabs.get(tab.opener) : undefined
  return !!tab.help || (!!opener && helps(opener))
}

function valuesIn(tab: Tab) {
  const control = privateValues.get(tab.control) ?? new Map<Tab, Map<string, string>>()
  privateValues.set(tab.control, control)
  const values = control.get(tab) ?? new Map<string, string>()
  control.set(tab, values)
  return values
}

function recordEntry(tab: Tab, context: string, { id, kind, value }: Entry) {
  if (!tab.control.viewer) return
  tab.unsaved = true
  const secret = kind === "private" || (kind === "unknown" && helps(tab) && /\d/.test(value))
  const values = valuesIn(tab)
  const key = `${context}:${id}`
  const known = values.get(key) ?? ""
  if (value.startsWith(known)) {
    // Typing on can also turn what looked like a code into ordinary text.
    if (secret && value) values.set(key, value)
    else values.delete(key)
  } else if (!known.startsWith(value)) {
    // A replaced value may already have been submitted.
    values.set(`${key}:${known}`, known)
    values.delete(key)
    if (secret) values.set(key, value)
  }
}

async function setupViewer(tab: Tab, page: Page) {
  const used = new Set<number>()
  tab.privateContexts.set(page, used)
  page.on("Runtime.executionContextDestroyed", ({ executionContextId }) =>
    used.delete(executionContextId)
  )
  page.on("Runtime.executionContextsCleared", () => used.clear())
  page.on("Runtime.bindingCalled", ({ name, payload, executionContextId }) => {
    if (name !== "agentzViewer") return
    if (payload.startsWith("{")) {
      used.add(executionContextId)
      recordEntry(tab, `${page.sessionId}:${executionContextId}`, JSON.parse(payload))
      return
    }
    if (!tab.control.viewer) return
    const view = tab.viewers.get(tab.control.viewer)
    const pointer = payload === "1"
    if (!view || view.pointer === pointer || view.socket.readyState !== WebSocket.OPEN) return
    view.pointer = pointer
    const hint: BrowserCursorHint = { type: "cursor", pointer }
    view.socket.send(JSON.stringify(hint))
  })
  // The isolated world keeps the binding out of the page's JavaScript and
  // reports link transitions without a CDP request for each mouse move.
  const worldName = "agentz-viewer"
  await page.send("Runtime.enable")
  await page.send("Runtime.addBinding", {
    name: "agentzViewer",
    executionContextName: worldName,
  })
  await page.send("Page.addScriptToEvaluateOnNewDocument", {
    worldName,
    runImmediately: true,
    source: `(() => {
      // Native picker windows are outside the CDP screencast. Use an in-page
      // picker for focused, single-row selects in browsers that support it.
      if (CSS.supports("appearance", "base-select")) {
        const sheet = new CSSStyleSheet();
        const picker = "select:is(:hover, :focus, :open):not([multiple]):not([size])";
        sheet.replaceSync(picker + ", " + picker + "::picker(select) { appearance: base-select !important; } " +
          picker + "::picker-icon { display: none; }");
        document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet];
      }
      ${trackEntries}
      let active;
      const hint = (pointer) => {
        if (active === pointer) return;
        active = pointer;
        agentzViewer(pointer ? "1" : "0");
      };
      addEventListener("pointerover", (event) => {
        if (!event.isTrusted) return;
        hint(event.target instanceof Element && !!event.target.closest("a:any-link"));
      }, true);
      addEventListener("pointerout", (event) => {
        if (event.isTrusted && !event.relatedTarget) hint(false);
      }, true);
    })()`,
  })
}

async function artifact(
  tab: Tab,
  file: string,
  fileName: string,
  mimeType: string,
  bytes: number,
  user?: string
) {
  if (bytes > maxFileBytes) {
    await rm(file, { force: true })
    throw new Error("Browser artifact exceeds 90 MiB")
  }
  const info = await artifacts.add(
    file,
    { session: tab.session, user },
    { fileName, mimeType, sizeBytes: bytes }
  )
  publishSession(tab.control)
  return info
}

function discardRecording(tab: Tab) {
  if (!tab.recording) return
  clearInterval(tab.recording.timer)
  void rm(tab.recording.path, { force: true })
  tab.recording = undefined
}

/** Ends capture at once and saves what was recorded, even while the driver is stuck. */
async function salvageRecording(tab: Tab) {
  if (!tab.recording) return
  const { path, timer } = tab.recording
  tab.recording = undefined
  clearInterval(timer)
  // ffmpeg outlives the killed driver just long enough to complete its file.
  tab.driver?.close()
  const deadline = Date.now() + 10000
  while (Date.now() < deadline) {
    await delay(100)
    const complete = await run("ffprobe", ["-v", "error", path]).then(
      () => true,
      () => false
    )
    if (!complete) continue
    await artifact(tab, path, "recording.mp4", "video/mp4", (await stat(path)).size)
    return
  }
  await rm(path, { force: true })
  tab.error = "Recording could not be saved"
  publishSession(tab.control)
}

async function startRecording(tab: Tab, signal: AbortSignal) {
  if (tab.recording) throw new Error("This tab is already recording")
  const path = join(scratch, randomUUID() + ".mp4")
  try {
    await driver(tab).run("recording_start", { path, fps: 30, cursor: true }, signal)
    signal.throwIfAborted()
  } catch (error) {
    await rm(path, { force: true })
    throw error
  }
  const deadline = Date.now() + 10 * 60 * 1000
  let stopping = false
  // Leave headroom for frames still buffered by the encoder.
  const timer = setInterval(async () => {
    const file = await stat(path).catch(() => undefined)
    if (stopping || tab.recording?.path !== path) return
    if (Date.now() < deadline && (file?.size ?? 0) < 80 * 1024 * 1024) return
    stopping = true
    // A takeover finishes the recording itself. Other failures retry on the next tick.
    await tab.control
      .run(
        null,
        async () => {
          if (tab.recording?.path === path) await stopRecording(tab)
        },
        Infinity,
        tab.id
      )
      .catch((error) => {
        if (!(error instanceof BrowserPaused)) tab.error = "Recording could not be saved"
      })
    stopping = false
    publishSession(tab.control)
  }, 2000)
  tab.recording = { path, timer }
}

async function stopRecording(tab: Tab, signal = AbortSignal.timeout(15000)) {
  if (!tab.recording)
    throw new Error(
      "No recording is running. Recordings end at takeover, after 10 minutes or near 80 MiB. Check downloads for the video."
    )
  const { path, timer } = tab.recording
  clearInterval(timer)
  try {
    await driver(tab).run("recording_stop", {}, signal)
    const { size } = await stat(path)
    if (!size) throw new Error("The browser captured no frames")
    tab.recording = undefined
    return await artifact(tab, path, "recording.mp4", "video/mp4", size)
  } catch (error) {
    void salvageRecording(tab).catch(() => {})
    throw error
  }
}

function invalidateReferences(tab: Tab) {
  tab.refs = undefined
  return ++tab.snapshot
}

function driver(tab: Tab) {
  if (tab.closed) throw new Error("Tab closed")
  if (!tab.driver) {
    const instance = new AgentBrowser(
      tab.cdp.chrome,
      tab.id,
      { width: tab.width, height: tab.height },
      ({ method, params }, handled) => {
        const earlier = tab.inputHandled
        tab.inputHandled = handled.then(() => earlier)
        if (method !== "Input.dispatchMouseEvent") return
        if (params.x === tab.inputArrived?.marker) tab.inputArrived.resolve()
        moveCursor(tab, params.x, params.y, params.type === "mousePressed")
      },
      () => {
        if (tab.driver !== instance) return
        void salvageRecording(tab).catch(() => {})
        tab.driver = undefined
        invalidateReferences(tab)
      }
    )
    tab.driver = instance
  }
  return tab.driver
}

function clearUploads(tab: Tab) {
  for (const directory of tab.uploads) void rm(directory, { force: true, recursive: true })
  tab.uploads = []
}

function disposeTab(tab: Tab) {
  if (tab.closed) return
  tab.closed = true
  tabs.delete(tab.id)
  tab.cdp.emit("closed")
  void salvageRecording(tab).catch(() => {})
  tab.driver?.close()
  for (const viewer of tab.viewers.values()) viewer.socket.close(4404, "Tab closed")
  clearUploads(tab)
  publishSession(tab.control)
  if (!tabs.size) sleepWhenIdle()
}

let idle: NodeJS.Timeout | undefined
function sleepWhenIdle() {
  clearTimeout(idle)
  // Reuse a warm process for consecutive jobs, then release the profile and memory.
  idle = setTimeout(() => {
    void lifecycle
      .run(null, async () => {
        if (!tabs.size && !pending.size && browser) await (await browser).close()
      })
      .catch((error) => console.error("Browser cleanup failed", error))
  }, 3000)
  idle.unref()
}

async function closeTab(tab: Tab) {
  if (tab.recording) await stopRecording(tab).catch(() => {})
  await tab.cdp.chrome.send("Target.closeTarget", { targetId: tab.id })
  disposeTab(tab)
}

async function attach(chrome: Chromium, id: string, owner: Owner, opener?: string) {
  const { session, caller, user, control } = owner
  const parent = opener ? tabs.get(opener) : undefined
  const cdp = await chrome.attach(id)
  const tab: Tab = {
    id,
    session,
    caller,
    user,
    control,
    kept: false,
    finished: false,
    transfers: 0,
    privateWork: control.viewer !== null,
    unsaved: false,
    signInChanged: false,
    opener,
    cdp,
    closed: false,
    uploads: [],
    frames: new Set(),
    privateContexts: new Map(),
    privateFrames: new Map(),
    inputHandled: Promise.resolve(),
    viewers: new Map(),
    ...viewport,
    used: Date.now(),
    title: "New tab",
    loading: false,
    unseenLoad: false,
    canGoBack: false,
    canGoForward: false,
    metadataPending: false,
    snapshot: 0,
    reveal: Date.now(),
    keys: new Set(),
    buttons: new Set(),
  }
  tabs.set(tab.id, tab)
  cdp.on("Page.frameAttached", ({ frameId }) => tab.frames.add(frameId))
  cdp.on("Page.frameDetached", ({ frameId }) => tab.frames.delete(frameId))
  // agent-browser rejects references into a replaced iframe document itself.
  // Ads navigate iframes constantly, so only a new page resets them.
  cdp.on("Page.frameNavigated", ({ frame }) => {
    if (frame.parentId) return
    void sites.visit(frame.url)
    invalidateReferences(tab)
    tab.chooser = undefined
    tab.error = undefined
    tab.unsaved = false
    clearUploads(tab)
  })
  cdp.on(
    "Page.navigatedWithinDocument",
    () => void refreshMetadata(tab).then(() => publishSession(tab.control))
  )
  cdp.on("Page.frameStartedLoading", ({ frameId }) => {
    if (frameId !== id) return
    tab.loading = true
    tab.unseenLoad = true
  })
  cdp.on("Page.frameStoppedLoading", ({ frameId }) => {
    if (frameId !== id) return
    tab.loading = false
    const { viewer } = tab.control
    const stale = viewer ? tab.help?.prompt(viewer)?.attemptId : undefined
    if (viewer && stale) void offerSignIn(tab, viewer, stale)
    void refreshMetadata(tab).then(() => publishSession(tab.control))
  })
  cdp.on("Page.javascriptDialogOpening", ({ type, message, defaultPrompt }) => {
    tab.dialog = { type, message, defaultValue: defaultPrompt ?? "" }
    publishSession(tab.control)
  })
  cdp.on("Page.javascriptDialogClosed", () => {
    tab.dialog = undefined
  })
  cdp.on("Page.fileChooserOpened", ({ backendNodeId }) => {
    tab.chooser = backendNodeId
    publishSession(tab.control)
  })
  let documentRequest: string | undefined
  cdp.on("Network.requestWillBeSent", ({ frameId, type, requestId }) => {
    if (frameId === id && type === "Document") documentRequest = requestId
  })
  cdp.on("Network.responseReceived", ({ requestId, response }) => {
    if (requestId === documentRequest) tab.status = response.status
  })
  cdp.on("Network.loadingFailed", ({ requestId, canceled }) => {
    if (requestId !== documentRequest || canceled) return
    tab.error = "The site didn’t finish responding. Check what changed before trying again."
    publishSession(tab.control)
  })
  cdp.on("Inspector.targetCrashed", () => {
    tab.error = "The browser page crashed. Reload to recover."
    invalidateReferences(tab)
    publishSession(tab.control)
  })
  try {
    await Promise.all([
      hideLocation(cdp),
      cdp.send("Page.enable"),
      setupViewer(tab, cdp),
      cdp.send("Network.enable"),
      cdp.send("Page.addScriptToEvaluateOnNewDocument", {
        source: `(() => {
        if (!window.PublicKeyCredential) return
        for (const method of ["get","create"]) {
          const original = CredentialsContainer.prototype[method]
          CredentialsContainer.prototype[method] = function(options) {
            if(options?.publicKey) return Promise.reject(new DOMException("Use another sign-in method", "NotAllowedError"))
            return original.call(this, options)
          }
        }
        PublicKeyCredential.isConditionalMediationAvailable = async () => false
        PublicKeyCredential.isUserVerifyingPlatformAuthenticatorAvailable = async () => false
      })()`,
      }),
      cdp.send("Page.setInterceptFileChooserDialog", { enabled: true }),
      // Windows compete for one X focus. Keep every page focused.
      cdp.send("Emulation.setFocusEmulationEnabled", { enabled: true }),
      driver(tab).ready,
      parent && inheritLocale(cdp, parent.cdp),
    ])
    publishSession(tab.control)
    return tab
  } catch (error) {
    disposeTab(tab)
    throw error
  }
}

function dispatchInput(tab: Tab, stream: WebSocket, input: BrowserInput) {
  const send = (message: object) => stream.send(JSON.stringify(message))
  const down = input.action === "down"
  if (down || input.type === "text") tab.privateWork = true
  tab.input = stream
  const modifiers = () =>
    ["Alt", "Control", "Meta", "Shift"].reduce(
      (bits, key, index) => (tab.keys.has(key) ? bits | (1 << index) : bits),
      0
    )
  switch (input.type) {
    case "resetInput":
      for (const key of tab.keys) dispatchInput(tab, stream, { type: "key", action: "up", key })
      for (const button of tab.buttons) {
        const { x, y } = tab.cursor ?? { x: 0, y: 0 }
        dispatchInput(tab, stream, { type: "mouse", action: "up", button, x, y })
      }
      return
    case "copy":
      return send({ type: "input_read_clipboard" })
    case "text":
      return send({ type: "input_insert_text", text: input.text })
    case "key":
      if (input.key && down) tab.keys.add(input.key)
      else if (input.key) tab.keys.delete(input.key)
      return send({
        type: "input_keyboard",
        eventType: down ? "keyDown" : "keyUp",
        key: input.key,
        modifiers: modifiers(),
        text: down && input.key === "Enter" ? "\r" : undefined,
      })
    case "mouse":
    case "wheel": {
      const button = input.button ?? "left"
      const up = input.action === "up"
      if (down) tab.buttons.add(button)
      if (up) tab.buttons.delete(button)
      let eventType = "mouseMoved"
      if (input.type === "wheel") eventType = "mouseWheel"
      else if (down) eventType = "mousePressed"
      else if (up) eventType = "mouseReleased"
      const pressed = eventType === "mousePressed" || eventType === "mouseReleased"
      return send({
        type: "input_mouse",
        eventType,
        x: input.x,
        y: input.y,
        deltaX: input.deltaX,
        deltaY: input.deltaY,
        modifiers: modifiers(),
        button: pressed ? button : "none",
        buttons: (tab.buttons.has("left") ? 1 : 0) | (tab.buttons.has("right") ? 2 : 0),
        clickCount: input.clickCount ?? 1,
      })
    }
  }
}

async function resetInput(tab: Tab) {
  const signal = AbortSignal.timeout(5000)
  for (const key of tab.keys) await driver(tab).run("keyup", { key }, signal)
  for (const button of tab.buttons) await driver(tab).run("mouseup", { button }, signal)
  tab.keys.clear()
  tab.buttons.clear()
}

function publishSession(control: Control) {
  for (const tab of tabs.values()) {
    if (tab.control !== control) continue
    for (const view of tab.viewers.values()) view.publish()
  }
}

async function fit(tab: Tab, { width, height }: typeof viewport) {
  if (tab.width === width && tab.height === height) return
  await driver(tab).run("viewport", { width, height }, AbortSignal.timeout(5000))
  tab.width = width
  tab.height = height
}

function pagesOf(control: Control) {
  return [...tabs.values().filter((tab) => tab.control === control)]
}

async function answerWithin<T>(reply: Promise<T>, ms = 3000) {
  const timeout = Promise.withResolvers<never>()
  const timer = setTimeout(
    () =>
      timeout.reject(new Error("The page is not responding. Wait for it to load, then try again.")),
    ms
  )
  return Promise.race([reply, timeout.promise]).finally(() => clearTimeout(timer))
}

/** Waits until everything the person entered has reached the page. */
async function drainInput(tab: Tab) {
  if (!tab.input) return
  if (tab.input.readyState === WebSocket.OPEN) {
    // The driver forwards a viewer's input in order, so a marked pointer move comes last.
    const { promise, resolve } = Promise.withResolvers<void>()
    const { x, y } = tab.cursor ?? { x: 0, y: 0 }
    // The driver rounds long fractions, so mark the position with one it keeps exactly.
    const marker = Math.max(0, Math.floor(x) - 1) + Math.ceil(Math.random() * 1023) / 1024
    tab.inputArrived = { marker, resolve }
    dispatchInput(tab, tab.input, { type: "mouse", action: "move", x: marker, y })
    await answerWithin(promise)
  } else {
    // Input sent before the connection closed can still be on its way.
    tab.driver?.close()
    tab.driver = undefined
  }
  await answerWithin(tab.inputHandled)
  tab.input = undefined
}

const filledPrivateField = `[...document.querySelectorAll("input")].some(field => field.value && (
  field.matches(${JSON.stringify(privateField)}) ||
  getComputedStyle(field).webkitTextSecurity !== "none"))`

// Frames from other websites run in their own targets, outside the page's contexts.
function frameOwner(chrome: Chromium, targetId: string) {
  let target = chrome.targets.get(targetId)
  while (target?.type === "iframe") target = chrome.targets.get(target.parentId ?? "")
  return target && tabs.get(target.targetId)
}

function watchFrame(tab: Tab, targetId: string) {
  const watched = tab.privateFrames.get(targetId)
  if (watched) return watched
  const { chrome } = tab.cdp
  const frame = chrome.attach(targetId).then(async (page) => {
    await setupViewer(tab, page)
    return page
  })
  tab.privateFrames.set(targetId, frame)
  frame.catch(() => tab.privateFrames.delete(targetId))
  return frame
}

function watchFrames(tab: Tab) {
  const { chrome } = tab.cdp
  return chrome.targets
    .values()
    .filter(({ type, targetId }) => type === "iframe" && frameOwner(chrome, targetId) === tab)
    .map(({ targetId }) => ({ targetId, frame: watchFrame(tab, targetId) }))
    .toArray()
}

/** Closed shadow roots hide their fields from the page's own events, so follow each one directly. */
async function watchClosedRoots(page: Page, contextId: number) {
  const on = (objectId: string | undefined, functionDeclaration: string) =>
    page.send("Runtime.callFunctionOn", { objectId, functionDeclaration })
  for (;;) {
    const { result: host } = await page.send("Runtime.evaluate", {
      contextId,
      expression: "nextClosedHost()",
    })
    const { objectId } = host
    if (!objectId) return
    const { node } = await page.send("DOM.describeNode", { objectId, depth: 1, pierce: true })
    for (const { backendNodeId, shadowRootType } of node.shadowRoots ?? []) {
      if (shadowRootType !== "closed") continue
      const { object } = await page.send("DOM.resolveNode", {
        backendNodeId,
        executionContextId: contextId,
      })
      await on(object.objectId, "function () { watchRoot(this) }")
    }
    await on(objectId, "function () { closeHost(this) }")
  }
}

/** Asks every document someone typed in, and whether any answered true. */
async function anyDocument(tab: Tab, page: Page, expression: string) {
  const evaluate = (expression: string, contextId?: number) =>
    answerWithin(page.send("Runtime.evaluate", { contextId, expression }))
  // The page reports input as it happens. Its reply follows any report still in flight.
  await evaluate("0")
  const used = tab.privateContexts.get(page) ?? new Set()
  let found = false
  for (const contextId of used) {
    try {
      await answerWithin(watchClosedRoots(page, contextId))
      const { result } = await evaluate(expression, contextId)
      found ||= result.value !== false
    } catch (error) {
      if (used.has(contextId)) throw error
    }
  }
  return found
}

/** Runs a check on the page and its frames from other websites. */
async function anyFrame(tab: Tab, check: (page: Page) => Promise<boolean>) {
  if (await check(tab.cdp)) return true
  for (const { targetId, frame } of watchFrames(tab)) {
    try {
      if (await check(await answerWithin(frame))) return true
    } catch (error) {
      if (tab.cdp.chrome.targets.has(targetId)) throw error
    }
  }
  return false
}

/** Whether a field a person typed in still holds something private. */
async function hasPrivateInput(tab: Tab) {
  // A page nobody has used cannot hold private input, and may be too busy loading to answer.
  if (!tab.input && !tab.privateWork && tab.caller) return false
  await drainInput(tab)
  return anyFrame(tab, async (page) => {
    if (await anyDocument(tab, page, `holdsEntry(${helps(tab)})`)) return true
    if (page === tab.cdp) return false
    // A frame can be filled before it starts reporting.
    const { result } = await answerWithin(
      page.send("Runtime.evaluate", { expression: filledPrivateField })
    )
    return result.value !== false
  })
}

/** Whether the page shows a private value, wherever it was entered. */
async function showsSecret(tab: Tab, secrets: string[], source: Tab) {
  if (!secrets.length) return false
  const host = (page: Tab) => URL.parse(page.cdp.chrome.targets.get(page.id)?.url ?? "")?.hostname
  return anyFrame(tab, (page) => answerWithin(holdsSecret(page, secrets), 10000)).catch((error) => {
    // An unrelated page that is busy cannot have received the value.
    if (tab.privateWork || tab === source || host(tab) === host(source)) throw error
    return false
  })
}

/** Keeps a person's unfinished input safe from cleanup, but not a page they only clicked. */
async function refreshUnsaved(tab: Tab, check: "keepWork()" | "holdsWork()") {
  if (!tab.unsaved) return
  let held = false
  const noted = anyFrame(tab, async (page) => {
    held = (await anyDocument(tab, page, check)) || held
    return false
  })
  tab.unsaved = await noted.then(
    () => held,
    () => !tab.closed
  )
}

const secretsOf = (control: Control) =>
  [...(privateValues.get(control)?.values() ?? [])].flatMap((values) => [...values.values()])

/** A page that stays private can still be shared later, so its values are kept. */
function forgetSecrets(control: Control) {
  const entered = privateValues.get(control)
  for (const page of entered?.keys() ?? []) if (page.closed || page.caller) entered?.delete(page)
}

const pageUrl = (tab: Tab) => tab.cdp.chrome.targets.get(tab.id)?.url ?? ""
const identity = new Identity<Tab>(
  (pages) => readSnapshot(pages.map((tab) => ({ cdp: tab.cdp, url: pageUrl(tab) }))),
  pageUrl
)

/** Makes other conversations look again before acting on a website whose sign-in changed. */
async function noticeSignIns(session: string) {
  const controlled = [...controls].flatMap(([id, control]) => (control.paused ? [id] : []))
  for (const tab of await identity.enter(session, controlled, tabs.values())) {
    tab.signInChanged = true
    invalidateReferences(tab)
  }
}

async function finishPrivateWork() {
  if (browser) {
    // X11 has a second clipboard that middle-click pastes from any tab.
    const env = { DISPLAY: (await browser).display }
    await Promise.all(
      ["--primary", "--clipboard"].map((selection) =>
        run("xsel", [selection, "--clear"], { env, timeout: 2000 })
      )
    )
  }
}

async function beginControl(control: Control, session: string, viewer: string) {
  const changed = await control.begin(viewer, async () => {
    const known = noticeSignIns(session).catch(() => {})
    const ready = pagesOf(control).map(async (tab) => {
      if (tab.recording)
        await stopRecording(tab, AbortSignal.timeout(5000)).catch(() => {
          tab.error = "Recording could not be saved"
        })
      // An interrupted action's last input must not land in the person's work.
      if (!tab.dialog) await answerWithin(tab.inputHandled).catch(() => {})
      invalidateReferences(tab)
      tab.privateWork = false
      // Only what this person enters counts. A dialog or a busy page may delay the reply.
      if (tab.caller)
        for (const [page, used] of tab.privateContexts)
          for (const contextId of used)
            void page
              .send("Runtime.evaluate", { contextId, expression: "forgetEntries()" })
              .catch(() => {})
      watchFrames(tab)
    })
    await Promise.all([known, ...ready])
  })
  if (changed) awaitReturn(control, session, viewer)
  return changed
}

async function offerSignIn(tab: Tab, viewer: string, stale?: string) {
  const login = tab.help
  if (!login) return
  const offer = async () => {
    const current = login.prompt(viewer)?.attemptId
    // A new attempt empties the form the person may be filling.
    if (!current || current === stale) await login.start(viewer)
  }
  // An unsupported form can still be completed directly in the private viewer.
  await tab.control.run(viewer, offer, Infinity, tab.id).catch(() => {})
  publishSession(tab.control)
}

/** Any page waiting for help may be the one this person opens next. */
function offerSignIns(control: Control, viewer: string) {
  return new Map(pagesOf(control).map((tab) => [tab, offerSignIn(tab, viewer)]))
}

/** Ends control once its last page closed, because no page is left to return it from. */
async function releaseWithoutPages(control: Control, viewer: string) {
  if (pagesOf(control).length) return
  await control.release(viewer, async () => {
    await finishPrivateWork()
    forgetSecrets(control)
  })
}

async function signIn(tab: Tab, viewer: string | null, input: BrowserRequest) {
  const { control } = tab
  if (input.operation === "login") {
    if (viewer) throw new Error("Only the agent can request sign-in")
    if (tab.help) return
    const login = new Login(tab.cdp)
    // A gateway viewer always has a user prefix and a colon. While the worker
    // submits an assigned login, nobody may observe or interact with the page.
    const owner = randomUUID()
    await beginControl(control, tab.session, owner)
    try {
      const status = await login.useAssigned()
      if (status === "help") tab.help = login
    } catch (error) {
      if (error instanceof LoginsUnavailable) throw error
      await closeTab(tab)
    } finally {
      await control.release(owner, async () => {
        const secrets = [...login.secrets]
        login.secrets.clear()
        for (const page of pagesOf(control)) {
          const exposed = await showsSecret(page, secrets, tab)
            .then((shows) => shows || (page.privateWork && forgetHistory(page).then(() => false)))
            .catch(() => true)
          if (exposed) await closeTab(page)
          else page.privateWork = false
        }
        await finishPrivateWork()
      })
    }
    if (tab.closed) throw new Error("Sign-in could not finish privately. The page was closed.")
    return
  }

  const { attemptId, username, password, code } = input
  const login = tab.help
  if (!viewer || !attemptId || !login) throw new Error("This sign-in request has ended.")
  const attempt = control.run(
    viewer,
    async () => {
      if (input.operation === "cancelLogin")
        return login.cancel(viewer, attemptId) ? "cancelled" : "changed"
      try {
        return await login.submit(viewer, { attemptId, username, password, code })
      } catch {
        await closeTab(tab)
        throw new Error("Sign-in could not finish privately. The page was closed.")
      } finally {
        for (const secret of login.secrets) valuesIn(tab).set(secret, secret)
        login.secrets.clear()
      }
    },
    Infinity,
    tab.id
  )
  const status = await attempt.finally(() => releaseWithoutPages(control, viewer))
  publishSession(control)
  if (status === "changed")
    throw new Error("The sign-in page changed. Check the destination and try again.")
  if (status === "rejected")
    throw new Error("The site still needs you to sign in. Check your details.")
  if (status !== "help") await releaseControl(tab, viewer)
}

async function takeControl(tab: Tab, viewer: string, width?: number, height?: number) {
  if (!tab.viewers.has(viewer)) throw new Error("Connect the browser viewer first")
  await beginControl(tab.control, tab.session, viewer)
  await offerSignIns(tab.control, viewer).get(tab)
  if (width && height && !tab.dialog)
    await tab.control.run(viewer, () => fit(tab, { width, height }))
}

/** Leaves no way back to pages the agent was not given. */
async function forgetHistory(tab: Tab) {
  await answerWithin(tab.cdp.send("Page.resetNavigationHistory")).catch(async () => {
    const { entries } = await answerWithin(tab.cdp.send("Page.getNavigationHistory"))
    if (entries.length > 1)
      throw new Error("The page is still loading. Wait for it to load, then try again.")
  })
  await refreshMetadata(tab)
}

async function returnPage(tab: Tab, helped: boolean) {
  if (tab.privateWork || !tab.caller) await forgetHistory(tab)
  tab.cursor = undefined
  // A request nobody dealt with stays open, but its attempt ends with this person's control.
  tab.help = tab.help && !helped ? new Login(tab.cdp) : undefined
  await resetInput(tab)
  await fit(tab, viewport)
  invalidateReferences(tab)
  await refreshUnsaved(tab, "keepWork()")
  tab.privateWork = false
}

async function releaseControl(tab: Tab, viewer: string, share = false) {
  const released = await tab.control.release(viewer, async () => {
    const pages = pagesOf(tab.control)
    const returned = pages.filter((page) => page.caller || (share && page === tab))
    for (const page of returned) {
      if (page.dialog) throw new Error("Answer the dialog before returning control.")
      if (await hasPrivateInput(page))
        throw new Error(
          "Finish signing in or clear private fields, including any codes, before returning control."
        )
    }
    const secrets = secretsOf(tab.control)
    for (const page of returned)
      if (await showsSecret(page, secrets, tab))
        throw new Error(
          "A page still shows a password or code you entered. Clear it or leave that page before returning control."
        )
    for (const page of pages) {
      if (returned.includes(page)) await returnPage(page, page === tab || page.privateWork)
      else if (!page.dialog) await resetInput(page)
    }
    await finishPrivateWork()
    if (share && !tab.closed) tab.caller ??= tab.session
    forgetSecrets(tab.control)
  })
  if (share && (tab.closed || !tab.caller))
    throw new Error(
      released ? "The page closed before it was shared." : "Take control before sharing this page."
    )
}

async function expirePrivateWork(control: Control, session: string) {
  const pages = pagesOf(control)
  const callers = expired.get(session) ?? new Set()
  for (const { caller } of pages) if (caller) callers.add(caller)
  const secrets = secretsOf(control)
  const used = pages.find((page) => page.privateWork)
  for (const tab of pages) {
    // Keep a page the user opened, but take it back from the agent.
    if (tab.user && tab.privateWork) tab.caller = undefined
    const discard = tab.caller
      ? tab.privateWork ||
        !!tab.dialog ||
        (await showsSecret(tab, secrets, used ?? tab).catch(() => true))
      : await hasPrivateInput(tab).catch(() => true)
    if (!discard && tab.caller) await returnPage(tab, true).catch(() => closeTab(tab))
    if (discard) await closeTab(tab)
  }
  await finishPrivateWork()
  forgetSecrets(control)
  if (callers.size) expired.set(session, callers)
}

function awaitReturn(control: Control, session: string, viewer: string) {
  control.recover(
    viewer,
    () => pagesOf(control).some((tab) => tab.viewers.has(viewer)),
    () => expirePrivateWork(control, session)
  )
}

/** Call after removing a closed viewer connection from the tab. */
export function viewerDisconnected(tab: Tab, viewer: string) {
  if (tab.control.viewer !== viewer) return
  if (!tab.closed && !tab.dialog)
    void tab.control.run(viewer, () => resetInput(tab), Infinity, tab.id).catch(() => {})
  awaitReturn(tab.control, tab.session, viewer)
}

async function snapshotPage(
  tab: Tab,
  input: BrowserRequest,
  deadline: number,
  signal: AbortSignal
): Promise<Partial<BrowserResult>> {
  while (true) {
    await settle(tab, deadline, signal)
    try {
      return await readPage(tab, input, signal)
    } catch (error) {
      signal.throwIfAborted()
      // Reading again is safe only when the page itself navigated away mid-read.
      if (!tab.unseenLoad || tab.closed || tab.dialog || Date.now() >= deadline) throw error
    }
  }
}

async function readPage(
  tab: Tab,
  input: BrowserRequest,
  signal: AbortSignal
): Promise<Partial<BrowserResult>> {
  const scope = selector(tab, input.frame)
  const previous = tab.refs
  const snapshot = invalidateReferences(tab)
  const refs: References = previous ?? { version: snapshot, targets: new Map() }
  const extra: Partial<BrowserResult> = { tabId: tab.id, width: tab.width, height: tab.height }
  const command = (action: string, params: object) => driver(tab).run(action, params, signal)
  const options = { compact: true, urls: true }
  const show = (tree: string, ids: Record<string, unknown>, start: number) => {
    const limit = start + (input.observe ? 6000 : 20000)
    const line = tree.lastIndexOf("\n", limit)
    const end = tree.length > limit && line > start ? line + 1 : limit
    if (tree.length > end) extra.nextOffset = end
    extra.accessibilityTree = renderReferences(tree.slice(start, end), refs, ids)
  }

  const terms = input.operation === "snapshot" ? input.values : undefined
  if (terms || input.text || input.offset || scope) {
    // Partial reads leave the revision alone, so the next action still
    // reports every change since the last read of the whole page.
    const { snapshot: tree, refs: ids }: { snapshot: string; refs: Record<string, unknown> } =
      await command("snapshot", { ...options, selector: scope })
    const content = shortenData(tree)
    if (terms) {
      // All the terms in a confirmation must come from the same page state.
      const matches = terms.map((term) => findText(content, term))
      if (matches.includes("")) throw new Error("The page no longer shows all the quoted terms.")
      show(matches.join("\n"), ids, 0)
    } else show(input.text ? findText(content, input.text) : content, ids, input.offset ?? 0)
  } else {
    const read = async (full: boolean): Promise<Snapshot> =>
      (await command("snapshot", { ...options, delta: true, full })).snapshot
    let view = await read(!input.observe || refs.revision === undefined)
    let changedLine = 0
    if (view.kind !== "full") {
      const changes = renderChanges(view, refs)
      if (view.baseRevision === refs.revision && changes.length <= 6000)
        extra.accessibilityTree = changes
      else {
        if (view.kind === "delta") changedLine = view.treeChange.startLine
        view = await read(true)
      }
    }
    if (view.kind === "full") {
      prune(refs, view.refs)
      const content = shortenData(view.tree)
      const unchanged = content.split("\n", changedLine).join("\n")
      show(content, view.refs, changedLine ? unchanged.length + 1 : 0)
      if (changedLine)
        extra.accessibilityTree = `Page changed from line ${changedLine + 1}.\n${extra.accessibilityTree}`
      const { result: drawn } = await tab.cdp.send("Runtime.evaluate", {
        expression: `document.contentType === "application/pdf" || !!document.querySelector("canvas")`,
      })
      if (drawn.value)
        extra.accessibilityTree += "\nThis page also draws content that only a screenshot shows."
    }
    refs.revision = view.revision
  }

  if (input.includeImage || input.save) {
    const path = join(scratch, randomUUID() + ".png")
    try {
      await command("screenshot", { path })
      if (input.includeImage) extra.screenshot = await readFile(path, "base64")
      if (input.save)
        extra.artifact = await artifact(
          tab,
          path,
          "screenshot.png",
          "image/png",
          (await stat(path)).size
        )
    } finally {
      if (!extra.artifact) await rm(path, { force: true })
    }
  }
  signal.throwIfAborted()
  if (snapshot !== tab.snapshot) throw new Error("Snapshot interrupted. Take a fresh snapshot.")
  tab.refs = refs
  return extra
}

// Show a page once it loads. A page still loading after five seconds is shown
// as it is, and half of the remaining budget stays for the snapshot.
async function settle(tab: Tab, deadline: number, signal: AbortSignal) {
  if (!tab.unseenLoad) return
  tab.unseenLoad = false
  if (!tab.loading) return
  const timeout = AbortSignal.timeout(Math.max(0, Math.min(5000, (deadline - Date.now()) / 2)))
  try {
    for await (const [{ frameId }] of on(tab.cdp, "Page.frameStoppedLoading", {
      signal: AbortSignal.any([signal, timeout]),
    }))
      if (frameId === tab.id) return
  } catch {
    signal.throwIfAborted()
  }
}

function selector(tab: Tab, locator?: string) {
  if (!locator) return
  const trimmed = locator.trim()
  const key = trimmed.replace(/^aria-ref=/, "")
  const ref = tab.refs?.targets.get(key)
  if (ref) return "@" + ref
  if (/^(?:aria-ref=|(?:@|ref=)?e\d*$|\d+-e\d+$)/.test(trimmed))
    throw new Error("Element reference is stale. Take a fresh snapshot.")
  return locator
}

export async function upload(
  tab: Tab,
  files: string[],
  locator: string | undefined,
  signal: AbortSignal
) {
  if (locator) await driver(tab).run("upload", { selector: selector(tab, locator), files }, signal)
  else if (tab.chooser)
    await tab.cdp.send("DOM.setFileInputFiles", { backendNodeId: tab.chooser, files })
  else throw new Error("No file chooser is pending")
  tab.chooser = undefined
}

async function runAction(
  tab: Tab,
  input: BrowserRequest,
  signal: AbortSignal,
  deadline: number
): Promise<Partial<BrowserResult>> {
  await dragging
  // A popup shares its opener's window, and only the window's selected tab renders.
  await tab.cdp.send("Page.bringToFront")
  if (input.operation === "snapshot")
    return tab.dialog ? { tabId: tab.id } : snapshotPage(tab, input, deadline, signal)
  await setLocale(tab.cdp, input)
  const frame = selector(tab, input.frame)
  const agent = driver(tab)
  const extra: Partial<BrowserResult> = { tabId: tab.id }
  try {
    if (frame) await agent.run("frame", { selector: frame }, signal)
    Object.assign(extra, await perform(tab, input, signal, deadline))
  } finally {
    // The next action must not land in this frame, so a driver stuck in it is replaced.
    if (frame) await agent.run("mainframe").catch(() => agent.close())
  }
  signal.throwIfAborted()
  if ((input.observe || input.includeImage) && !tab.dialog && !tab.closed) {
    try {
      const { includeImage } = input
      const observation = await snapshotPage(
        tab,
        { operation: "snapshot", observe: true, includeImage },
        deadline,
        signal
      )
      return { ...observation, ...extra }
    } catch {
      extra.observationError = tab.closed
        ? "Action completed and this tab closed."
        : "Action completed. Refresh the snapshot before continuing."
    }
  }
  return extra
}

async function perform(
  tab: Tab,
  input: BrowserRequest,
  signal: AbortSignal,
  deadline: number
): Promise<Partial<BrowserResult>> {
  const command = (action: string, params: object = {}) => driver(tab).run(action, params, signal)
  const load = async (action: string, params?: object) => {
    tab.refs = undefined
    tab.error = undefined
    tab.status = undefined
    await command(action, params)
    if (tab.status && tab.status >= 400) tab.error = "Website returned HTTP " + tab.status + "."
    return { httpStatus: tab.status }
  }
  const locator = selector(tab, input.locator)
  const { x, y } = input
  switch (input.operation) {
    case "recordingStart":
      await startRecording(tab, signal)
      break
    case "recordingStop":
      return { artifact: await stopRecording(tab, signal) }
    case "open":
    case "navigate": {
      let address = input.url
      if (input.port)
        address = `${input.protocol ?? "http"}://localhost:${input.port}${input.path ?? "/"}`
      const located = input.latitude !== undefined || input.longitude !== undefined
      if (!address && input.operation === "open" && !located) break
      if (!address) throw new Error("Supply a URL or development server port")
      if (!/^[a-z][a-z0-9+.-]*:\/\//i.test(address)) {
        const local = /^(localhost|127\.0\.0\.1|\[::1\])(:|\/|$)/.test(address)
        address = `${local ? "http" : "https"}://${address}`
      }
      const url = new URL(address)
      if (!["http:", "https:"].includes(url.protocol))
        throw new Error("Only HTTP and HTTPS navigation is supported")
      const download = Promise.withResolvers<boolean>()
      const onDownload = ({ frameId }: { frameId: string }) => {
        if (frameId === tab.id) download.resolve(true)
      }
      tab.cdp.chrome.on("Browser.downloadWillBegin", onDownload)
      try {
        if (located) await shareLocation(tab.cdp, url, input)
        const loaded = await load("navigate", { url: url.href, waitUntil: "domcontentloaded" })
        if (located && !sharesLocation(tab.cdp))
          tab.error ??=
            "The website moved to a different address, so the location was not shared. Open the new address with the location."
        return loaded
      } catch (error) {
        if (located) await clearLocation(tab.cdp)
        // Chromium aborts a navigation that turns into a download, then announces the download.
        if (!(error instanceof Error && error.message.includes("net::ERR_ABORTED"))) throw error
        if (!(await Promise.race([download.promise, delay(500, false)]))) throw error
      } finally {
        tab.cdp.chrome.off("Browser.downloadWillBegin", onDownload)
      }
      break
    }
    case "close":
      await closeTab(tab)
      break
    case "click":
    case "hover": {
      const { button = "left", clickCount = 1 } = input
      const inputMode = tab.recording ? "human" : undefined
      if (locator)
        await command(input.operation, { selector: locator, button, clickCount, inputMode })
      else if (x !== undefined && y !== undefined) {
        await command("mousemove", { x, y, inputMode })
        if (input.operation === "click") {
          await command("mouse", { eventType: "mousePressed", x, y, button, clickCount })
          await command("mouse", { eventType: "mouseReleased", x, y, button, clickCount })
        }
      } else throw new Error("Supply one locator or both coordinates")
      break
    }
    case "type":
      if (input.text === undefined) throw new Error("Text is required")
      if (locator) {
        if (input.clear) await command("fill", { selector: locator, value: input.text })
        else await command("type", { selector: locator, text: input.text })
      } else {
        if (input.clear) await command("press", { key: "Control+a" })
        await command("inserttext", { text: input.text })
      }
      break
    case "press":
      if (!input.key) throw new Error("Key is required")
      await command("press", { key: [...(input.modifiers ?? []), input.key].join("+") })
      break
    case "scroll": {
      const { deltaX, deltaY } = input
      // Maps and canvases zoom or pan on real wheel events under the pointer.
      if (!locator && x !== undefined && y !== undefined)
        await command("wheel", { x, y, deltaX, deltaY })
      else await command("scroll", { selector: locator, x: deltaX, y: deltaY })
      break
    }
    case "check":
    case "uncheck":
      if (!locator) throw new Error("A locator is required")
      await command(input.operation, { selector: locator })
      break
    case "select":
      if (!locator || !input.values) throw new Error("A locator and values are required")
      return {
        selected: (await command("select", { selector: locator, values: input.values })).selected,
      }
    case "drag": {
      const { source, target, deltaX = 0, deltaY = 0 } = input
      if (source && target) {
        const ends = { source: selector(tab, source), target: selector(tab, target) }
        await drag(tab, signal, () => command("drag", ends))
        break
      }
      if (x === undefined || y === undefined || (!deltaX && !deltaY))
        throw new Error("Supply source and target, or x and y with a deltaX or deltaY distance")
      const start = { x, y, button: "left", clickCount: 1 }
      const end = { ...start, x: x + deltaX, y: y + deltaY }
      await drag(tab, signal, async () => {
        await command("mousemove", { x, y })
        await command("mouse", { eventType: "mousePressed", ...start })
        await command("mousemove", { x: end.x, y: end.y, steps: 10, duration: 100 })
        await command("mouse", { eventType: "mouseReleased", ...end })
      })
      break
    }
    case "upload":
      if (input.paths?.length) throw new Error("Transfer upload bytes through the file endpoint")
      await upload(tab, [], input.locator, signal)
      break
    case "waitFor":
      if (!locator && !input.text && !input.urlIncludes)
        throw new Error("Supply at least one wait condition")
      if (locator) await waitUntil(tab, { selector: locator, state: "attached" }, signal, deadline)
      if (input.text || input.urlIncludes) {
        const condition = `(() => {
            if(!location.href.includes(${JSON.stringify(input.urlIncludes ?? "")})) return false
            const text=${JSON.stringify(input.text ?? "")}
            const clean = s => s.toLowerCase().trim().replace(/\\s+/g," ")
            return !text || clean(document.body?.innerText??"").includes(clean(text)) ||
              [...document.querySelectorAll("[placeholder],[alt]")].some(el=>el.checkVisibility() && clean(el.placeholder||el.alt||"").includes(clean(text)))
          })()`
        await waitUntil(tab, { function: condition }, signal, deadline)
      }
      break
    case "dialog":
      if (!tab.dialog) throw new Error("No dialog is pending")
      // agent-browser queues this behind the navigation the dialog blocks.
      await tab.cdp.send("Page.handleJavaScriptDialog", {
        accept: !!input.accept,
        promptText: input.promptText,
      })
      break
    case "history": {
      const back = input.delta === -1
      const { currentIndex, entries } = await tab.cdp.send("Page.getNavigationHistory")
      if (!entries[currentIndex + (back ? -1 : 1)])
        throw new Error(`There is no page to go ${back ? "back" : "forward"} to`)
      return load(back ? "back" : "forward")
    }
    case "reload":
      return load("reload")
    default:
      throw new Error("Unsupported browser operation")
  }
  return {}
}

// Chromium starts a drag only in the active window, so other tabs must not
// take activation until it ends.
let dragging: Promise<unknown> = Promise.resolve()
function drag(tab: Tab, signal: AbortSignal, move: () => Promise<unknown>) {
  const run = dragging.then(async () => {
    signal.throwIfAborted()
    await tab.cdp.send("Page.bringToFront")
    await move()
  })
  dragging = run.catch(() => {})
  return run
}

// agent-browser finishes a wait even after its caller leaves. Short waits let
// a stopped one end without replacing the driver and losing its references.
async function waitUntil(tab: Tab, condition: object, signal: AbortSignal, deadline: number) {
  const agent = driver(tab)
  while (true) {
    signal.throwIfAborted()
    if (tab.control.paused) throw new BrowserPaused()
    const timeout = Math.max(1, Math.min(250, deadline - Date.now()))
    try {
      await agent.run("wait", { ...condition, timeout })
      return
    } catch (error) {
      const expired = error instanceof Error && error.message.startsWith("Wait timed out")
      if (!expired) throw error
      if (Date.now() >= deadline)
        throw new Error("Timed out waiting. Inspect the page to see its current state.")
    }
  }
}

function openTab(owner: Owner, signal: AbortSignal) {
  const opened = lifecycle.run(null, async () => {
    signal.throwIfAborted()
    const chrome = await chromium()
    signal.throwIfAborted()
    // Background tabs are hidden, which stops rendering and screenshots.
    const { targetId } = await chrome.send("Target.createTarget", {
      url: "about:blank",
      newWindow: true,
    })
    try {
      signal.throwIfAborted()
      const tab = await attach(chrome, targetId, owner)
      signal.throwIfAborted()
      return tab
    } catch (error) {
      await chrome.send("Target.closeTarget", { targetId }).catch(() => {})
      throw error
    }
  })
  return opened.finally(() => {
    if (!tabs.size) sleepWhenIdle()
  })
}

async function openManualTab(session: string, viewer: string, signal: AbortSignal) {
  const control = controlFor(session)
  const changed = await beginControl(control, session, viewer)
  try {
    const tab = await openTab({ session, user: userOf(viewer), control }, signal)
    awaitReturn(control, session, viewer)
    offerSignIns(control, viewer)
    return tab
  } catch (error) {
    if (changed) await control.release(viewer, async () => {})
    throw error
  }
}

function controlFor(session: string) {
  const existing = controls.get(session)
  if (existing) return existing
  const control = new Control(() => publishSession(control))
  controls.set(session, control)
  return control
}

/** Whether closing the page could lose something a person or a running task still needs. */
export function retained(tab: Tab) {
  return (
    !!tab.user ||
    (!!tab.help && !tab.finished) ||
    tab.kept ||
    (tab.unsaved && Date.now() - tab.used < unsavedTabMs) ||
    !!tab.recording ||
    tab.transfers > 0 ||
    tab.control.paused
  )
}

const progress = new WeakMap<Download, { received: number; at: number }>()

/**
 * Whether sleep would cut off work. Stalled downloads and idle viewers stop counting, so neither
 * keeps the agent awake forever.
 */
export function active() {
  const since = Date.now() - idleTabMs
  const transfers = new Map<Tab, number>()
  let downloading = false
  for (const download of pending.values()) {
    const { tab, received } = download
    transfers.set(tab, (transfers.get(tab) ?? 0) + 1)
    let last = progress.get(download)
    if (last?.received !== received) {
      last = { received, at: Date.now() }
      progress.set(download, last)
    }
    downloading ||= last.at > since
  }
  if (downloading) return true
  return tabs.values().some((tab) => {
    const uploading = tab.transfers > (transfers.get(tab) ?? 0)
    const controlled = tab.control.viewer !== null && tab.used > since
    return !!tab.recording || uploading || controlled
  })
}

async function finish(session: string, caller: string) {
  expired.get(session)?.delete(caller)
  const owned = [...tabs.values()].filter((tab) => tab.session === session && tab.caller === caller)
  const closing = owned.map(async (tab) => {
    tab.finished = true
    // A finished task records nothing more. The video joins the session's downloads.
    if (tab.recording)
      await tab.control.run(null, () => stopRecording(tab), Infinity, tab.id).catch(() => {})
    await refreshUnsaved(tab, "holdsWork()")
    if (retained(tab)) return
    const close = async () => {
      if (!tab.closed && !retained(tab)) await closeTab(tab)
    }
    // A takeover can win the page first. The sweep then closes it after handback.
    await tab.control.run(null, close, Infinity, tab.id).catch(() => {})
  })
  await Promise.all(closing)
}

async function closeSession(session: string, caller: string) {
  const whole = caller === session
  const owned = [...tabs.values()].filter(
    (tab) => tab.session === session && (whole || tab.caller === caller)
  )
  if (whole) owned.forEach(discardRecording)
  await Promise.all(owned.map(closeTab))
  if (!whole) return
  controls.delete(session)
  expired.delete(session)
  cancelDownloads(session)
  for (const [id, file] of artifacts) if (file.session === session) await artifacts.drop(id)
}

// The user's own pages are only chosen by ID, so unrelated work cannot replace them.
function findTab(session: string, caller: string, input: BrowserRequest, viewer: string | null) {
  if (input.tabId) return tabs.get(input.tabId)
  if (viewer) return
  return tabs.values().find((tab) => tab.session === session && tab.caller === caller && !tab.user)
}

export async function operate(
  session: string,
  input: BrowserRequest,
  viewer: string | null,
  signal: AbortSignal,
  caller: string
): Promise<BrowserResult> {
  signal.throwIfAborted()
  if (input.operation === "closeSession" || input.operation === "finish") {
    if (viewer) throw new Error("Only the owning session can close its tabs")
    await (input.operation === "finish" ? finish : closeSession)(session, caller)
    return result(session, caller, null)
  }
  switch (input.operation) {
    case "status":
      return result(session, caller, viewer)
    case "sites":
    case "clearSite":
    case "clearData":
    case "resetProfile": {
      if (!viewer) throw new Error("Managing browser data requires an administrator")
      const origins = await sites.manage(input, {
        lifecycle,
        pages: () => Array.from(tabs.values(), (t) => t.cdp.chrome.targets.get(t.id)?.url ?? ""),
        running: () => browser,
        launch: chromium,
      })
      return { available: true, tabs: [], sites: origins }
    }
  }
  let selected = findTab(session, caller, input, viewer)
  const opens =
    input.operation === "open"
      ? !!viewer || !selected || input.reuseExistingTab === false
      : input.operation === "navigate" && !selected && !input.tabId
  let release: (() => void) | undefined
  if (opens)
    release = await capacity.acquire(
      `${session}:${viewer ?? caller}`,
      signal,
      Math.min(input.timeoutMs ?? 4000, 4000)
    )
  else if (["open", "navigate", "history", "reload"].includes(input.operation))
    release = capacity.reserve()
  try {
    if (opens) {
      if (!viewer) admit(session, caller, input.operation)
      selected = viewer
        ? await openManualTab(session, viewer, signal)
        : await openTab({ session, caller, control: controlFor(session) }, signal)
      if (input.open === false) selected.reveal = 0
    }
    if (!selected || selected.session !== session || (viewer && !canView(selected, viewer)))
      throw new Error("Browser tab not found for this session")
    return await interact(selected, caller, viewer, input, signal)
  } finally {
    release?.()
  }
}

async function interact(
  tab: Tab,
  caller: string,
  viewer: string | null,
  input: BrowserRequest,
  signal: AbortSignal
) {
  const { session } = tab
  if (input.operation === "takeControl" || input.operation === "releaseControl") {
    if (!viewer) throw new Error("A human viewer is required")
    if (input.operation === "takeControl")
      await takeControl(tab, viewer, input.viewerWidth, input.viewerHeight)
    else await releaseControl(tab, viewer, input.shareTab)
    return result(session, caller, viewer, { tabId: tab.id })
  }
  // Anyone watching may end a recording without taking control.
  if (viewer && input.operation === "recordingStop") {
    const artifact = tab.recording
      ? await tab.control.run(null, () => stopRecording(tab), Infinity, tab.id)
      : undefined
    return result(session, caller, viewer, { tabId: tab.id, artifact })
  }
  if (viewer) {
    if (tab.control.viewer !== viewer) throw new Error("Take control before interacting")
    tab.privateWork = true
  } else {
    if (tab.caller !== caller) throw new Error("This tab belongs to another caller session")
    if (tab.user && input.operation === "close")
      throw new Error("The user opened this page. Ask them to close it.")
    tab.finished = false
  }
  if (input.operation === "open") {
    if (input.open !== false) tab.reveal = Date.now()
    tab.kept = input.keepOpen ?? tab.kept
  }
  tab.used = Date.now()
  if (
    input.operation === "login" ||
    input.operation === "submitLogin" ||
    input.operation === "cancelLogin"
  ) {
    await signIn(tab, viewer, input)
    return result(session, caller, viewer, { tabId: tab.id })
  }
  if (input.operation === "stopLoading") {
    // A navigation owns the mutation queue until it finishes. Stopping it
    // must interrupt Chromium directly instead of waiting behind it.
    await tab.cdp.send("Page.stopLoading")
    tab.loading = false
    tab.navigation?.abort()
    return result(session, caller, viewer, { tabId: tab.id })
  }
  const recording = input.operation === "recordingStart" || input.operation === "recordingStop"
  if (recording && viewer) throw new Error("Only the agent can record its tab")
  const budget = input.timeoutMs ?? (input.operation === "recordingStop" ? 120000 : 15000)
  const deadline = Date.now() + budget
  const execute = async (interrupted: AbortSignal) => {
    signal.throwIfAborted()
    if (tab.dialog && !["dialog", "snapshot", "close"].includes(input.operation))
      throw new Error("Answer the pending browser dialog first")
    if (!viewer) await noticeSignIns(tab.session)
    if (["open", "navigate", "reload", "snapshot"].includes(input.operation))
      tab.signInChanged = false
    else if (!viewer && tab.signInChanged && input.operation !== "close")
      throw new Error(
        "The sign-in for this website changed in another conversation. Take a fresh snapshot and check the account before continuing."
      )
    const stop = new AbortController()
    const finished = new AbortController()
    // agent-browser times out its own waits. Interrupting one would discard the tab's references.
    const expiry =
      input.operation === "waitFor" ? [] : [AbortSignal.timeout(Math.max(1, deadline - Date.now()))]
    const operation = AbortSignal.any([
      signal,
      interrupted,
      stop.signal,
      finished.signal,
      ...expiry,
    ])
    const navigation = ["open", "navigate", "history", "reload"].includes(input.operation)
    if (navigation) tab.navigation = stop
    const reply = Promise.withResolvers<Partial<BrowserResult>>()
    const opened = () => reply.resolve({ tabId: tab.id })
    const abort = () => reply.reject(operation.reason)
    if (!recording) tab.cdp.once("Page.javascriptDialogOpening", opened)
    operation.addEventListener("abort", abort, { once: true })
    const running = runAction(tab, input, operation, deadline)
    try {
      return await Promise.race([running, reply.promise])
    } catch (error) {
      if (!operation.aborted) throw error
      tab.control.interrupt(tab.id)
      if (input.operation === "waitFor") {
        // A wait stops by itself, which keeps the driver, its references and any recording.
        const settled = running.then(
          () => true,
          () => true
        )
        if (await Promise.race([settled, delay(1000, false)]))
          throw new Error("Browser operation interrupted. Inspect the page before retrying.")
      }
      invalidateReferences(tab)
      void salvageRecording(tab).catch(() => {})
      tab.driver?.close()
      tab.driver = undefined
      // The replacement driver cannot attach while a navigation is stalled.
      if (navigation || tab.loading) await tab.cdp.send("Page.stopLoading").catch(() => {})
      if (stop.signal.aborted) return { tabId: tab.id }
      throw new Error("Browser operation interrupted. Inspect the page before retrying.")
    } finally {
      tab.navigation = undefined
      operation.removeEventListener("abort", abort)
      tab.cdp.off("Page.javascriptDialogOpening", opened)
      // A dialog returns before the action ends. Stop the rest of it.
      finished.abort()
    }
  }
  try {
    const pending = tab.control.run(viewer, execute, deadline, tab.id)
    if (!viewer) publishSession(tab.control)
    const extra = await pending
    if (viewer) await releaseWithoutPages(tab.control, viewer)
    return result(session, caller, viewer, extra)
  } finally {
    tab.used = Date.now()
    publishSession(tab.control)
  }
}

export async function connectViewer(tab: Tab, viewer: string, ws: WebSocket) {
  ws.on("error", () => ws.terminate())
  if (tab.closed) return ws.close(4404, "Tab closed")
  const replaced = tab.viewers.get(viewer)
  const view: Viewer = { socket: ws, publish }
  tab.viewers.set(viewer, view)
  if (replaced) {
    replaced.socket.close(4409, "Viewer reconnected")
    if (tab.control.viewer === viewer)
      void tab.control.run(viewer, () => resetInput(tab), Infinity, tab.id).catch(() => {})
  }

  let watching: AbortController | undefined
  let stream: WebSocket | undefined
  let fps = 30
  let epoch = tab.control.epoch
  // agent-browser replays its last frame to a new connection, even one captured
  // during private control. Once a session has been private, relay only frames
  // captured after this time.
  let visibleSince = 0

  function unwatch() {
    watching?.abort()
    watching = undefined
    stream = undefined
    view.frame = undefined
  }

  async function watch() {
    const { signal } = (watching = new AbortController())
    visibleSince = tab.control.epoch ? Date.now() : 0
    // A popup shares its opener's window, and only the window's selected tab renders.
    void tab.cdp.send("Page.bringToFront").catch(() => {})
    try {
      const opened = await driver(tab).view(fps, signal)
      if (signal.aborted) return
      stream = opened
      opened.on("message", (raw) => relay(opened, raw))
      opened.on("close", () => {
        if (signal.aborted) return
        unwatch()
        setTimeout(publish, 250)
      })
    } catch {
      // The next status tick tries again.
      if (!signal.aborted) unwatch()
    }
  }

  function updateVisibility() {
    const visible = canView(tab, viewer)
    if (epoch !== tab.control.epoch) {
      epoch = tab.control.epoch
      visibleSince = Date.now()
    }
    if (!visible || fps === 0) unwatch()
    else if (!watching) void watch()
    return visible
  }

  function relay(source: WebSocket, raw: RawData) {
    if (ws.readyState !== WebSocket.OPEN || !updateVisibility() || source !== stream) return
    const message = JSON.parse(raw.toString())
    if (message.type === "clipboard" && tab.control.viewer === viewer) {
      ws.send(
        JSON.stringify(
          message.error
            ? { type: "error", message: "Cannot read selection" }
            : { type: "clipboard", text: message.text }
        )
      )
      return
    }
    if (message.type !== "frame") return
    if (message.metadata.timestamp <= visibleSince) {
      source.send(JSON.stringify({ type: "ack", seq: message.seq }))
      // A still page paints no new frame until something captures it.
      void tab.cdp
        .send("Page.captureScreenshot", { format: "jpeg", quality: 1, optimizeForSpeed: true })
        .catch(() => {})
      return
    }
    view.frame = message.seq
    ws.send(Buffer.from(message.data, "base64"))
    publish()
  }

  let previous = ""
  let published = 0
  function publish() {
    if (ws.readyState !== WebSocket.OPEN) return
    const canOperate = updateVisibility() && tab.control.ready(viewer)
    if (!canOperate) view.pointer = undefined
    const { tabs, downloads } = result(tab.session, "", viewer)
    const message = JSON.stringify({
      type: "state",
      state: state(tab, viewer),
      tabs,
      downloads,
      canOperate,
    })
    // Static pages still need traffic so viewers can detect a broken link.
    if (message === previous && Date.now() - published < 3500) return
    previous = message
    published = Date.now()
    ws.send(message)
  }

  let heard = Date.now()
  ws.on("pong", () => (heard = Date.now()))
  const status = setInterval(() => {
    // A lost network can leave the socket open and its viewer in control.
    if (Date.now() - heard > 15000) return ws.terminate()
    ws.ping()
    publish()
  }, 4000)
  publish()

  async function receive(data: RawData) {
    if (tab.viewers.get(viewer) !== view) return
    const input = zBrowserInput.parse(JSON.parse(data.toString()))
    if (input.type === "takeControl") return takeControl(tab, viewer).finally(publish)
    if (input.type === "releaseControl") return releaseControl(tab, viewer).finally(publish)
    if (input.type === "ack") {
      const previousFps = fps
      fps = input.fps ?? 30
      if (!fps || !previousFps) {
        updateVisibility()
        return
      }
      if (stream?.readyState !== WebSocket.OPEN) return
      if (fps !== previousFps) stream.send(JSON.stringify({ type: "config", maxFps: fps }))
      if (view.frame !== undefined) stream.send(JSON.stringify({ type: "ack", seq: view.frame }))
      return
    }
    if (stream?.readyState !== WebSocket.OPEN) return
    if (tab.dialog || tab.control.viewer !== viewer || !tab.control.ready(viewer)) return
    tab.used = Date.now()
    dispatchInput(tab, stream, input)
  }
  ws.on("message", (data) => {
    void receive(data).catch((error) => {
      if (ws.readyState === WebSocket.OPEN)
        ws.send(
          JSON.stringify({
            type: "error",
            message: error instanceof Error ? error.message : "Input failed",
          })
        )
    })
  })
  ws.on("close", () => {
    unwatch()
    clearInterval(status)
    if (tab.viewers.get(viewer) !== view) return
    tab.viewers.delete(viewer)
    viewerDisconnected(tab, viewer)
  })
}

const cleanup = setInterval(() => {
  for (const tab of tabs.values()) {
    if (retained(tab) || tab.control.busy(tab.id)) continue
    if (tab.finished || Date.now() - tab.used > idleTabMs) void closeTab(tab).catch(() => {})
  }
}, 60000)
cleanup.unref()

export async function shutdown() {
  clearInterval(cleanup)
  if (browser) await (await browser).close()
}
