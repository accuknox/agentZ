import { randomUUID } from "node:crypto"
import { on } from "node:events"
import { readFile, mkdir, rm, stat } from "node:fs/promises"
import { basename, join } from "node:path"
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
import { Control } from "./control"
import { renderReferences, renderChanges, type Snapshot, type References } from "./references"

const root = process.env.BROWSER_DATA ?? "/var/lib/browser"
export const scratch = "/tmp/browser"
const lifecycle = new Control()
const viewport = { width: 1280, height: 800 }
export const tabs = new Map<string, Tab>()
let browser: Promise<Chromium> | undefined
export const artifacts = new Map<string, { session: string; path: string; info: BrowserArtifact }>()
const maxArtifactBytes = 256 * 1024 * 1024
let artifactBytes = 0
export const maxFileBytes = 90 * 1024 * 1024
// The entrypoint holds an exclusive lock on the profile volume. Chromium's
// hostname-based lock survives a killed pod and prevents the new pod opening it.
await rm(join(root, "default", "SingletonLock"), { force: true })
await rm(scratch, { recursive: true, force: true })
await mkdir(scratch, { recursive: true, mode: 0o700 })
interface Viewer {
  socket: WebSocket
  publish: () => void
  frame?: number
  pointer?: boolean
}

export interface Tab {
  id: string
  session: string
  caller: string
  cdp: Page
  driver?: AgentBrowser
  recording?: { path: string; timer: NodeJS.Timeout }
  status?: number
  closed: boolean
  frames: Set<string>
  uploads: string[]
  control: Control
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
  privateContexts: Set<number>
  reveal: number
  cursor: NonNullable<BrowserTab["cursor"]>
  keys: Set<string>
  buttons: Set<NonNullable<BrowserInput["button"]>>
  navigation?: AbortController
}

function chromium() {
  browser ??= Chromium.launch(join(root, "default"))
    .then(prepare)
    .catch((error) => {
      browser = undefined
      throw error
    })
  return browser
}

