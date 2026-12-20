import { spawn } from "node:child_process"
import { once } from "node:events"
import { createReadStream } from "node:fs"
import { pipeline } from "node:stream/promises"
import { setTimeout as delay } from "node:timers/promises"
import { createServer } from "node:http"
import { timingSafeEqual, randomUUID } from "node:crypto"
import { readFile, mkdir, rm, writeFile, stat, open, rename } from "node:fs/promises"
import { basename, join } from "node:path"
import {
  chromium,
  type BrowserContext,
  type Page,
  type CDPSession,
  type Dialog,
  type FileChooser,
  type Request,
} from "playwright-core"
import { WebSocketServer, WebSocket, type RawData } from "ws"
import { z } from "zod"
import { zBrowserRequest, zBrowserInput } from "../config/lib/gateway/client/zod.gen"
import type {
  BrowserRequest,
  BrowserResult,
  BrowserTab,
  BrowserProfile,
  BrowserArtifact,
  BrowserDiagnostic,
  BrowserPreset,
  BrowserInput,
  BrowserCursorHint,
} from "../config/lib/gateway/client/types.gen"
import { ChromiumActions } from "./chromium-actions"
import { Control } from "./control"
import { Recording } from "./recording"
import { renderReferences, type References } from "./references"

const root = process.env.BROWSER_DATA ?? "/var/lib/browser"
const scratch = "/tmp/browser"
const port = 4098
const agentTokenPath = process.env.BROWSER_TOKEN_PATH ?? "/var/run/agentz/browser/token"
const gatewayTokenPath =
  process.env.BROWSER_GATEWAY_TOKEN_PATH ?? "/var/run/agentz/browser/gateway-token"
const epoch = randomUUID()
const profileControl = new Control()
const tabs = new Map<string, Tab>()
const contexts = new Map<string, Promise<BrowserContext>>()
const artifacts = new Map<string, { session: string; path: string; info: BrowserArtifact }>()
const maxArtifactBytes = 256 * 1024 * 1024
let artifactBytes = 0
// Playwright rejects in-memory uploads at or above 50 MiB.
const maxUploadBytes = 50_000_000
const maxUploadRequestBytes = maxUploadBytes + 1024 * 1024
// A small window keeps a network round trip from blocking every frame.
const frameWindow = 6
const presets: BrowserPreset[] = [
  { id: "iphone-se", label: "iPhone SE", width: 375, height: 667 },
  { id: "iphone-xr", label: "iPhone XR", width: 414, height: 896 },
  { id: "iphone-12-pro", label: "iPhone 12 Pro", width: 390, height: 844 },
  {
    id: "iphone-14-pro-max",
    label: "iPhone 14 Pro Max",
    width: 430,
    height: 932,
  },
  { id: "pixel-7", label: "Pixel 7", width: 412, height: 915 },
  {
    id: "samsung-galaxy-s8-plus",
    label: "Samsung Galaxy S8+",
    width: 360,
    height: 740,
  },
  {
    id: "samsung-galaxy-s20-ultra",
    label: "Samsung Galaxy S20 Ultra",
    width: 412,
    height: 915,
  },
  { id: "ipad-mini", label: "iPad Mini", width: 768, height: 1024 },
  { id: "ipad-air", label: "iPad Air", width: 820, height: 1180 },
  { id: "ipad-pro", label: "iPad Pro", width: 1024, height: 1366 },
  { id: "surface-pro-7", label: "Surface Pro 7", width: 912, height: 1368 },
  { id: "surface-duo", label: "Surface Duo", width: 540, height: 720 },
  { id: "galaxy-z-fold-5", label: "Galaxy Z Fold 5", width: 344, height: 882 },
  {
    id: "asus-zenbook-fold",
    label: "Asus Zenbook Fold",
    width: 853,
    height: 1280,
  },
  {
    id: "samsung-galaxy-a51-71",
    label: "Samsung Galaxy A51/71",
    width: 412,
    height: 914,
  },
  { id: "nest-hub", label: "Nest Hub", width: 1024, height: 600 },
  { id: "nest-hub-max", label: "Nest Hub Max", width: 1280, height: 800 },
]
const profiles = new Map<string, BrowserProfile>([
  ["default", { id: "default", name: "Default", incognito: false }],
  ["incognito", { id: "incognito", name: "Incognito", incognito: true }],
])
const profileFile = join(root, "profiles.json")
await mkdir(root, { recursive: true, mode: 0o700 })
await rm(scratch, { recursive: true, force: true })
await mkdir(scratch, { recursive: true, mode: 0o700 })
// The agent shares the pod network namespace, so Xvfb serves only its socket file in this
// container's /tmp, never TCP or abstract sockets. A non-root Xvfb cannot create the directory.
await mkdir("/tmp/.X11-unix", { recursive: true, mode: 0o700 })
const xvfb = spawn("Xvfb", ["-displayfd", "3", "-nolisten", "tcp", "-nolisten", "local"], {
  stdio: ["ignore", "ignore", "ignore", "pipe"],
})
xvfb.once("exit", (code, signal) => {
  console.error(`Xvfb exited with ${signal ?? code}`)
  process.exit(1)
})
const [display] = await once(xvfb.stdio[3]!, "data")
process.env.DISPLAY = `:${String(display).trim()}`
const catalogFile = await open(profileFile, "a+", 0o600)
const saved = await catalogFile.readFile("utf8")
await catalogFile.close()
const catalog = z
  .object({
    profiles: z
      .array(
        z.object({
          id: z.uuid(),
          name: z.string().min(1).max(48),
          incognito: z.literal(false),
        })
      )
      .max(22),
    defaultProfileId: z.string(),
  })
  .parse(JSON.parse(saved || '{"profiles":[],"defaultProfileId":"default"}'))
for (const profile of catalog.profiles) profiles.set(profile.id, profile)
let defaultProfileId = profiles.has(catalog.defaultProfileId) ? catalog.defaultProfileId : "default"

interface Viewer {
  socket: WebSocket
  publish: () => void
  captureWidth: number
  captureHeight: number
  inFlight: { bytes: number; sent: number }[]
  latency?: number
  slowFrames: number
  inFlightBytes: number
  pending: Buffer | null
  pointer?: boolean
}

interface Tab {
  id: string
  session: string
  caller: string
  profile: string
  page: Page
  chromium: ChromiumActions
  cdp: CDPSession
  control: Control
  viewers: Map<string, Viewer>
  refs?: References
  diagnostics: BrowserDiagnostic[]
  dialog: Dialog | null
  chooser: FileChooser | null
  recording: Recording | null
  width: number
  height: number
  zoom: number
  colorScheme: BrowserTab["colorScheme"]
  used: number
  error?: string
  opener?: string
  title: string
  loading: boolean
  canGoBack: boolean
  canGoForward: boolean
  metadataPending: boolean
  metadataUpdated: number
  snapshot: number
  cast: Promise<void>
  castConfig: string
  tracksPointer?: boolean
  frame: Buffer | null
  reveal: number
  cursor: NonNullable<BrowserTab["cursor"]>
  keys: Set<string>
  buttons: Set<NonNullable<BrowserInput["button"]>>
  stop?: () => void
}

async function credentials() {
  // Read projected Secret files again after kubelet replaces the projection.
  const [agent, gateway] = await Promise.all([readFile(agentTokenPath), readFile(gatewayTokenPath)])
  if (!agent.length || !gateway.length || agent.equals(gateway))
    throw new Error("Browser credentials are missing or invalid")
  return { agent, gateway }
}

function authorized(header = "", host = "", token: Buffer) {
  let hostname: string
  try {
    hostname = new URL(`http://${host}`).hostname
  } catch {
    return false
  }
  if (!["127.0.0.1", "localhost", "[::1]", process.env.BROWSER_HOST].includes(hostname))
    return false
  if (!header.startsWith("Bearer ")) return false
  const supplied = Buffer.from(header.slice("Bearer ".length))
  return supplied.length === token.length && timingSafeEqual(supplied, token)
}

