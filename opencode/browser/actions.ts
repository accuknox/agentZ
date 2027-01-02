import { setTimeout as delay } from "node:timers/promises"
import type { BrowserRequest, BrowserResult } from "../config/lib/gateway/client/types.gen"
import { BrowserPaused } from "./control"
import {
  driver,
  invalidateReferences,
  salvageRecording,
  startRecording,
  stopRecording,
} from "./driver"
import { inPage } from "./fields"
import { clearLocation, setLocale, shareLocation, sharesLocation } from "./locale"
import { showsPage } from "./page-scripts"
import { closeTab } from "./pages"
import { selector, snapshotPage } from "./reading"
import type { Tab } from "./tabs"

export const navigations: BrowserRequest["operation"][] = ["open", "navigate", "history", "reload"]
const interrupted = "Browser operation interrupted. Inspect the page before retrying."

/** Runs an action until it ends, its signal aborts or a dialog stops the page. */
export async function act(tab: Tab, input: BrowserRequest, signal: AbortSignal, deadline: number) {
  const { operation } = input
  const navigates = navigations.includes(operation)
  const stop = new AbortController()
  const finished = new AbortController()
  const signals = [signal, stop.signal, finished.signal]
  // agent-browser times out its own waits. Interrupting one would discard the tab's references.
  if (operation !== "waitFor") signals.push(AbortSignal.timeout(Math.max(1, deadline - Date.now())))
  const running = AbortSignal.any(signals)
  if (navigates) tab.navigation = stop

  const reply = Promise.withResolvers<Partial<BrowserResult>>()
  const answer = () => reply.resolve({ tabId: tab.id })
  const abort = () => reply.reject(running.reason)
  const recording = operation === "recordingStart" || operation === "recordingStop"
  if (!recording) tab.cdp.once("Page.javascriptDialogOpening", answer)
  running.addEventListener("abort", abort, { once: true })
  const action = runAction(tab, input, running, deadline)
  try {
    return await Promise.race([action, reply.promise])
  } catch (error) {
    if (!running.aborted) throw error
    tab.control.interrupt(tab.id)
    // A wait stops by itself, which keeps the driver, its references and any recording.
    const settled = Promise.allSettled([action])
    if (operation === "waitFor" && (await Promise.race([settled, delay(1000, undefined)])))
      throw new Error(interrupted)
    invalidateReferences(tab)
    void salvageRecording(tab).catch(() => {})
    tab.driver?.close()
    tab.driver = undefined
    // The replacement driver cannot attach while a navigation is stalled.
    if (navigates || tab.loading) await tab.cdp.send("Page.stopLoading").catch(() => {})
    if (stop.signal.aborted) return { tabId: tab.id }
    throw new Error(interrupted)
  } finally {
    tab.navigation = undefined
    running.removeEventListener("abort", abort)
    tab.cdp.off("Page.javascriptDialogOpening", answer)
    // A dialog returns before the action ends. Stop the rest of it.
    finished.abort()
  }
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

type Load = (action: string, params?: object) => Promise<Pick<BrowserResult, "httpStatus">>

/** The address an open or navigate action asks for, if it asks for one. */
function destination({ url, port, protocol = "http", path = "/" }: BrowserRequest) {
  if (port) return new URL(`${protocol}://localhost:${port}${path}`)
  if (!url) return
  if (/^[a-z][a-z0-9+.-]*:\/\//i.test(url)) return new URL(url)
  const local = /^(localhost|127\.0\.0\.1|\[::1\])(:|\/|$)/.test(url)
  return new URL(`${local ? "http" : "https"}://${url}`)
}

async function navigate(tab: Tab, input: BrowserRequest, load: Load) {
  const { chrome } = tab.cdp
  const located = input.latitude !== undefined || input.longitude !== undefined
  const url = destination(input)
  if (!url) {
    if (input.operation === "open" && !located) return
    throw new Error("Supply a URL or development server port")
  }
  if (!["http:", "https:"].includes(url.protocol))
    throw new Error("Only HTTP and HTTPS navigation is supported")
  const download = Promise.withResolvers<boolean>()
  const onDownload = ({ frameId }: { frameId: string }) => {
    if (frameId === tab.id) download.resolve(true)
  }
  chrome.on("Browser.downloadWillBegin", onDownload)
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
    const aborted = error instanceof Error && error.message.includes("net::ERR_ABORTED")
    if (!aborted || !(await Promise.race([download.promise, delay(500, false)]))) throw error
  } finally {
    chrome.off("Browser.downloadWillBegin", onDownload)
  }
}

async function perform(
  tab: Tab,
  input: BrowserRequest,
  signal: AbortSignal,
  deadline: number
): Promise<Partial<BrowserResult>> {
  const command = (action: string, params: object = {}) => driver(tab).run(action, params, signal)
  const load: Load = async (action, params) => {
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
      const loaded = await navigate(tab, input, load)
      if (loaded) return loaded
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
        const shown = inPage(showsPage, input.urlIncludes ?? "", input.text ?? "")
        await waitUntil(tab, { function: shown }, signal, deadline)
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