async function prepare(chrome: Chromium) {
  chrome.once("closed", () => {
    for (const tab of tabs.values()) disposeTab(tab)
    browser = undefined
  })
  const downloads = new Map<string, { tab: Tab; name: string }>()
  chrome.on("Browser.downloadWillBegin", ({ guid, frameId, suggestedFilename }) => {
    const tab = tabs.get(frameId) ?? tabs.values().find((tab) => tab.frames.has(frameId))
    if (tab) downloads.set(guid, { tab, name: basename(suggestedFilename) })
  })
  chrome.on("Browser.downloadProgress", ({ guid, state, receivedBytes }) => {
    const file = join(scratch, guid)
    if (state === "inProgress") {
      if (receivedBytes > maxFileBytes)
        void chrome.send("Browser.cancelDownload", { guid }).catch(() => {})
      return
    }
    const download = downloads.get(guid)
    downloads.delete(guid)
    if (state !== "completed" || !download) {
      void rm(file, { force: true })
      return
    }
    void artifact(
      download.tab,
      file,
      download.name,
      "application/octet-stream",
      receivedBytes
    ).catch(() => {
      download.tab.error = "Download failed"
    })
  })
  chrome.on("Target.targetCreated", ({ targetInfo: { type, openerId, targetId } }) => {
    if (type !== "page" || !openerId) return
    const parent = tabs.get(openerId)
    if (!parent) return
    void attach(chrome, targetId, parent.session, parent.caller, parent.id).catch(() =>
      chrome.send("Target.closeTarget", { targetId }).catch(() => {})
    )
  })
  chrome.on("Target.targetDestroyed", ({ targetId }) => {
    const tab = tabs.get(targetId)
    if (tab) disposeTab(tab)
  })
  try {
    await Promise.all([
      chrome.send("Target.setDiscoverTargets", { discover: true }),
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

function state(tab: Tab, caller?: string): BrowserTab {
  const url = tab.cdp.chrome.targets.get(tab.id)?.url ?? "about:blank"
  return {
    id: tab.id,
    reveal: tab.reveal,
    cursor: tab.control.viewer || tab.recording ? undefined : tab.cursor,
    url: url.startsWith("data:") ? "data:" : url,
    title: tab.title,
    owner: tab.control.viewer ? "human" : "agent",
    ownedByCaller: caller === undefined ? undefined : tab.caller === caller,
    loading: tab.loading,
    canGoBack: tab.canGoBack,
    canGoForward: tab.canGoForward,
    openerTabId: tab.opener,
    width: tab.width,
    height: tab.height,
    fileChooser: !!tab.chooser,
    recording: !!tab.recording,
    dialog: tab.dialog,
    error: tab.error,
  }
}

export function result(
  session: string,
  caller: string,
  extra: Partial<BrowserResult> = {}
): BrowserResult {
  const pages: BrowserTab[] = []
  const downloads: BrowserArtifact[] = []
  for (const tab of tabs.values()) {
    if (tab.session === session) pages.push(state(tab, caller))
  }
  for (const file of artifacts.values()) {
    if (file.session === session) downloads.push(file.info)
  }
  return { available: true, tabs: pages, downloads, ...extra }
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

async function setupViewer(tab: Tab) {
  // The isolated world keeps the binding out of the page's JavaScript and
  // reports link transitions without a CDP request for each mouse move.
  const worldName = "agentz-viewer"
  await tab.cdp.send("Runtime.enable")
  await tab.cdp.send("Runtime.addBinding", {
    name: "agentzViewer",
    executionContextName: worldName,
  })
  await tab.cdp.send("Page.addScriptToEvaluateOnNewDocument", {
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
      const sensitive = new Set();
      const trackPrivateField = event => {
        if (!event.isTrusted) return;
        const field = event.composedPath()[0];
        if (!(field instanceof Element) || sensitive.has(field)) return;
        if (field.matches("input[type=password], [autocomplete=one-time-code], [autocomplete^=cc-]") ||
            getComputedStyle(field).webkitTextSecurity !== "none") {
          sensitive.add(field);
          agentzViewer("private");
        }
      };
      addEventListener("focusin", trackPrivateField, true);
      addEventListener("input", trackPrivateField, true);
      globalThis.hasPrivateInput = () => [...sensitive].some(field =>
        field.isConnected && (field.value ?? field.textContent)
      );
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

async function artifact(tab: Tab, file: string, fileName: string, mimeType: string, bytes: number) {
  if (bytes > maxFileBytes) {
    await rm(file, { force: true })
    throw new Error("Browser artifact exceeds 90 MiB")
  }
  const id = randomUUID()
  const info: BrowserArtifact = {
    id,
    fileName,
    mimeType,
    sizeBytes: bytes,
    url: `?artifact=${id}`,
  }
  artifacts.set(id, { session: tab.session, path: file, info })
  artifactBytes += bytes
  const evicted: string[] = []
  while (artifacts.size > 100 || artifactBytes > maxArtifactBytes) {
    const first = artifacts.entries().next().value
    if (!first) break
    artifacts.delete(first[0])
    artifactBytes -= first[1].info.sizeBytes
    evicted.push(first[1].path)
  }
  publishSession(tab.control)
  await Promise.all(evicted.map((path) => rm(path, { force: true })))
  return info
}

function discardRecording(tab: Tab) {
  if (!tab.recording) return
  clearInterval(tab.recording.timer)
  void rm(tab.recording.path, { force: true })
  tab.recording = undefined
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
  // Leave headroom for frames still buffered by the encoder.
  const timer = setInterval(async () => {
    const file = await stat(path).catch(() => undefined)
    if (tab.recording?.path !== path) return
    if (Date.now() < deadline && (file?.size ?? 0) < 80 * 1024 * 1024) return
    clearInterval(timer)
    try {
      await tab.control.run(
        null,
        async () => {
          if (tab.recording?.path === path) await stopRecording(tab)
        },
        Infinity,
        tab.id
      )
    } catch {
      tab.error = "Recording could not be saved"
    }
    publishSession(tab.control)
  }, 2000)
  tab.recording = { path, timer }
}

async function stopRecording(tab: Tab, signal = AbortSignal.timeout(15000)) {
  if (!tab.recording)
    throw new Error("No recording is running. Check downloads for completed videos.")
  const { path, timer } = tab.recording
  clearInterval(timer)
  try {
    await driver(tab).run("recording_stop", {}, signal)
    const { size } = await stat(path)
    if (!size) throw new Error("The browser captured no frames")
    tab.recording = undefined
    return await artifact(tab, path, "recording.mp4", "video/mp4", size)
  } catch (error) {
    if (tab.recording) {
      tab.driver?.close()
      discardRecording(tab)
    }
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
      (x, y, click) => moveCursor(tab, x, y, click),
      () => {
        if (tab.driver !== instance) return
        discardRecording(tab)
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
  discardRecording(tab)
  tab.driver?.close()
  for (const viewer of tab.viewers.values()) viewer.socket.close(4404, "Tab closed")
  clearUploads(tab)
  publishSession(tab.control)
  if (!tabs.size) {
    // Reuse a warm process for consecutive jobs, then release the profile and memory.
    setTimeout(() => {
      void lifecycle
        .run(null, async () => {
          if (!tabs.size && browser) await (await browser).close()
        })
        .catch((error) => console.error("Browser cleanup failed", error))
    }, 3000).unref()
  }
}

async function closeTab(tab: Tab) {
  await tab.cdp.chrome.send("Target.closeTarget", { targetId: tab.id })
  disposeTab(tab)
}

async function attach(
  chrome: Chromium,
  id: string,
  session: string,
  caller: string,
  opener?: string
) {
  const cdp = await chrome.attach(id)
  // Check and reserve the slot together, even when several popups open at once.
  let owned = 0
  for (const tab of tabs.values()) if (tab.caller === caller) owned++
  if (tabs.size >= 32 || owned >= 8)
    throw new Error("Browser tab limit reached. Close a tab or reuse an existing tab.")
  const tab: Tab = {
    id,
    session,
    caller,
    opener,
    cdp,
    closed: false,
    uploads: [],
    frames: new Set(),
    privateContexts: new Set(),
    control: tabs.values().find((item) => item.session === session)?.control ?? new Control(),
    viewers: new Map(),
    ...viewport,
    cursor: { x: 16, y: 16, click: false },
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
    invalidateReferences(tab)
    tab.chooser = undefined
    tab.error = undefined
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
  cdp.on("Network.responseReceived", ({ frameId, type, response }) => {
    if (frameId === id && type === "Document") tab.status = response.status
  })
  cdp.on("Inspector.targetCrashed", () => {
    tab.error = "The browser page crashed. Reload to recover."
  })
  cdp.on("Runtime.executionContextDestroyed", ({ executionContextId }) =>
    tab.privateContexts.delete(executionContextId)
  )
  cdp.on("Runtime.executionContextsCleared", () => tab.privateContexts.clear())
  cdp.on("Runtime.bindingCalled", ({ name, payload, executionContextId }) => {
    if (name !== "agentzViewer" || !tab.control.viewer) return
    if (payload === "private") {
      tab.privateContexts.add(executionContextId)
      return
    }
    const view = tab.viewers.get(tab.control.viewer)
    const pointer = payload === "1"
    if (!view || view.pointer === pointer || view.socket.readyState !== WebSocket.OPEN) return
    view.pointer = pointer
    const hint: BrowserCursorHint = { type: "cursor", pointer }
    view.socket.send(JSON.stringify(hint))
  })
  try {
    await Promise.all([
      cdp.send("Page.enable"),
      setupViewer(tab),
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
      driver(tab).run("viewport", { width: tab.width, height: tab.height }),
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
  const modifiers = () =>
    ["Alt", "Control", "Meta", "Shift"].reduce(
      (bits, key, index) => (tab.keys.has(key) ? bits | (1 << index) : bits),
      0
    )
  switch (input.type) {
    case "resetInput":
      for (const key of tab.keys) dispatchInput(tab, stream, { type: "key", action: "up", key })
      for (const button of tab.buttons) {
        const { x, y } = tab.cursor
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
        buttons:
          (tab.buttons.has("left") ? 1 : 0) |
          (tab.buttons.has("right") ? 2 : 0) |
          (tab.buttons.has("middle") ? 4 : 0),
        clickCount: input.clickCount ?? 1,
      })
    }
  }
}

async function resetInput(tab: Tab) {
  for (const key of tab.keys) await driver(tab).run("keyup", { key })
  for (const button of tab.buttons) await driver(tab).run("mouseup", { button })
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
  await driver(tab).run("viewport", { width, height })
  tab.width = width
  tab.height = height
}

async function takeControl(tab: Tab, viewer: string, width?: number, height?: number) {
  if (!tab.viewers.has(viewer)) throw new Error("Connect the browser viewer first")
  const changed = await tab.control.begin(viewer, async () => {
    for (const other of tabs.values()) {
      if (other.control !== tab.control) continue
      if (other.recording) await stopRecording(other)
      invalidateReferences(other)
    }
  })
  if (changed) publishSession(tab.control)
  if (width && height && !tab.dialog)
    await tab.control.run(viewer, () => fit(tab, { width, height }))
}

async function releaseControl(tab: Tab, viewer: string) {
  await tab.control.release(viewer, async () => {
    for (const other of tabs.values()) {
      if (other.control !== tab.control) continue
      if (other.dialog) throw new Error("Answer the dialog before returning control.")
      for (const contextId of other.privateContexts) {
        const { result } = await other.cdp.send("Runtime.evaluate", {
          contextId,
          expression: "hasPrivateInput()",
        })
        if (result.value !== false)
          throw new Error("Finish signing in or clear private fields before returning control.")
      }
      await resetInput(other)
      await fit(other, viewport)
      invalidateReferences(other)
    }
  })
  publishSession(tab.control)
}

async function snapshotPage(
  tab: Tab,
  input: BrowserRequest,
  deadline: number,
  signal: AbortSignal
): Promise<Partial<BrowserResult>> {
  await settle(tab, deadline, signal)
  const extra: Partial<BrowserResult> = { tabId: tab.id, width: tab.width, height: tab.height }
  const previous = tab.refs
  const snapshot = invalidateReferences(tab)
  const incremental =
    input.observe && previous?.revision !== undefined && !input.save && !input.includeImage
  const { snapshot: view }: { snapshot: Snapshot } = await driver(tab).run(
    "snapshot",
    { compact: true, urls: true, delta: true, full: !incremental },
    signal
  )
  signal.throwIfAborted()
  if (snapshot !== tab.snapshot) throw new Error("Snapshot interrupted. Take a fresh snapshot.")
  if (view.kind !== "full") {
    if (!previous || view.baseRevision !== previous.revision)
      return snapshotPage(tab, input, deadline, signal)
    extra.accessibilityTree = renderChanges(view, previous)
    if (extra.accessibilityTree.length > 6000) return snapshotPage(tab, input, deadline, signal)
    tab.refs = previous
    return extra
  }
  let content = view.tree.replace(/data:[^\s"'<>]+/g, "data:")
  if (input.text) {
    const needle = input.text.toLowerCase()
    content = content
      .split("\n")
      .filter((line) => line.toLowerCase().includes(needle))
      .join("\n")
  }
  const start = input.offset ?? 0
  const limit = start + (input.observe ? 6000 : 20000)
  const line = content.lastIndexOf("\n", limit)
  const end = content.length > limit && line > start ? line + 1 : limit
  if (content.length > end) extra.nextOffset = end
  const visible = content.slice(start, end)
  const rendered = renderReferences(
    visible,
    snapshot,
    view.refs,
    input.text || input.offset ? previous : undefined
  )
  extra.accessibilityTree = rendered.text
  if (input.includeImage || input.save) {
    const path = join(scratch, randomUUID() + ".png")
    try {
      await driver(tab).run("screenshot", { path }, signal)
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
  if (!input.text && !input.offset && !extra.nextOffset) rendered.refs.revision = view.revision
  tab.refs = rendered.refs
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
  const command = (action: string, params: object = {}) => driver(tab).run(action, params, signal)
  const locator = selector(tab, input.locator)
  const extra: Partial<BrowserResult> = { tabId: tab.id }
  // A popup shares its opener's window, and only the window's selected tab renders.
  await tab.cdp.send("Page.bringToFront")
  switch (input.operation) {
    case "recordingStart":
      await startRecording(tab, signal)
      break
    case "recordingStop":
      extra.artifact = await stopRecording(tab, signal)
      break
    case "open":
    case "navigate": {
      let address = input.url
      if (input.port)
        address = `${input.protocol ?? "http"}://localhost:${input.port}${input.path ?? "/"}`
      if (!address && input.operation === "open") break
      if (!address) throw new Error("Supply a URL or development server port")
      if (!/^[a-z][a-z0-9+.-]*:\/\//i.test(address)) {
        const local = /^(localhost|127\.0\.0\.1|\[::1\])(:|\/|$)/.test(address)
        address = `${local ? "http" : "https"}://${address}`
      }
      const url = new URL(address)
      if (!["http:", "https:"].includes(url.protocol))
        throw new Error("Only HTTP and HTTPS navigation is supported")
      tab.refs = undefined
      tab.error = undefined
      tab.status = undefined
      await command("navigate", { url: url.href, waitUntil: "domcontentloaded" })
      extra.httpStatus = tab.status
      if (tab.status && tab.status >= 400) tab.error = "Website returned HTTP " + tab.status + "."
      break
    }
    case "close":
      await closeTab(tab)
      break
    case "snapshot":
      if (tab.dialog) return extra
      return snapshotPage(tab, input, deadline, signal)
    case "click":
    case "hover": {
      const { x, y, button = "left", clickCount = 1 } = input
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
    case "scroll":
      await command("scroll", { selector: locator, x: input.deltaX, y: input.deltaY })
      break
    case "check":
    case "uncheck":
      if (!locator) throw new Error("A locator is required")
      await command(input.operation, { selector: locator })
      break
    case "select":
      if (!locator || !input.values) throw new Error("A locator and values are required")
      extra.selected = (
        await command("select", { selector: locator, values: input.values })
      ).selected
      break
    case "drag":
      await command("drag", {
        source: selector(tab, input.source),
        target: selector(tab, input.target),
      })
      break
    case "upload":
      if (input.paths?.length) throw new Error("Transfer upload bytes through the file endpoint")
      await upload(tab, [], input.locator, signal)
      break
    case "evaluate":
      if (!input.expression) throw new Error("Expression is required")
      extra.value = (await command("evaluate", { script: input.expression })).result
      if (Buffer.byteLength(JSON.stringify(extra.value ?? null)) > 64000)
        throw new Error("Evaluation result exceeds 64 KB")
      break
    case "waitFor":
      if (!locator && !input.text && !input.urlIncludes)
        throw new Error("Supply at least one wait condition")
      if (locator)
        await command("wait", {
          selector: locator,
          state: "attached",
          timeout: Math.max(1, deadline - Date.now()),
        })
      if (input.text || input.urlIncludes) {
        const condition = `(() => {
            if(!location.href.includes(${JSON.stringify(input.urlIncludes ?? "")})) return false
            const text=${JSON.stringify(input.text ?? "")}
            const clean = s => s.toLowerCase().trim().replace(/\\s+/g," ")
            return !text || clean(document.body?.innerText??"").includes(clean(text)) ||
              [...document.querySelectorAll("[placeholder],[alt]")].some(el=>el.checkVisibility() && clean(el.placeholder||el.alt||"").includes(clean(text)))
          })()`
        await command("wait", {
          function: condition,
          timeout: Math.max(1, deadline - Date.now()),
        })
      }
      break
    case "dialog":
      if (!tab.dialog) throw new Error("No dialog is pending")
      // agent-browser queues this behind the navigation the dialog blocks.
      await tab.cdp.send("Page.handleJavaScriptDialog", {
        accept: !!input.accept,
        promptText: input.promptText,
      })
      invalidateReferences(tab)
      break
    case "history":
      await command(input.delta === -1 ? "back" : "forward")
      break
    case "reload":
      await command("reload")
      break
    default:
      throw new Error("Unsupported browser operation")
  }
  signal.throwIfAborted()
  if (input.observe && !tab.dialog && !tab.closed) {
    try {
      const observation = await snapshotPage(
        tab,
        { operation: "snapshot", observe: true },
        deadline,
        signal
      )
      return { ...observation, ...extra }
    } catch {
      extra.observationError = "Action completed. Refresh the snapshot before continuing."
    }
  }
  return extra
}

function openTab(session: string, caller: string, signal: AbortSignal) {
  return lifecycle.run(null, async () => {
    signal.throwIfAborted()
    // A renderer with a live view can consume 256 MiB before the next action.
    if (tabs.size && process.availableMemory() < 256 * 1024 * 1024)
      throw new Error("Low browser memory. Close an unused tab or reuse an existing tab.")
    const chrome = await chromium()
    signal.throwIfAborted()
    // Background tabs are hidden, which stops rendering and screenshots.
    const { targetId } = await chrome.send("Target.createTarget", {
      url: "about:blank",
      newWindow: true,
    })
    try {
      signal.throwIfAborted()
      return await attach(chrome, targetId, session, caller)
    } catch (error) {
      await chrome.send("Target.closeTarget", { targetId }).catch(() => {})
      throw error
    }
  })
}

export async function operate(
  session: string,
  input: BrowserRequest,
  viewer: string | null,
  signal: AbortSignal,
  caller: string
): Promise<BrowserResult> {
  signal.throwIfAborted()
  if (input.operation === "closeSession") {
    if (viewer) throw new Error("Only the owning session can close its tabs")
    for (const tab of tabs.values())
      if (tab.session === session && (caller === session || tab.caller === caller))
        await closeTab(tab)
    return result(session, caller)
  }
  if (input.operation === "status") return result(session, caller)
  if (input.operation === "open" && viewer) throw new Error("Choose a tab opened by the agent")
  let selected = input.tabId
    ? tabs.get(input.tabId)
    : tabs.values().find((tab) => tab.session === session && tab.caller === caller)
  const opens =
    input.operation === "open"
      ? !selected || input.reuseExistingTab === false
      : input.operation === "navigate" && !selected && !input.tabId
  if (opens) {
    selected = await openTab(session, caller, signal)
    if (input.open === false) selected.reveal = 0
  }
  if (!selected || selected.session !== session)
    throw new Error("Browser tab not found for this session")
  const tab = selected
  if (input.operation === "open" && input.open !== false && tab.caller === caller)
    tab.reveal = Date.now()
  tab.used = Date.now()
  if (input.operation === "takeControl" || input.operation === "releaseControl") {
    if (!viewer) throw new Error("A human viewer is required")
    if (input.operation === "takeControl")
      await takeControl(tab, viewer, input.viewerWidth, input.viewerHeight)
    else await releaseControl(tab, viewer)
    return result(session, caller, { tabId: tab.id })
  }
  if (!viewer && tab.caller !== caller)
    throw new Error("This tab belongs to another caller session")
  if (viewer && tab.control.viewer !== viewer) throw new Error("Take control before interacting")
  if (input.operation === "stopLoading") {
    // A navigation owns the mutation queue until it finishes. Stopping it
    // must interrupt Chromium directly instead of waiting behind it.
    await tab.cdp.send("Page.stopLoading")
    tab.loading = false
    tab.navigation?.abort()
    return result(session, caller, { tabId: tab.id })
  }
  const recording = input.operation === "recordingStart" || input.operation === "recordingStop"
  if (recording && viewer) throw new Error("Only the agent can record its tab")
  const budget = input.timeoutMs ?? (input.operation === "recordingStop" ? 120000 : 15000)
  const deadline = Date.now() + budget
  const execute = async () => {
    signal.throwIfAborted()
    if (tab.dialog && !["dialog", "snapshot", "close"].includes(input.operation))
      throw new Error("Answer the pending browser dialog first")
    const stop = new AbortController()
    const finished = new AbortController()
    // agent-browser times out its own waits. Interrupting one would discard the tab's references.
    const expiry =
      input.operation === "waitFor" ? [] : [AbortSignal.timeout(Math.max(1, deadline - Date.now()))]
    const operation = AbortSignal.any([signal, stop.signal, finished.signal, ...expiry])
    const navigation = ["open", "navigate", "history", "reload"].includes(input.operation)
    if (navigation) tab.navigation = stop
    const reply = Promise.withResolvers<Partial<BrowserResult>>()
    const opened = () => reply.resolve({ tabId: tab.id })
    const abort = () => reply.reject(operation.reason)
    if (!recording) tab.cdp.once("Page.javascriptDialogOpening", opened)
    operation.addEventListener("abort", abort, { once: true })
    try {
      return await Promise.race([runAction(tab, input, operation, deadline), reply.promise])
    } catch (error) {
      if (!operation.aborted) throw error
      tab.control.interrupt(tab.id)
      invalidateReferences(tab)
      discardRecording(tab)
      tab.driver?.close()
      tab.driver = undefined
      if (navigation || tab.loading) await tab.cdp.send("Page.stopLoading").catch(() => {})
      if (input.operation === "evaluate")
        void tab.cdp.send("Runtime.terminateExecution").catch(() => {})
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
    return result(session, caller, await pending)
  } finally {
    publishSession(tab.control)
  }
}

export async function connectViewer(tab: Tab, viewer: string, ws: WebSocket) {
  ws.on("error", () => ws.terminate())
  const stream = await driver(tab).view()
  stream.on("close", () => ws.close())
  if (ws.readyState !== WebSocket.OPEN) return stream.terminate()
  // A popup shares its opener's window, and only the window's selected tab renders.
  void tab.cdp.send("Page.bringToFront").catch(() => {})

  const previousViewer = tab.control.viewer
  if (previousViewer && previousViewer !== viewer && viewer.includes(":")) {
    // The gateway prefixes each viewer ID with the authenticated user ID.
    const user = viewer.slice(0, viewer.lastIndexOf(":"))
    const previousUser = previousViewer.slice(0, previousViewer.lastIndexOf(":"))
    if (previousUser === user) {
      const connected = tabs
        .values()
        .some((other) => other.control === tab.control && other.viewers.has(previousViewer))
      if (!connected) tab.control.viewer = viewer
    }
  }
  const replaced = tab.viewers.get(viewer)
  if (replaced) {
    replaced.socket.close(4409, "Viewer reconnected")
    if (tab.control.viewer === viewer)
      void tab.control.run(viewer, () => resetInput(tab)).catch(() => {})
  }
  const view: Viewer = { socket: ws, publish }
  tab.viewers.set(viewer, view)
  stream.on("message", (raw) => {
    const message = JSON.parse(raw.toString())
    if (
      message.type === "clipboard" &&
      tab.control.viewer === viewer &&
      ws.readyState === WebSocket.OPEN
    ) {
      ws.send(
        JSON.stringify(
          message.error
            ? { type: "error", message: "Cannot read selection" }
            : { type: "clipboard", text: message.text }
        )
      )
      return
    }
    if (message.type !== "frame" || ws.readyState !== WebSocket.OPEN) return
    view.frame = message.seq
    ws.send(Buffer.from(message.data, "base64"))
    publish()
  })
  let previous = ""
  let published = 0
  function publish() {
    if (ws.readyState !== WebSocket.OPEN) return
    const canOperate = tab.control.ready(viewer)
    if (!canOperate) view.pointer = undefined
    const message = JSON.stringify({
      type: "state",
      state: state(tab),
      tabs: tabs
        .values()
        .filter((other) => other.session === tab.session)
        .map((other) => state(other))
        .toArray(),
      downloads: artifacts
        .values()
        .filter((file) => file.session === tab.session)
        .map((file) => file.info)
        .toArray(),
      canOperate,
    })
    // Static pages still need traffic so viewers can detect a broken link.
    if (message === previous && Date.now() - published < 3500) return
    previous = message
    published = Date.now()
    ws.send(message)
  }
  const status = setInterval(publish, 4000)
  publish()
  async function receive(data: RawData) {
    if (tab.viewers.get(viewer) !== view || stream.readyState !== WebSocket.OPEN) return
    const input = zBrowserInput.parse(JSON.parse(data.toString()))
    if (input.type === "ack") {
      if (view.frame !== undefined) stream.send(JSON.stringify({ type: "ack", seq: view.frame }))
      return
    }
    if (input.type === "takeControl") return takeControl(tab, viewer).finally(publish)
    if (input.type === "releaseControl") return releaseControl(tab, viewer).finally(publish)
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
    stream.close()
    clearInterval(status)
    if (tab.viewers.get(viewer)?.socket !== ws) return
    tab.viewers.delete(viewer)
    if (tab.control.viewer === viewer) {
      void tab.control.run(viewer, () => resetInput(tab)).catch(() => {})
    }
  })
}

const cleanup = setInterval(() => {
  for (const tab of tabs.values())
    if (!tab.viewers.size && Date.now() - tab.used > 5 * 60 * 1000)
      void closeTab(tab).catch(() => {})
}, 60000)
cleanup.unref()

export async function shutdown() {
  clearInterval(cleanup)
  if (browser) await (await browser).close()
}
