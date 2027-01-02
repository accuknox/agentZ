import { execFile } from "node:child_process"
import { rm } from "node:fs/promises"
import { join } from "node:path"
import { promisify } from "node:util"
import { Capacity } from "./capacity"
import { Chromium, type Viewport } from "./chromium"
import { Control } from "./control"
import { trackDownloads } from "./downloads"
import { driver, invalidateReferences, salvageRecording, stopRecording } from "./driver"
import { inPage } from "./fields"
import { hideLocation, inheritLocale } from "./locale"
import { refusePasskeys } from "./page-scripts"
import { frameOwner, watchFrame, watchPage } from "./privacy"
import {
  pending,
  publishSession,
  refreshMetadata,
  root,
  scratch,
  tabs,
  type Owner,
  type Tab,
} from "./tabs"

const run = promisify(execFile)

const profile = join(root, "default")
// The entrypoint holds an exclusive lock on the profile volume. Chromium's
// hostname-based lock survives a killed pod and prevents the new pod opening it.
await rm(join(profile, "SingletonLock"), { force: true })

const lifecycle = new Control()
const unsavedTabMs = 30 * 60 * 1000
export const idleTabMs = 5 * 60 * 1000
const warmMs = 60 * 1000
export const viewport: Viewport = { width: 1280, height: 800, deviceScaleFactor: 1 }
let browser: Promise<Chromium> | undefined

export const capacity = new Capacity({
  pages: () => tabs.size,
  async reclaim() {
    let oldest: Tab | undefined
    for (const tab of tabs.values()) {
      if (retained(tab, idleTabMs) || tab.control.busy(tab.id)) continue
      if (!tab.finished && Date.now() - tab.used < idleTabMs) continue
      if (!oldest || tab.used < oldest.used) oldest = tab
    }
    if (oldest) await closeTab(oldest)
  },
})

/** Whether closing the page could lose something a person or a running task still needs. */
export function retained(tab: Tab, unattended = unsavedTabMs) {
  const unused = Date.now() - tab.used
  if (tab.kept || tab.recording || tab.uploading || tab.control.paused) return true
  if (tab.help && !tab.finished) return true
  if (tab.unsaved && unused < unsavedTabMs) return true
  if (pending.values().some((download) => download.tab === tab)) return true
  const watched = tab.viewers.values().some(({ screencast }) => screencast)
  return !!tab.user && (watched || unused < unattended)
}

function chromium() {
  browser ??= Chromium.launch(profile)
    .then(prepare)
    .catch((error) => {
      browser = undefined
      throw error
    })
  return browser
}

