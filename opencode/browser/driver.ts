import { execFile } from "node:child_process"
import { randomUUID } from "node:crypto"
import { rm, stat } from "node:fs/promises"
import { join } from "node:path"
import { setTimeout as delay } from "node:timers/promises"
import { promisify } from "node:util"
import { AgentBrowser } from "./agent-browser"
import { BrowserPaused } from "./control"
import { artifacts, maxFileBytes, publishSession, scratch, type Tab } from "./tabs"

const run = promisify(execFile)

/** The process that runs the agent's actions on a tab. */
export function driver(tab: Tab) {
  if (tab.closed) throw new Error("Tab closed")
  if (tab.driver) return tab.driver
  const instance = new AgentBrowser(
    tab.cdp.chrome,
    tab.id,
    ({ method, params }, handled) => {
      trackInput(tab, handled)
      if (method !== "Input.dispatchMouseEvent") return
      moveCursor(tab, params.x, params.y, params.type === "mousePressed")
      publishSession(tab.control)
    },
    () => {
      if (tab.driver !== instance) return
      void salvageRecording(tab).catch(() => {})
      tab.driver = undefined
      invalidateReferences(tab)
    }
  )
  tab.driver = instance
  return instance
}

export function invalidateReferences(tab: Tab) {
  tab.refs = undefined
  return ++tab.snapshot
}

export function trackInput(tab: Tab, handled: Promise<unknown>) {
  const earlier = tab.inputHandled
  tab.inputHandled = handled.then(
    () => earlier,
    () => earlier
  )
}

export function moveCursor(tab: Tab, x: number, y: number, click: boolean) {
  tab.cursor = {
    x: Math.max(0, Math.min(x, tab.width * tab.deviceScaleFactor - 1)),
    y: Math.max(0, Math.min(y, tab.height * tab.deviceScaleFactor - 1)),
    click,
  }
}

/** Keeps a file for the conversation, and tells its viewers. Only user may read it, if given. */
export async function saveArtifact(
  tab: Tab,
  path: string,
  details: Parameters<typeof artifacts.add>[2],
  user?: string
) {
  if (details.sizeBytes > maxFileBytes) {
    await rm(path, { force: true })
    throw new Error("Browser artifact exceeds 90 MiB")
  }
  const info = await artifacts.add(path, { session: tab.session, user }, details)
  publishSession(tab.control)
  return info
}

const saveRecording = (tab: Tab, path: string, sizeBytes: number) =>
  saveArtifact(tab, path, { fileName: "recording.mp4", mimeType: "video/mp4", sizeBytes })

export async function startRecording(tab: Tab, signal: AbortSignal) {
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
    const stop = async () => {
      if (tab.recording?.path === path) await stopRecording(tab)
    }
    await tab.control.run(null, stop, tab.id).catch((error) => {
      if (!(error instanceof BrowserPaused)) tab.error = "Recording could not be saved"
    })
    stopping = false
    publishSession(tab.control)
  }, 2000)
  tab.recording = { path, timer }
}

export async function stopRecording(tab: Tab, signal = AbortSignal.timeout(15000)) {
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
    return await saveRecording(tab, path, size)
  } catch (error) {
    void salvageRecording(tab).catch(() => {})
    throw error
  }
}

/** Ends capture at once and saves what was recorded, even while the driver is stuck. */
export async function salvageRecording(tab: Tab) {
  if (!tab.recording) return
  const { path, timer } = tab.recording
  clearInterval(timer)
  tab.recording = undefined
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
    await saveRecording(tab, path, (await stat(path)).size)
    return
  }
  await rm(path, { force: true })
  tab.error = "Recording could not be saved"
  publishSession(tab.control)
}

export function discardRecording(tab: Tab) {
  if (!tab.recording) return
  clearInterval(tab.recording.timer)
  void rm(tab.recording.path, { force: true })
  tab.recording = undefined
}