function context(profile: string, session: string) {
  const selected = profiles.get(profile)
  if (!selected) throw new Error("Browser profile not found")
  const key = selected.incognito ? `${profile}:${session}` : profile
  const existing = contexts.get(key)
  if (existing) return existing

  const directory = selected.incognito ? join(scratch, randomUUID()) : join(root, profile)
  const dispose = () => {
    if (contexts.get(key) === pending) contexts.delete(key)
    if (selected.incognito) void rm(directory, { recursive: true, force: true }).catch(() => {})
  }
  // Chromium refuses a profile lock left by a worker that exited uncleanly, permanently once the
  // pod hostname changes. The worker is the volume's only writer and runs one browser per profile.
  const pending = Promise.all(
    ["SingletonLock", "SingletonCookie", "SingletonSocket"].map((name) =>
      rm(join(directory, name), { force: true })
    )
  )
    .then(() =>
      chromium.launchPersistentContext(directory, {
        headless: false,
        chromiumSandbox: true,
        // Cloudflare rejects clearances from clients advertising navigator.webdriver.
        args: ["--disable-blink-features=AutomationControlled"],
        // The worker closes contexts before exiting so profile writes finish.
        handleSIGINT: false,
        handleSIGTERM: false,
        viewport: { width: 1280, height: 800 },
        acceptDownloads: true,
        env: Object.fromEntries(
          Object.entries(process.env).filter(
            ([name, value]) => value !== undefined && !/proxy/i.test(name)
          )
        ),
      })
    )
    .then((browser) => {
      browser.on("close", dispose)
      return browser
    })
  contexts.set(key, pending)
  void pending.catch(dispose)
  return pending
}

// Headed Chromium exits with its last window. The page it launches with keeps the window
// open and never becomes a tab.
function unused(browser: BrowserContext) {
  return browser.pages().length <= 1
}

function moveCursor(tab: Tab, x: number, y: number, click: boolean) {
  tab.cursor = {
    x: Math.max(0, Math.min(x, tab.width - 1)),
    y: Math.max(0, Math.min(y, tab.height - 1)),
    click,
  }
  tab.recording?.cursor(tab.cursor, !tab.control.viewer)
}

function state(tab: Tab): BrowserTab {
  const url = tab.page.url()
  return {
    id: tab.id,
    reveal: tab.reveal,
    cursor: tab.cursor,
    sessionId: tab.session,
    profileId: tab.profile,
    url: url.startsWith("data:") ? "data:" : url,
    title: tab.title,
    owner: tab.control.viewer ? "human" : "agent",
    generation: tab.control.generation,
    loading: tab.loading,
    canGoBack: tab.canGoBack,
    canGoForward: tab.canGoForward,
    visible: tab.viewers.size > 0,
    openerTabId: tab.opener,
    width: tab.width,
    height: tab.height,
    zoom: tab.zoom,
    colorScheme: tab.colorScheme,
    recording: tab.recording !== null,
    fileChooser: tab.chooser !== null,
    dialog: tab.dialog
      ? {
          type: tab.dialog.type(),
          message: tab.dialog.message(),
          defaultValue: tab.dialog.defaultValue(),
        }
      : undefined,
    error: tab.error,
  }
}

function result(
  session: string,
  caller: string,
  extra: Partial<BrowserResult> = {}
): BrowserResult {
  return {
    available: true,
    epoch,
    presets,
    tabs: [...tabs.values()]
      .filter((tab) => tab.session === session)
      .map((tab) => ({ ...state(tab), ownedByCaller: tab.caller === caller })),
    profiles: [...profiles.values()],
    defaultProfileId,
    downloads: [...artifacts.values()]
      .filter((file) => file.session === session)
      .map((file) => file.info),
    ...extra,
  }
}