async function prepare(chrome: Chromium) {
  trackDownloads(chrome, sleepWhenIdle)
  chrome.once("closed", () => {
    for (const tab of tabs.values()) disposeTab(tab)
    browser = undefined
  })
  chrome.on("Target.targetCreated", ({ targetInfo: { type, openerId, targetId } }) => {
    if (type === "page" && openerId) openPopup(chrome, targetId, tabs.get(openerId))
    if (type !== "iframe") return
    const tab = frameOwner(chrome, targetId)
    if (tab?.control.paused) watchFrame(tab, targetId)
  })
  chrome.on("Target.targetInfoChanged", ({ targetInfo: { targetId } }) => {
    const tab = tabs.get(targetId)
    if (tab) publishSession(tab.control)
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

/** Keeps a popup that a tab opened, if there is room for it. */
function openPopup(chrome: Chromium, targetId: string, parent?: Tab) {
  const close = () => chrome.send("Target.closeTarget", { targetId }).catch(() => {})
  if (!parent) return void close()
  const release = capacity.admitPopup(`${parent.session}:${parent.user ?? parent.caller}`)
  if (!release) {
    parent.error = "The browser could not open another popup. Try again shortly."
    publishSession(parent.control)
    return void close()
  }
  void attach(chrome, targetId, parent, parent, parent)
    .catch(close)
    .finally(() => setTimeout(release, 5000).unref())
}

async function attach(
  chrome: Chromium,
  id: string,
  { session, caller, user, control }: Owner,
  { width, height, deviceScaleFactor }: Viewport,
  opener?: Tab
) {
  const cdp = await chrome.attach(id)
  const tab: Tab = {
    id,
    session,
    caller,
    user,
    control,
    opener: opener?.id,
    cdp,
    width,
    height,
    deviceScaleFactor,
    title: "New tab",
    loading: false,
    unseenLoad: false,
    canGoBack: false,
    canGoForward: false,
    metadataPending: false,
    kept: false,
    finished: false,
    closed: false,
    used: Date.now(),
    reveal: Date.now(),
    snapshot: 0,
    frames: new Set(),
    uploading: 0,
    uploads: [],
    viewers: new Map(),
    keys: new Map(),
    buttons: new Set(),
    inputHandled: Promise.resolve(),
    touched: false,
    unsaved: false,
    privateWork: control.viewer !== null,
    privateContexts: new Map(),
    privateFrames: new Map(),
    signInChanged: false,
  }
  tabs.set(id, tab)
  // Ready by the time the page is, without holding it up.
  driver(tab)
  followPage(tab)
  try {
    await Promise.all([
      hideLocation(cdp),
      cdp.send("Page.enable"),
      watchPage(tab, cdp),
      cdp.send("Network.enable"),
      cdp.send("Page.addScriptToEvaluateOnNewDocument", { source: inPage(refusePasskeys) }),
      cdp.send("Page.setInterceptFileChooserDialog", { enabled: true }),
      // Windows compete for one X focus. Keep every page focused.
      cdp.send("Emulation.setFocusEmulationEnabled", { enabled: true }),
      cdp.resize(id, tab),
      opener && inheritLocale(cdp, opener.cdp),
    ])
    publishSession(control)
    return tab
  } catch (error) {
    disposeTab(tab)
    throw error
  }
}

/** Keeps what the tab reports in step with its page. */
function followPage(tab: Tab) {
  const { id, cdp, control } = tab
  const publish = () => publishSession(control)
  const refresh = () => void refreshMetadata(tab).then(publish)

  cdp.on("Page.frameAttached", ({ frameId }) => tab.frames.add(frameId))
  cdp.on("Page.frameDetached", ({ frameId }) => tab.frames.delete(frameId))
  // agent-browser rejects references into a replaced iframe document itself.
  // Ads navigate iframes constantly, so only a new page resets them.
  cdp.on("Page.frameNavigated", ({ frame }) => {
    if (frame.parentId) return
    invalidateReferences(tab)
    tab.chooser = undefined
    tab.error = undefined
    tab.unsaved = false
    clearUploads(tab)
  })
  cdp.on("Page.navigatedWithinDocument", refresh)
  cdp.on("Page.frameStartedLoading", ({ frameId }) => {
    if (frameId !== id) return
    tab.loading = true
    tab.unseenLoad = true
    publish()
  })
  cdp.on("Page.frameStoppedLoading", ({ frameId }) => {
    if (frameId !== id) return
    tab.loading = false
    const { viewer } = control
    const stale = viewer ? tab.help?.prompt(viewer)?.attemptId : undefined
    if (viewer && stale) void offerSignIn(tab, viewer, stale)
    refresh()
  })
  cdp.on("Page.javascriptDialogOpening", ({ type, message, defaultPrompt }) => {
    tab.dialog = { type, message, defaultValue: defaultPrompt ?? "" }
    publish()
  })
  cdp.on("Page.javascriptDialogClosed", () => {
    tab.dialog = undefined
    publish()
  })
  cdp.on("Page.fileChooserOpened", ({ backendNodeId }) => {
    tab.chooser = backendNodeId
    publish()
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
    publish()
  })
  cdp.on("Inspector.targetCrashed", () => {
    tab.error = "The browser page crashed. Reload to recover."
    invalidateReferences(tab)
    publish()
  })
}

/** Starts the form a person can answer for a page that waits for a sign-in. */
export async function offerSignIn(tab: Tab, viewer: string, stale?: string) {
  const login = tab.help
  if (!login) return
  const offer = async () => {
    const current = login.prompt(viewer)?.attemptId
    // A new attempt empties the form the person may be filling.
    if (!current || current === stale) await login.start(viewer)
  }
  // An unsupported form can still be completed directly in the private viewer.
  await tab.control.run(viewer, offer, tab.id).catch(() => {})
  publishSession(tab.control)
}

export function openTab(owner: Owner, signal: AbortSignal, size = viewport) {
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
      const tab = await attach(chrome, targetId, owner, size)
      signal.throwIfAborted()
      return tab
    } catch (error) {
      await chrome.send("Target.closeTarget", { targetId }).catch(() => {})
      throw error
    }
  })
  return opened.finally(sleepWhenIdle)
}

export async function fit(tab: Tab, size: Viewport) {
  if (
    tab.width === size.width &&
    tab.height === size.height &&
    tab.deviceScaleFactor === size.deviceScaleFactor
  )
    return
  await tab.cdp.resize(tab.id, size)
  Object.assign(tab, size)
  publishSession(tab.control)
  await Promise.all(tab.viewers.values().map(({ screencast }) => screencast?.resize(size)))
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
  sleepWhenIdle()
}

export async function closeTab(tab: Tab) {
  if (tab.recording) await stopRecording(tab).catch(() => {})
  await tab.cdp.chrome.send("Target.closeTarget", { targetId: tab.id })
  disposeTab(tab)
}

let idle: NodeJS.Timeout | undefined
/** Keeps a warm process for the next request, then releases the profile and memory. */
function sleepWhenIdle() {
  if (tabs.size) return
  clearTimeout(idle)
  const sleep = async () => {
    if (!tabs.size && !pending.size) await closeBrowser()
  }
  idle = setTimeout(() => {
    lifecycle.run(null, sleep).catch((error) => console.error("Browser cleanup failed", error))
  }, warmMs).unref()
}

export async function closeBrowser() {
  await (await browser)?.close()
}

/** Middle-click pastes from a second X11 clipboard that every tab shares. */
export async function clearClipboards() {
  if (!browser) return
  const env = { DISPLAY: (await browser).display }
  await Promise.all(
    ["--primary", "--clipboard"].map((selection) =>
      run("xsel", [selection, "--clear"], { env, timeout: 2000 })
    )
  )
}