async function refreshMetadata(tab: Tab) {
  if (tab.dialog || tab.metadataPending || Date.now() - tab.metadataUpdated < 400) return
  tab.metadataPending = true
  tab.metadataUpdated = Date.now()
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

function report(tab: Tab, kind: BrowserDiagnostic["kind"], text: string) {
  tab.diagnostics.push({
    kind,
    text: text.replace(/data:[^\s"'<>]+/g, "data:").slice(0, 2000),
    timestamp: new Date().toISOString(),
  })
  if (tab.diagnostics.length > 200) tab.diagnostics.shift()
}

function sendFrame(viewer: Viewer, frame: Buffer) {
  if (viewer.socket.readyState !== WebSocket.OPEN) return
  if (viewer.socket.bufferedAmount > 8 * 1024 * 1024) {
    viewer.socket.close(4408, "Viewer is too slow")
    return
  }
  // Leave room for a large frame when the window is empty. Otherwise cap
  // both the number and size of frames a slow viewer has yet to consume.
  if (
    viewer.inFlight.length >= (viewer.slowFrames >= 2 ? 1 : frameWindow) ||
    (viewer.inFlight.length && viewer.inFlightBytes + frame.length > 512 * 1024)
  ) {
    viewer.pending = frame
    return
  }
  viewer.pending = null
  viewer.inFlight.push({ bytes: frame.length, sent: performance.now() })
  viewer.inFlightBytes += frame.length
  viewer.socket.send(frame)
}

async function trackPointer(tab: Tab) {
  // The isolated world keeps the binding out of the page's JavaScript and
  // reports link transitions without a CDP request for each mouse move.
  const worldName = "agentz-pointer"
  await tab.cdp.send("Runtime.enable")
  await tab.cdp.send("Runtime.addBinding", {
    name: "agentzPointer",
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
      let active;
      const hint = (pointer) => {
        if (active === pointer) return;
        active = pointer;
        agentzPointer(pointer ? "1" : "0");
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
  if (bytes > maxArtifactBytes) {
    await rm(file, { force: true })
    throw new Error("Browser artifact exceeds 256 MiB")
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
  await Promise.all(evicted.map((path) => rm(path, { force: true })))
  return info
}

async function attach(
  page: Page,
  session: string,
  profile: string,
  caller: string,
  opener?: string
) {
  const cdp = await page.context().newCDPSession(page)
  await cdp.send("Page.enable")
  // Check and reserve the slot together, even when several popups open at once.
  const current = [...tabs.values()]
  if (current.length >= 32 || current.filter((tab) => tab.caller === caller).length >= 8)
    throw new Error("Browser tab limit reached. Close a tab or reuse an existing tab.")
  const tab: Tab = {
    id: randomUUID(),
    page,
    session,
    caller,
    profile,
    opener,
    cdp,
    chromium: new ChromiumActions(cdp, page),
    control: current.find((item) => item.session === session)?.control ?? new Control(),
    viewers: new Map(),
    diagnostics: [],
    dialog: null,
    chooser: null,
    recording: null,
    width: 1280,
    height: 800,
    cursor: { x: 16, y: 16, click: false },
    zoom: 1,
    colorScheme: "system",
    used: Date.now(),
    title: "New tab",
    loading: false,
    canGoBack: false,
    canGoForward: false,
    metadataPending: false,
    metadataUpdated: 0,
    snapshot: 0,
    cast: Promise.resolve(),
    castConfig: "",
    frame: null,
    reveal: Date.now(),
    keys: new Set(),
    buttons: new Set(),
  }
  tabs.set(tab.id, tab)
  // History API updates keep the document and its element references alive.
  cdp.on("Page.frameNavigated", ({ frame }) => {
    tab.snapshot++
    tab.chooser = null
    if (frame.parentId) return
    tab.refs = undefined
    if (!tab.viewers.size) tab.frame = null
  })
  page.on("framedetached", () => {
    tab.snapshot++
    tab.chooser = null
  })
  page.on("request", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) tab.loading = true
  })
  page.on("domcontentloaded", () => {
    tab.metadataUpdated = 0
    void refreshMetadata(tab)
    tab.loading = false
    if (tab.zoom !== 1) void zoom(tab, tab.zoom).catch(() => {})
  })
  page.on("load", () => {
    tab.loading = false
  })
  page.on("dialog", (dialog) => {
    tab.dialog = dialog
    for (const view of tab.viewers.values()) view.publish()
  })
  page.on("filechooser", (chooser) => {
    tab.chooser = chooser
    for (const view of tab.viewers.values()) view.publish()
  })
  page.on("console", (message) => report(tab, "console", message.text()))
  page.on("pageerror", (error) => report(tab, "console", error.message))
  page.on("requestfailed", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) tab.loading = false
    report(
      tab,
      "network",
      `${request.method()} ${request.url().split("?")[0]} ${request.failure()?.errorText}`
    )
  })
  page.on("response", (response) => {
    const request = response.request()
    if (request.isNavigationRequest() && request.frame() === page.mainFrame())
      tab.error =
        response.status() >= 400 ? `Website returned HTTP ${response.status()}.` : undefined
    report(tab, "network", `${response.status()} ${response.url().split("?")[0]}`)
  })
  page.on("crash", () => {
    tab.error = "The browser page crashed. Reload to recover."
  })
  page.on("popup", (popup) => {
    void attach(popup, session, profile, caller, tab.id).catch(() => popup.close().catch(() => {}))
  })
  page.on("close", () => {
    tabs.delete(tab.id)
    if (profiles.get(tab.profile)?.incognito) {
      const browser = page.context()
      // Serialize the emptiness check with creation of new tabs.
      void profileControl
        .run(null, async () => {
          if (unused(browser)) await browser.close()
        })
        .catch(() => {})
    }
    for (const viewer of tab.viewers.values()) viewer.socket.close(4404, "Tab closed")
    tab.recording?.discard()
  })
  page.on("download", (download) => {
    void (async () => {
      const file = join(scratch, randomUUID())
      let size: number
      try {
        size = (await stat(await download.path())).size
        if (size > maxArtifactBytes) throw new Error("Browser download exceeds 256 MiB")
        await download.saveAs(file)
      } catch (error) {
        await rm(file, { force: true })
        throw error
      } finally {
        await download.delete().catch(() => {})
      }
      await artifact(
        tab,
        file,
        basename(download.suggestedFilename()),
        "application/octet-stream",
        size
      )
    })().catch((error) => report(tab, "network", String(error)))
  })
  tab.cdp.on("Page.screencastFrame", (frame) => {
    void tab.cdp.send("Page.screencastFrameAck", { sessionId: frame.sessionId }).catch(() => {})
    const recording = tab.recording
    if (!tab.viewers.size && !recording) return
    const data = Buffer.from(frame.data, "base64")
    tab.frame = data
    for (const viewer of tab.viewers.values()) sendFrame(viewer, data)
    recording?.frame(data, tab.width, tab.height, frame.metadata.timestamp)
  })
  tab.cdp.on("Runtime.bindingCalled", ({ name, payload }) => {
    if (name !== "agentzPointer" || !tab.control.viewer) return
    const view = tab.viewers.get(tab.control.viewer)
    const pointer = payload === "1"
    if (!view || view.pointer === pointer || view.socket.readyState !== WebSocket.OPEN) return
    view.pointer = pointer
    const hint: BrowserCursorHint = { type: "cursor", pointer }
    view.socket.send(JSON.stringify(hint))
  })
  await tab.chromium.start().catch(() => {})
  return tab
}

async function resetInput(tab: Tab) {
  for (const key of tab.keys) await tab.page.keyboard.up(key).catch(() => {})
  for (const button of tab.buttons) await tab.page.mouse.up({ button }).catch(() => {})
  tab.keys.clear()
  tab.buttons.clear()
}

type Motion = BrowserInput & Required<Pick<BrowserInput, "x" | "y">>
type MotionBatch = { inputs: Motion[]; generation: number }

function isMotion(input: BrowserInput, dragging: boolean): input is Motion {
  if (input.x === undefined || input.y === undefined) return false
  return input.type === "wheel" || (input.type === "mouse" && input.action === "move" && !dragging)
}

// Only adjacent moves or scrolls in the same direction at the same target can merge.
// A key, click or drag ends the batch.
function appendMotion(inputs: Motion[], input: Motion) {
  const previous = inputs[inputs.length - 1]
  if (input.type === "mouse" && previous.type === "mouse") {
    inputs[inputs.length - 1] = input
    return true
  }
  if (
    input.type === "wheel" &&
    previous.type === "wheel" &&
    previous.x === input.x &&
    previous.y === input.y &&
    Math.sign(previous.deltaX ?? 0) === Math.sign(input.deltaX ?? 0) &&
    Math.sign(previous.deltaY ?? 0) === Math.sign(input.deltaY ?? 0)
  ) {
    previous.deltaX = (previous.deltaX ?? 0) + (input.deltaX ?? 0)
    previous.deltaY = (previous.deltaY ?? 0) + (input.deltaY ?? 0)
    return true
  }
  if (inputs.length >= 8) return false
  inputs.push(input)
  return true
}

async function dispatchInput(tab: Tab, input: BrowserInput, motion?: Motion[]) {
  tab.used = Date.now()
  if (input.type === "resetInput") {
    await resetInput(tab)
    return
  }
  if (input.type === "text" && input.text !== undefined) {
    await tab.page.keyboard.insertText(input.text)
    return
  }
  if (input.type === "key" && input.key) {
    if (input.action === "up") {
      await tab.page.keyboard.up(input.key)
      tab.keys.delete(input.key)
    } else {
      await tab.page.keyboard.down(input.key)
      tab.keys.add(input.key)
    }
    return
  }
  if (motion) {
    const modifiers =
      (tab.keys.has("Alt") ? 1 : 0) |
      (tab.keys.has("Control") ? 2 : 0) |
      (tab.keys.has("Meta") ? 4 : 0) |
      (tab.keys.has("Shift") ? 8 : 0)
    // A wheel acknowledgement can take a full frame. Dispatch in order on
    // one CDP session, then drain the whole batch before the next input.
    const sent = motion.map(({ type, x, y, deltaX, deltaY }) => {
      if (tab.cursor.x !== x || tab.cursor.y !== y || tab.cursor.click) moveCursor(tab, x, y, false)
      return tab.cdp.send("Input.dispatchMouseEvent", {
        type: type === "wheel" ? "mouseWheel" : "mouseMoved",
        x,
        y,
        ...(type === "wheel" && { deltaX: deltaX ?? 0, deltaY: deltaY ?? 0 }),
        modifiers,
      })
    })
    const failed = (await Promise.allSettled(sent)).find((result) => result.status === "rejected")
    if (failed) throw failed.reason
    return
  }
  if (input.type === "wheel") {
    await tab.page.mouse.wheel(input.deltaX ?? 0, input.deltaY ?? 0)
    return
  }
  if (input.type === "mouse" && input.x !== undefined && input.y !== undefined) {
    moveCursor(tab, input.x, input.y, input.action === "down")
    await tab.page.mouse.move(input.x, input.y)
    if (input.action === "down") {
      await tab.page.mouse.down({
        button: input.button,
        clickCount: input.clickCount,
      })
      tab.buttons.add(input.button ?? "left")
    }
    if (input.action === "up") {
      await tab.page.mouse.up({
        button: input.button,
        clickCount: input.clickCount,
      })
      tab.buttons.delete(input.button ?? "left")
    }
  }
}

function publishSession(control: Control) {
  for (const tab of tabs.values()) {
    if (tab.control !== control) continue
    for (const view of tab.viewers.values()) view.publish()
  }
}

function interact(tab: Tab, viewer: string) {
  if (!tab.control.begin(viewer)) return
  for (const other of tabs.values()) {
    if (other.control !== tab.control) continue
    other.refs = undefined
    other.snapshot++
  }
  publishSession(tab.control)
}

async function handoff(tab: Tab, viewer: string, operation: "takeControl" | "releaseControl") {
  if (operation === "takeControl") {
    if (!tab.viewers.has(viewer)) throw new Error("Connect the browser viewer first")
    interact(tab, viewer)
    return
  }
  await tab.control.release(viewer, async () => {
    for (const other of tabs.values()) {
      if (other.control !== tab.control) continue
      await resetInput(other)
      other.refs = undefined
      other.snapshot++
    }
  })
  publishSession(tab.control)
}

async function zoom(tab: Tab, value: number) {
  // Page scale emulates pinch zoom and Chromium clamps zoom-out to 100%.
  // Document zoom also keeps input coordinates aligned with the screencast.
  await tab.page.evaluate((value) => {
    document.documentElement.style.zoom = value.toString()
  }, value)
}

function screencast(tab: Tab) {
  tab.cast = tab.cast
    .catch(() => {})
    .then(async () => {
      // Limit capture before JPEG encoding so viewers and the recorder share one stream.
      const quality = tab.recording ? 90 : 70
      let maxWidth = 0
      let maxHeight = 0
      if (tab.recording) {
        maxWidth = Math.min(1920, tab.width)
        maxHeight = Math.min(1920, tab.height)
      } else {
        for (const view of tab.viewers.values()) {
          maxWidth = Math.max(maxWidth, view.captureWidth)
          maxHeight = Math.max(maxHeight, view.captureHeight)
        }
      }
      const config = maxWidth ? `${quality}:${maxWidth}:${maxHeight}` : ""
      if (config === tab.castConfig) return
      if (tab.castConfig) await tab.cdp.send("Page.stopScreencast")
      tab.castConfig = ""
      if (!config) {
        tab.frame = null
        return
      }
      await tab.cdp.send("Page.startScreencast", {
        format: "jpeg",
        quality,
        maxWidth,
        maxHeight,
      })
      tab.castConfig = config
    })
  return tab.cast
}

async function readTree(
  tab: Tab,
  snapshot: number,
  deadline: number,
  signal: AbortSignal,
  search: boolean
) {
  const { page } = tab
  const hidden = new Set<string>()
  const native = await tab.chromium.snapshot().catch(() => undefined)
  if (native) {
    tab.title = native.title
    return { tree: native.tree, hidden, ids: native.ids }
  }
  const passwordsByFrame = await Promise.all(
    page.frames().map(async (frame) => {
      if (snapshot !== tab.snapshot || Date.now() >= deadline)
        throw new Error("Snapshot interrupted. Take a fresh snapshot.")
      signal.throwIfAborted()
      return frame.locator("input,textarea,[contenteditable]").evaluateAll((elements) =>
        elements.flatMap((element) => {
          const field =
            element instanceof HTMLInputElement || element instanceof HTMLTextAreaElement
          const dots = getComputedStyle(element).getPropertyValue("-webkit-text-security")
          const password = element instanceof HTMLInputElement && element.type === "password"
          if (!password && (dots === "none" || dots === "")) return []
          const values = field ? [element.value, element.defaultValue] : [element.textContent ?? ""]
          return values
            .flatMap((value) => [
              value,
              value
                .replace(/[\u200b\u00ad]/g, "")
                .trim()
                .replace(/\s+/g, " "),
            ])
            .filter(Boolean)
        })
      )
    })
  )
  for (const passwords of passwordsByFrame) {
    for (const value of passwords) {
      if (value.length > 64000) throw new Error("A password field cannot be safely masked")
      hidden.add(value)
    }
  }
  const surface = search ? page : page.locator("azsurface=visible")
  const tree = await surface.ariaSnapshot({
    mode: "ai",
    timeout: Math.max(1, deadline - Date.now()),
    signal,
  })
  return { tree, hidden }
}

async function captureScreenshot(tab: Tab, save: boolean, signal: AbortSignal) {
  let clip
  if (save) {
    // CDP clips use document coordinates. Scale only the export, leaving the live viewport alone.
    signal = AbortSignal.any([signal, AbortSignal.timeout(3000)])
    const { cssVisualViewport } = await tab.cdp.send("Page.getLayoutMetrics", {}, { signal })
    const { pageX: x, pageY: y } = cssVisualViewport
    clip = { x, y, width: tab.width, height: tab.height, scale: 2 }
  }
  const { data } = await tab.cdp.send(
    "Page.captureScreenshot",
    { format: "png", optimizeForSpeed: true, clip },
    { signal }
  )
  return data
}

async function snapshotPage(
  tab: Tab,
  input: BrowserRequest,
  deadline: number,
  signal: AbortSignal
) {
  const { page, width, height } = tab
  const extra: Partial<BrowserResult> = { tabId: tab.id, width, height }
  const previous = input.text || input.offset ? tab.refs : undefined
  tab.refs = undefined
  const snapshot = ++tab.snapshot
  const [view, image] = await Promise.all([
    readTree(tab, snapshot, deadline, signal, !!input.text),
    input.save || input.includeImage ? captureScreenshot(tab, !!input.save, signal) : undefined,
  ])
  const { hidden, ids } = view
  signal.throwIfAborted()
  if (snapshot !== tab.snapshot) throw new Error("Snapshot interrupted. Take a fresh snapshot.")

  const secrets = [...hidden].sort((a, b) => b.length - a.length)
  const mask = (text: string) => {
    for (const value of secrets) text = text.replaceAll(value, "••••••••")
    return text
  }
  const text =
    view.tree ||
    (await page.locator("body").innerText({ timeout: Math.max(1, deadline - Date.now()), signal }))
  const tree = mask(text).replace(/data:[^\s"'<>]+/g, "data:")
  let content = tree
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
  const rendered = view.tree ? renderReferences(tree, visible, snapshot, ids, previous) : undefined
  if (rendered) extra.accessibilityTree = rendered.text
  else extra.visibleText = visible
  extra.diagnostics = input.observe
    ? []
    : tab.diagnostics.slice(-20).map((entry) => ({ ...entry, text: mask(entry.text) }))
  if (input.includeImage) extra.screenshot = image
  if (input.save && image) {
    const file = join(scratch, randomUUID())
    const png = Buffer.from(image, "base64")
    await writeFile(file, png)
    extra.artifact = await artifact(tab, file, "screenshot.png", "image/png", png.length)
  }
  signal.throwIfAborted()
  if (snapshot !== tab.snapshot) throw new Error("Snapshot interrupted. Take a fresh snapshot.")
  tab.refs = rendered?.refs
  return extra
}

async function resolveTarget(
  tab: Tab,
  selector: string | undefined,
  signal: AbortSignal,
  action = ""
) {
  if (!selector) return {}
  const key = selector.replace(/^aria-ref=/, "")
  const ref = tab.refs?.targets.get(key)
  if (ref && !ref.startsWith("c")) return { locator: tab.page.getByRef(ref) }
  if (!ref && (selector.startsWith("aria-ref=") || selector.startsWith("aznode=")))
    throw new Error("Element reference is stale. Take a fresh snapshot.")
  const prepared = await tab.chromium.prepare(selector, key, ref, action, signal)
  return { locator: tab.page.locator(ref ? "aznode=" + key : selector), prepared }
}

async function operate(
  session: string,
  input: BrowserRequest,
  viewer: string | null,
  signal: AbortSignal,
  caller: string
): Promise<BrowserResult> {
  signal.throwIfAborted()
  if (input.operation === "closeSession") {
    for (const tab of tabs.values())
      if (tab.session === session && (caller === session || tab.caller === caller))
        await tab.page.close()
    return result(session, caller)
  }
  if (input.operation === "status" || input.operation === "profiles") {
    await Promise.all(
      [...tabs.values()].filter((tab) => tab.session === session).map(refreshMetadata)
    )
    return result(session, caller)
  }
  if (
    [
      "createProfile",
      "renameProfile",
      "setDefaultProfile",
      "deleteProfile",
      "clearProfile",
      "clearCookies",
      "clearCache",
    ].includes(input.operation)
  ) {
    return profileControl.run(null, async () => {
      signal.throwIfAborted()
      const id =
        input.operation === "createProfile" ? randomUUID() : (input.profileId ?? defaultProfileId)
      if (input.operation !== "createProfile" && !profiles.has(id))
        throw new Error("Profile not found")
      switch (input.operation) {
        case "createProfile":
        case "renameProfile":
          if (!input.name?.trim()) throw new Error("Supply a profile name")
          if (["default", "incognito"].includes(id)) throw new Error("Choose a custom profile")
          if (input.operation === "createProfile" && profiles.size >= 24)
            throw new Error("At most 24 profiles are allowed")
          profiles.set(id, { id, name: input.name.trim(), incognito: false })
          break
        case "setDefaultProfile":
          defaultProfileId = id
          break
        case "clearCache": {
          const browser = await context(id, session)
          const cdp = await browser.newCDPSession(browser.pages()[0])
          try {
            await cdp.send("Network.clearBrowserCache")
          } finally {
            await cdp.detach()
          }
          return result(session, caller)
        }
        case "clearCookies":
          await (await context(id, session)).clearCookies()
          return result(session, caller)
        case "clearProfile":
        case "deleteProfile": {
          if (input.operation === "deleteProfile" && ["default", "incognito"].includes(id))
            throw new Error("Built-in profiles cannot be deleted")
          // Unopened profiles have no process to flush. Avoid launching
          // Chromium solely to close it before deleting the stored data.
          const key = profiles.get(id)?.incognito ? `${id}:${session}` : id
          await (await contexts.get(key))?.close()
          if (id !== "incognito") await rm(join(root, id), { recursive: true, force: true })
          if (input.operation === "clearProfile") return result(session, caller)
          profiles.delete(id)
          if (defaultProfileId === id) defaultProfileId = "default"
          break
        }
      }
      await writeFile(
        profileFile + ".tmp",
        JSON.stringify({
          profiles: [...profiles.values()].filter(
            (profile) => profile.id !== "default" && !profile.incognito
          ),
          defaultProfileId,
        }),
        { mode: 0o600 }
      )
      await rename(profileFile + ".tmp", profileFile)
      return result(session, caller)
    })
  }
  const sessionControl = [...tabs.values()].find((item) => item.session === session)?.control
  if (sessionControl?.viewer && sessionControl.viewer !== viewer)
    throw new Error("Browser paused for human input. Wait for Done, then inspect the page.")
  let tab = input.tabId
    ? tabs.get(input.tabId)
    : [...tabs.values()].find((tab) => tab.session === session && tab.caller === caller)
  if (input.operation === "open" && (!tab || input.reuseExistingTab === false)) {
    if (input.width && input.height && input.width * input.height > 3840 * 2160)
      throw new Error("Viewport area is too large")
    const profile = input.profileId ?? defaultProfileId
    tab = await profileControl.run(null, async () => {
      signal.throwIfAborted()
      // A renderer with a live view can consume 256 MiB before the next action.
      if (tabs.size && process.availableMemory() < 256 * 1024 * 1024)
        throw new Error("Low browser memory. Close an unused tab or reuse an existing tab.")
      const browser = await context(profile, session)
      signal.throwIfAborted()
      const page = await browser.newPage()
      try {
        signal.throwIfAborted()
        return await attach(page, session, profile, caller)
      } catch (error) {
        await page.close().catch(() => {})
        throw error
      }
    })
    if (input.width && input.height) {
      await tab.page.setViewportSize({
        width: input.width,
        height: input.height,
      })
      tab.width = input.width
      tab.height = input.height
    }
    if (input.open === false) tab.reveal = 0
  }
  if (!tab || tab.session !== session) throw new Error("Browser tab not found for this session")
  const selected = tab
  if (input.operation === "open" && input.open !== false) selected.reveal = Date.now()
  selected.used = Date.now()
  if (input.operation === "takeControl" || input.operation === "releaseControl") {
    if (!viewer) throw new Error("A human viewer is required")
    await handoff(selected, viewer, input.operation)
    return result(session, caller, { tabId: selected.id })
  }
  const read = ["snapshot", "waitFor"].includes(input.operation)
  if (!read && !viewer && selected.caller !== caller)
    throw new Error("This tab belongs to another caller session")
  if (viewer && !read) interact(selected, viewer)
  if (input.operation === "stopLoading") {
    if (selected.control.viewer !== viewer) throw new Error("Browser is busy")
    // A navigation owns the mutation queue until it finishes. Stopping it
    // must interrupt Chromium directly instead of waiting behind it.
    await selected.cdp.send("Page.stopLoading")
    selected.loading = false
    selected.stop?.()
    return result(session, caller, { tabId: selected.id })
  }
  const budget = input.timeoutMs ?? (input.operation === "recordingStop" ? 120000 : 15000)
  const deadline = Date.now() + budget
  let missing: string[] | undefined
  const run = async (signal: AbortSignal): Promise<BrowserResult> => {
    signal.throwIfAborted()
    const page = selected.page
    const timeout = Math.max(1, deadline - Date.now())
    let action = ""
    if (!selected.recording && page.frames().length === 1) {
      if (input.operation === "click" && !input.button && !input.clickCount) action = "click"
      if (input.operation === "type" && input.clear && input.text && !/[\r\n]/.test(input.text))
        action = "fill"
    }
    const { locator, prepared } = await resolveTarget(selected, input.locator, signal, action)
    if (input.operation === "snapshot" && selected.dialog)
      return result(session, caller, { tabId: selected.id })
    report(selected, "action", input.operation)
    if (prepared) {
      moveCursor(selected, prepared.x, prepared.y, input.operation === "click")
    } else if (
      locator &&
      (selected.viewers.size || selected.recording) &&
      ["click", "hover", "type"].includes(input.operation)
    ) {
      let box = await locator.boundingBox({ timeout, signal })
      if (
        box &&
        (box.x < 0 ||
          box.y < 0 ||
          box.x + box.width > selected.width ||
          box.y + box.height > selected.height)
      ) {
        await locator.scrollIntoViewIfNeeded({ timeout, signal })
        box = await locator.boundingBox({ timeout, signal })
      }
      if (box)
        moveCursor(
          selected,
          box.x + box.width / 2,
          box.y + box.height / 2,
          input.operation === "click"
        )
    } else if (
      input.x !== undefined &&
      input.y !== undefined &&
      ["click", "hover"].includes(input.operation)
    ) {
      moveCursor(selected, input.x, input.y, input.operation === "click")
    }
    const extra: Partial<BrowserResult> = { tabId: selected.id }
    signal.throwIfAborted()
    switch (input.operation) {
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
        selected.refs = undefined
        selected.error = undefined
        const response = await page.goto(url.href, {
          waitUntil: "domcontentloaded",
          timeout,
          signal,
        })
        extra.httpStatus = response?.status()
        break
      }
      case "close": {
        await page.close()
        break
      }
      case "snapshot":
        return result(session, caller, await snapshotPage(selected, input, deadline, signal))
      case "click":
        if (prepared) {
          await selected.chromium.click(prepared, signal)
          if (selected.loading)
            await page.waitForEvent("domcontentloaded", {
              signal,
              timeout: Math.max(1, deadline - Date.now()),
            })
          break
        }
        if (locator)
          await locator.click({
            button: input.button,
            clickCount: input.clickCount,
            timeout,
            signal,
          })
        else if (input.x !== undefined && input.y !== undefined)
          await page.mouse.click(input.x, input.y, {
            button: input.button,
            clickCount: input.clickCount,
          })
        else throw new Error("Supply one locator or both coordinates")
        break
      case "hover":
        if (locator) await locator.hover({ timeout, signal })
        else if (input.x !== undefined && input.y !== undefined)
          await page.mouse.move(input.x, input.y)
        else throw new Error("Supply one locator or both coordinates")
        break
      case "type":
        if (input.text === undefined) throw new Error("Text is required")
        if (locator) {
          if (prepared) await page.keyboard.insertText(input.text)
          else if (input.clear) await locator.fill(input.text, { timeout, signal })
          else await locator.pressSequentially(input.text, { timeout, signal })
        } else {
          if (input.clear) await page.keyboard.press("ControlOrMeta+A")
          signal.throwIfAborted()
          await page.keyboard.insertText(input.text)
        }
        break
      case "press":
        if (!input.key) throw new Error("Key is required")
        await page.keyboard.press([...(input.modifiers ?? []), input.key].join("+"))
        break
      case "scroll":
        if (locator)
          await locator.evaluate(
            (element, delta) => element.scrollBy(delta.x, delta.y),
            {
              x: input.deltaX ?? 0,
              y: input.deltaY ?? 0,
            },
            { timeout, signal }
          )
        else await page.mouse.wheel(input.deltaX ?? 0, input.deltaY ?? 0)
        break
      case "select":
        if (!locator || !input.values) throw new Error("A locator and values are required")
        extra.selected = await locator.selectOption(input.values, { timeout, signal })
        break
      case "drag": {
        const source = (await resolveTarget(selected, input.source, signal)).locator
        const destination = (await resolveTarget(selected, input.target, signal)).locator
        if (!source || !destination) throw new Error("Source and target locators are required")
        await source.dragTo(destination, { timeout, signal })
        break
      }
      case "upload":
        if (input.paths?.length) throw new Error("Transfer upload bytes through the file endpoint")
        if (locator) await locator.setInputFiles([], { timeout, signal })
        else if (selected.chooser) await selected.chooser.setFiles([], { timeout, signal })
        selected.chooser = null
        break
      case "evaluate": {
        if (!input.expression) throw new Error("Expression is required")
        const params = {
          expression: input.expression,
          awaitPromise: input.awaitPromise ?? true,
          returnByValue: input.returnByValue ?? true,
          timeout,
        }
        // A dedicated CDP session lets us end an unresolved awaitPromise
        // without detaching the tab's screencast and input session.
        const cdp = await page.context().newCDPSession(page)
        let interrupt: Promise<void> | undefined
        const cancel = () => {
          interrupt = cdp
            .send("Runtime.terminateExecution")
            .catch(() => {})
            .then(() => cdp.detach().catch(() => {}))
        }
        signal.addEventListener("abort", cancel, { once: true })
        try {
          signal.throwIfAborted()
          let evaluated = await cdp.send("Runtime.evaluate", params)
          if (
            evaluated.exceptionDetails?.exception?.className === "SyntaxError" &&
            evaluated.exceptionDetails.scriptId !== undefined &&
            evaluated.exceptionDetails.stackTrace === undefined &&
            input.expression.includes("await")
          ) {
            signal.throwIfAborted()
            evaluated = await cdp.send("Runtime.evaluate", {
              ...params,
              replMode: true,
            })
          }
          if (evaluated.exceptionDetails) throw new Error(evaluated.exceptionDetails.text)
          const value: unknown =
            input.returnByValue === false
              ? {
                  objectId: evaluated.result.objectId,
                  description: evaluated.result.description,
                }
              : evaluated.result.value
          if (Buffer.byteLength(JSON.stringify(value ?? null)) > 64000)
            throw new Error("Evaluation result exceeds 64 KB")
          extra.value = value ?? null
        } finally {
          signal.removeEventListener("abort", cancel)
          await (interrupt ?? cdp.detach().catch(() => {}))
        }
        break
      }
      case "waitFor": {
        if (!locator && !input.text && !input.urlIncludes)
          throw new Error("Supply at least one wait condition")
        const text = input.text
          ? page
              .getByText(input.text)
              .or(page.getByPlaceholder(input.text))
              .or(page.getByAltText(input.text))
              .filter({ visible: true })
          : undefined
        for (;;) {
          signal.throwIfAborted()
          const [elements, matches] = await Promise.all([
            locator?.count(),
            text?.count().catch(() => 0),
          ])
          missing = []
          if (elements === 0) missing.push("locator")
          if (matches === 0) missing.push("text")
          if (input.urlIncludes && !page.url().includes(input.urlIncludes)) missing.push("URL")
          if (!missing.length) break
          await delay(100, undefined, { signal })
        }
        break
      }
      case "dialog":
        if (!selected.dialog) throw new Error("No dialog is pending")
        if (input.accept) await selected.dialog.accept(input.promptText)
        else await selected.dialog.dismiss()
        selected.dialog = null
        selected.refs = undefined
        selected.snapshot++
        break
      case "resize": {
        let width = input.width ?? selected.width
        let height = input.height ?? selected.height
        if (input.mode === "preset") {
          const size = presets.find((preset) => preset.id === input.preset)
          if (!size) throw new Error("Unknown viewport preset")
          width = size.width
          height = size.height
          const portrait = height >= width
          if (
            (input.orientation === "landscape" && portrait) ||
            (input.orientation === "portrait" && !portrait)
          )
            [width, height] = [height, width]
        }
        if (width * height > 3840 * 2160) throw new Error("Viewport area is too large")
        if (width !== selected.width || height !== selected.height) {
          if (!selected.viewers.size) selected.frame = null
          await page.setViewportSize({ width, height })
          selected.width = width
          selected.height = height
          moveCursor(selected, selected.cursor.x, selected.cursor.y, false)
          if (selected.recording) await screencast(selected)
        }
        if (input.zoom !== undefined) {
          await zoom(selected, input.zoom)
          selected.zoom = input.zoom
        }
        break
      }
      case "setColorScheme":
        selected.colorScheme = input.colorScheme ?? "system"
        await page.emulateMedia({
          colorScheme: selected.colorScheme === "system" ? null : selected.colorScheme,
        })
        break
      case "history": {
        // A subframe-only history entry never finishes a main-frame navigation.
        const { entries, currentIndex } = await selected.cdp.send("Page.getNavigationHistory")
        const entry = entries[currentIndex + (input.delta === -1 ? -1 : 1)]
        signal.throwIfAborted()
        if (entry) await selected.cdp.send("Page.navigateToHistoryEntry", { entryId: entry.id })
        break
      }
      case "reload":
        if (input.ignoreCache)
          await selected.cdp.send("Network.setCacheDisabled", {
            cacheDisabled: true,
          })
        try {
          await page.reload({ timeout, waitUntil: "domcontentloaded", signal })
        } finally {
          if (input.ignoreCache)
            await selected.cdp.send("Network.setCacheDisabled", {
              cacheDisabled: false,
            })
        }
        break
      case "recordingStart": {
        if (selected.recording) throw new Error("Recording already running")
        const recording = new Recording(
          join(scratch, randomUUID()),
          selected.width,
          selected.height,
          selected.cursor
        )
        selected.recording = recording
        try {
          await screencast(selected)
          await recording.ready(signal)
        } catch (error) {
          selected.recording = null
          recording.discard()
          await screencast(selected).catch(() => {})
          throw error
        }
        break
      }
      case "recordingStop": {
        const recording = selected.recording
        if (!recording) throw new Error("No recording is running")
        selected.recording = null
        try {
          const bytes = await recording.stop(signal)
          extra.artifact = await artifact(
            selected,
            recording.file,
            "recording.mp4",
            "video/mp4",
            bytes
          )
        } finally {
          await screencast(selected)
        }
        break
      }
      default:
        throw new Error("Unsupported browser operation")
    }
    signal.throwIfAborted()
    if (input.observe && !selected.dialog && !page.isClosed()) {
      const until = Math.min(deadline, Date.now() + 1500)
      for (let attempt = 0; attempt < 2 && Date.now() < until; attempt++) {
        const revision = selected.snapshot
        try {
          const observation = await operate(
            session,
            {
              operation: "snapshot",
              tabId: selected.id,
              observe: true,
              timeoutMs: Math.max(1, until - Date.now()),
            },
            viewer,
            signal,
            caller
          )
          return { ...observation, ...extra }
        } catch {
          // A frame may have navigated during the first read. Only repeat the read.
          if (signal.aborted || selected.snapshot <= revision + 1 || page.isClosed()) break
        }
      }
      extra.observationError = "Action completed. Refresh the snapshot before continuing."
    }
    return result(session, caller, extra)
  }
  const execute = async (): Promise<BrowserResult> => {
    signal.throwIfAborted()
    if (selected.dialog && !["dialog", "snapshot", "close"].includes(input.operation))
      throw new Error("Answer the pending browser dialog first")
    const timeout = new AbortController()
    const stop = new AbortController()
    const operation = AbortSignal.any([timeout.signal, stop.signal, signal])
    const reply = Promise.withResolvers<BrowserResult>()
    const opened = () => reply.resolve(result(session, caller, { tabId: selected.id }))
    const stopped = () => stop.abort(new Error("Navigation stopped"))
    const navigation = ["open", "navigate", "history", "reload"].includes(input.operation)
    const mayOpenDialog =
      navigation || ["click", "press", "type", "evaluate"].includes(input.operation)
    if (navigation) selected.stop = stopped
    if (mayOpenDialog) selected.page.once("dialog", opened)
    let failure: string | undefined
    const failed = (request: Request) => {
      const error = request.failure()?.errorText
      if (
        error &&
        error !== "net::ERR_ABORTED" &&
        request.isNavigationRequest() &&
        request.frame() === selected.page.mainFrame()
      )
        failure = `Navigation to ${new URL(request.url()).host} failed with ${error}. Check the main response and page dependencies.`
    }
    if (!read) selected.page.on("requestfailed", failed)
    const abort = () => {
      if (read) return reply.reject(operation.reason)
      if (selected.control.viewer === viewer) selected.control.interrupt(selected.id)
      selected.snapshot++
      selected.refs = undefined
    }
    operation.addEventListener("abort", abort, { once: true })
    const timer = setTimeout(
      () => {
        const message = missing?.length
          ? `Timed out after ${budget}ms waiting for ${missing.join(", ")}. Inspect the current page with preview_snapshot before waiting again.`
          : `Browser operation timed out after ${budget}ms`
        timeout.abort(new Error(message))
      },
      Math.max(1, deadline - Date.now())
    )
    try {
      // A mutation holds the queue through cancellation. A pending dialog
      // is the exception because its answer needs the queue to run.
      const value = await Promise.race([run(operation), reply.promise])
      if (failure) throw new Error(failure)
      return value
    } catch (error) {
      if (stop.signal.aborted) return result(session, caller, { tabId: selected.id })
      // Chromium holds DevTools commands for a frame until its pending
      // navigation commits, and hosts that egress policy blocks never answer.
      // Stop the navigation so later operations on the tab can run.
      if (
        operation.aborted &&
        (navigation || selected.loading) &&
        (!read || selected.control.viewer === viewer)
      ) {
        await selected.cdp.send("Page.stopLoading").catch(() => {})
        selected.loading = false
        if (timeout.signal.aborted)
          throw new Error(
            `The page did not load within ${budget}ms, so the navigation was stopped. Check the main response and page dependencies.`
          )
      }
      if (failure) throw new Error(failure)
      operation.throwIfAborted()
      throw error
    } finally {
      clearTimeout(timer)
      selected.page.off("requestfailed", failed)
      operation.removeEventListener("abort", abort)
      if (selected.stop === stopped) selected.stop = undefined
      if (mayOpenDialog) selected.page.off("dialog", opened)
    }
  }
  if (read) {
    const generation = selected.control.generation
    const response = await execute()
    if (generation !== selected.control.generation)
      throw new Error("Browser changed during observation. Inspect the page again.")
    return response
  }
  try {
    const pending = selected.control.run(viewer, execute, deadline, selected.id)
    if (!viewer) publishSession(selected.control)
    return await pending
  } finally {
    publishSession(selected.control)
  }
}

// Retain no page content or input. A missing receipt after restart is an unknown outcome.
const receipts = new Map<string, boolean>()
const sockets = new WebSocketServer({ noServer: true, maxPayload: 128 * 1024 })
const server = createServer(async (req, res) => {
  const abort = new AbortController()
  res.once("close", () => {
    if (!res.writableEnded) abort.abort()
  })
  try {
    const loopback = req.socket.remoteAddress === "127.0.0.1"
    const { agent: agentToken, gateway: gatewayToken } = await credentials()
    if (req.url === "/health" && loopback) {
      res.end("ok")
      return
    }
    const { authorization, host, origin } = req.headers
    const viewer = req.headers["x-browser-viewer"]
    const gateway = authorized(authorization, host, gatewayToken)
    const agent = loopback && viewer === undefined && authorized(authorization, host, agentToken)
    if (origin || !(gateway || agent)) {
      res.writeHead(401).end()
      return
    }
    const url = new URL(req.url ?? "/", "http://browser")
    const session = url.searchParams.get("session")
    if (!session || session.length > 128) throw new Error("Session is required")
    const caller = req.headers["x-browser-caller"] ?? session
    if (Array.isArray(caller)) throw new Error("Invalid caller")
    if (Array.isArray(viewer)) throw new Error("Invalid viewer")
    const operationId = agent ? req.headers["x-browser-operation"] : undefined
    const receipt = operationId && JSON.stringify([session, caller, z.uuid().parse(operationId)])
    if (receipt && req.method === "GET") {
      res.writeHead(receipts.get(receipt) ? 204 : 404).end()
      return
    }
    const id = url.searchParams.get("artifact")
    if (req.method === "GET" && id) {
      const file = artifacts.get(id)
      if (!file || file.session !== session) {
        res.writeHead(404).end()
        return
      }
      res.setHeader("Content-Type", file.info.mimeType)
      res.setHeader(
        "Content-Disposition",
        `attachment; filename*=UTF-8''${encodeURIComponent(file.info.fileName)}`
      )
      res.setHeader("Content-Length", file.info.sizeBytes)
      await pipeline(createReadStream(file.path), res)
      return
    }
    const chunks: Buffer[] = []
    let bytes = 0
    const contentType = req.headers["content-type"] ?? "application/octet-stream"
    const multipart = req.method === "PUT" && contentType.startsWith("multipart/form-data")
    let requestLimit = 50 * 1024 * 1024
    if (req.method === "PUT") requestLimit = multipart ? maxUploadRequestBytes : maxUploadBytes
    for await (const chunk of req) {
      bytes += chunk.length
      if (bytes > requestLimit) throw new Error("Browser request is too large")
      chunks.push(chunk)
    }
    const body = Buffer.concat(chunks, bytes)
    if (receipt) {
      if (receipts.has(receipt))
        throw new Error("Action already submitted. Check the page before continuing.")
      if (receipts.size >= 512) {
        const oldest = receipts.keys().next()
        if (!oldest.done) receipts.delete(oldest.value)
      }
      receipts.set(receipt, false)
    }
    if (req.method === "PUT") {
      const tab = tabs.get(url.searchParams.get("tabId") ?? "")
      if (!tab || tab.session !== session) throw new Error("Tab not found")
      if (!viewer && tab.caller !== caller)
        throw new Error("This tab belongs to another caller session")
      if (viewer) interact(tab, viewer)
      const upload = async () => {
        abort.signal.throwIfAborted()
        const files: Array<{ name: string; mimeType: string; buffer: Buffer }> = []
        if (multipart) {
          const form = await new Response(body, {
            headers: { "content-type": contentType },
          }).formData()
          let total = 0
          for (const entry of form.values()) {
            if (typeof entry === "string") throw new Error("Upload fields must be files")
            if (files.length === 20) throw new Error("At most 20 upload files are allowed")
            total += entry.size
            if (total > maxUploadBytes) throw new Error("Uploads must total at most 50 MB")
            files.push({
              name: basename(entry.name),
              mimeType: entry.type,
              buffer: Buffer.from(await entry.arrayBuffer()),
            })
          }
        } else
          files.push({
            name: basename(url.searchParams.get("name") ?? "upload"),
            mimeType: contentType,
            buffer: body,
          })
        const signal = abort.signal
        signal.throwIfAborted()
        const locator = url.searchParams.get("locator")
        if (locator) {
          const input = (await resolveTarget(tab, locator, signal)).locator
          if (!input) throw new Error("Upload target not found")
          await input.setInputFiles(files, { timeout: 15000, signal })
        } else if (tab.chooser) await tab.chooser.setFiles(files, { timeout: 15000, signal })
        else throw new Error("No file chooser is pending")
        tab.chooser = null
      }
      await tab.control.run(viewer ?? null, upload, Infinity, tab.id)
      if (receipt && receipts.has(receipt)) receipts.set(receipt, true)
      res.writeHead(204).end()
      return
    }
    if (req.method !== "POST") {
      res.setHeader("Content-Type", "application/json")
      res.end(JSON.stringify(result(session, caller)))
      return
    }
    const input = zBrowserRequest.parse(JSON.parse(body.toString()))
    const response = await operate(session, input, viewer ?? null, abort.signal, caller)
    if (receipt && receipts.has(receipt)) receipts.set(receipt, true)
    res.setHeader("Content-Type", "application/json")
    res.end(JSON.stringify(response))
  } catch (error) {
    if (res.destroyed || res.headersSent) return
    res.writeHead(409, { "Content-Type": "application/json" })
    res.end(
      JSON.stringify({
        code: "browser_error",
        message: error instanceof Error ? error.message : "Browser operation failed",
      })
    )
  }
})
server.on("upgrade", async (req, socket, head) => {
  const { authorization, host, origin } = req.headers
  const onError = () => socket.destroy()
  socket.on("error", onError)
  const tokens = await credentials().catch(() => null)
  socket.off("error", onError)
  if (socket.destroyed) return
  if (origin || !tokens || !authorized(authorization, host, tokens.gateway)) {
    socket.end("HTTP/1.1 403 Forbidden\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
    return
  }
  const url = new URL(req.url ?? "/", "http://browser")
  const tab = tabs.get(url.searchParams.get("tabId") ?? "")
  const viewer = req.headers["x-browser-viewer"]
  if (!tab || tab.session !== url.searchParams.get("session") || !viewer || Array.isArray(viewer)) {
    socket.end("HTTP/1.1 404 Not Found\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
    return
  }
  sockets.handleUpgrade(req, socket, head, (ws) => connectViewer(tab, viewer, ws, url))
})

function connectViewer(tab: Tab, viewer: string, ws: WebSocket, url: URL) {
  const previousViewer = tab.control.viewer
  if (previousViewer && previousViewer !== viewer && viewer.includes(":")) {
    // The gateway prefixes each viewer ID with the authenticated user ID.
    const user = viewer.slice(0, viewer.lastIndexOf(":"))
    const previousUser = previousViewer.slice(0, previousViewer.lastIndexOf(":"))
    if (previousUser === user) {
      const connected = [...tabs.values()].some(
        (other) => other.control === tab.control && other.viewers.has(previousViewer)
      )
      if (!connected) tab.control.viewer = viewer
    }
  }
  const replaced = tab.viewers.get(viewer)
  if (replaced) {
    replaced.socket.close(4409, "Viewer reconnected")
    if (tab.control.viewer === viewer)
      void tab.control.run(viewer, () => resetInput(tab)).catch(() => {})
  }
  const view: Viewer = {
    socket: ws,
    publish,
    captureWidth:
      zBrowserInput.shape.captureWidth.safeParse(Number(url.searchParams.get("captureWidth")))
        .data ?? 2560,
    captureHeight:
      zBrowserInput.shape.captureHeight.safeParse(Number(url.searchParams.get("captureHeight")))
        .data ?? 1600,
    inFlight: [],
    slowFrames: 0,
    inFlightBytes: 0,
    pending: null,
  }
  tab.viewers.set(viewer, view)
  ws.on("error", () => ws.terminate())
  const started = performance.now()
  ws.once("pong", () => {
    view.latency = performance.now() - started
  })
  ws.ping()
  let previous = ""
  let published = 0
  let dragging = false
  let pendingMotion: MotionBatch | undefined
  function publish() {
    if (ws.readyState !== WebSocket.OPEN) return
    const canOperate = tab.control.ready(viewer)
    if (!canOperate) view.pointer = undefined
    const message = JSON.stringify({
      type: "state",
      state: state(tab),
      canOperate,
    })
    // Static pages still need traffic so viewers can detect a broken link.
    if (message === previous && Date.now() - published < 5000) return
    previous = message
    published = Date.now()
    ws.send(message)
  }
  if (!tab.tracksPointer) {
    tab.tracksPointer = true
    void trackPointer(tab).catch(() => {})
  }
  const status = setInterval(() => {
    publish()
    void refreshMetadata(tab).then(publish)
  }, 500)
  publish()
  if (tab.frame) sendFrame(view, tab.frame)
  void screencast(tab).catch(() => ws.close())
  async function receive(data: RawData) {
    if (tab.viewers.get(viewer) !== view) return
    const input = zBrowserInput.parse(JSON.parse(data.toString()))
    if (input.type === "ack") {
      const frame = view.inFlight.shift()
      if (!frame) return
      view.inFlightBytes -= frame.bytes
      // Keep the pipeline full on long links, but skip obsolete frames when
      // transfer and decoding consistently exceed two frame intervals.
      if (view.latency !== undefined) {
        const slow = performance.now() - frame.sent - view.latency > 66
        view.slowFrames = slow ? view.slowFrames + 1 : 0
      }
      if (view.pending) sendFrame(view, view.pending)
      return
    }
    if (input.type === "captureSize") {
      if (!input.captureWidth || !input.captureHeight) return
      view.captureWidth = input.captureWidth
      view.captureHeight = input.captureHeight
      await screencast(tab)
      return
    }
    if (input.type === "resetInput") dragging = false
    if (input.type === "mouse" && input.action === "down") dragging = true
    if (input.type === "mouse" && input.action === "up") dragging = false
    if (input.type === "takeControl" || input.type === "releaseControl") {
      dragging = false
      pendingMotion = undefined
      await handoff(tab, viewer, input.type)
      return
    }
    if (
      !tab.control.viewer &&
      (input.type === "resetInput" || input.action === "up" || input.action === "move")
    )
      return
    if (tab.dialog) return
    if (!tab.control.viewer) interact(tab, viewer)
    let motion: MotionBatch | undefined
    if (isMotion(input, dragging || tab.buttons.size > 0)) {
      const { generation } = tab.control
      if (pendingMotion?.generation === generation && appendMotion(pendingMotion.inputs, input))
        return
      motion = { inputs: [input], generation }
    }
    pendingMotion = motion
    await tab.control.run(viewer, async () => {
      if (tab.viewers.get(viewer) !== view) return
      if (motion && pendingMotion === motion) pendingMotion = undefined
      if (tab.dialog) return
      const dialog = Promise.withResolvers<void>()
      const opened = () => dialog.resolve()
      tab.page.once("dialog", opened)
      try {
        // Free the queue when input opens a modal so its answer can run.
        await Promise.race([dispatchInput(tab, input, motion?.inputs), dialog.promise])
      } finally {
        tab.page.off("dialog", opened)
      }
    })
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
    clearInterval(status)
    if (tab.viewers.get(viewer)?.socket !== ws) return
    tab.viewers.delete(viewer)
    if (tab.control.viewer === viewer) {
      void tab.control.run(viewer, () => resetInput(tab)).catch(() => {})
    }
    void screencast(tab).catch(() => {})
  })
}

const cleanup = setInterval(() => {
  for (const tab of tabs.values())
    if (!tab.viewers.size && !tab.recording && Date.now() - tab.used > 30 * 60 * 1000)
      void tab.page.close()
  void profileControl
    .run(null, async () => {
      for (const pending of contexts.values()) {
        const browser = await pending
        if (unused(browser)) await browser.close()
      }
    })
    .catch((error) => console.error("Browser profile cleanup failed", error))
}, 60000)
cleanup.unref()
for (const signal of ["SIGINT", "SIGTERM"] as const)
  process.on(signal, () => {
    server.close()
    void Promise.allSettled(
      [...contexts.values()].map(async (context) => (await context).close())
    ).finally(() => process.exit())
  })
await credentials()
server.listen(port, "0.0.0.0", () => console.log(`Browser worker ready on ${port}`))
