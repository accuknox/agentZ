import type { BrowserRequest, BrowserResult } from "../config/lib/gateway/client/types.gen"
import { act, navigations } from "./actions"
import { cancelDownloads } from "./downloads"
import { discardRecording, stopRecording } from "./driver"
import {
  admit,
  answerSignIn,
  expired,
  noticeSignIns,
  openManualTab,
  releaseControl,
  releaseWithoutPages,
  requestSignIn,
  takeControl,
} from "./handoff"
import { capacity, closeBrowser, closeTab, idleTabMs, openTab, retained } from "./pages"
import { refreshUnsaved } from "./privacy"
import {
  artifacts,
  canView,
  controlFor,
  controls,
  controlsElsewhere,
  pending,
  publishSession,
  result,
  tabs,
  type Tab,
} from "./tabs"

/**
 * Whether sleep would cut off work. Stalled downloads and idle viewers stop counting, so neither
 * keeps the agent awake forever.
 */
export function active() {
  const since = Date.now() - idleTabMs
  if (pending.values().some(({ changed }) => changed > since)) return true
  return tabs
    .values()
    .some(
      ({ recording, uploading, control, used }) =>
        recording || uploading || (control.viewer && used > since)
    )
}

/** Closes the pages of an agent whose turn ended, except those someone still needs. */
async function finish(session: string, caller: string) {
  expired.get(session)?.delete(caller)
  const closing = agentTabs(session, caller).map(async (tab) => {
    tab.finished = true
    // A finished task records nothing more. The video joins the session's downloads.
    if (tab.recording) await tab.control.run(null, () => stopRecording(tab), tab.id).catch(() => {})
    await refreshUnsaved(tab, "holdsWork")
    if (retained(tab)) return
    const close = async () => {
      if (!tab.closed && !retained(tab)) await closeTab(tab)
    }
    // A takeover can win the page first. The sweep then closes it after handback.
    await tab.control.run(null, close, tab.id).catch(() => {})
  })
  await Promise.all(closing)
}

/** Discards everything of a deleted conversation, or only the pages of a deleted sub-agent. */
async function closeSession(session: string, caller: string) {
  if (caller !== session) {
    await Promise.all(agentTabs(session, caller).map(closeTab))
    return
  }
  const pages = tabs.values().filter((tab) => tab.session === session)
  await Promise.all(
    pages.map((tab) => {
      discardRecording(tab)
      return closeTab(tab)
    })
  )
  controls.delete(session)
  expired.delete(session)
  cancelDownloads(session)
  for (const [id, file] of artifacts) if (file.session === session) await artifacts.drop(id)
}

function agentTabs(session: string, caller: string) {
  return tabs
    .values()
    .filter((tab) => tab.session === session && tab.caller === caller && !tab.user)
    .toArray()
}

function findTab(session: string, caller: string, input: BrowserRequest, viewer: string | null) {
  const tab = input.tabId ? tabs.get(input.tabId) : undefined
  if (input.tabId || viewer) return tab?.session === session ? tab : undefined
  return agentTabs(session, caller).at(0)
}

function reaches(tab: Tab, viewer: string | null, { operation }: BrowserRequest) {
  if (!viewer) return !tab.user
  return canView(tab, viewer) || (operation === "takeControl" && controlsElsewhere(tab, viewer))
}

export async function operate(
  session: string,
  input: BrowserRequest,
  viewer: string | null,
  signal: AbortSignal,
  caller: string
): Promise<BrowserResult> {
  signal.throwIfAborted()
  const { operation, timeoutMs = 4000 } = input
  if (operation === "status") return result(session, caller, viewer)
  if (operation === "closeSession" || operation === "finish") {
    if (viewer) throw new Error("Only the owning session can close its tabs")
    await (operation === "finish" ? finish : closeSession)(session, caller)
    return result(session, caller, null)
  }

  let tab = findTab(session, caller, input, viewer)
  let opens = operation === "navigate" && !tab && !input.tabId
  if (operation === "open") opens = !!viewer || !tab || input.reuseExistingTab === false
  let release: (() => void) | undefined
  if (opens)
    release = await capacity.acquire(
      `${session}:${viewer ?? caller}`,
      signal,
      Math.min(timeoutMs, 4000)
    )
  else if (navigations.includes(operation)) release = capacity.reserve()
  try {
    if (opens) {
      if (!viewer) admit(session, caller, operation)
      tab = viewer
        ? await openManualTab(session, viewer, input, signal)
        : await openTab({ session, caller, control: controlFor(session) }, signal)
      if (input.open === false) tab.reveal = 0
    }
    if (!tab || !reaches(tab, viewer, input))
      throw new Error("Browser tab not found in this conversation")
    const extra = viewer
      ? await operateAsPerson(tab, viewer, input, signal)
      : await operateAsAgent(tab, caller, input, signal)
    return result(session, caller, viewer, { tabId: tab.id, ...extra })
  } finally {
    release?.()
  }
}

async function operateAsPerson(
  tab: Tab,
  viewer: string,
  input: BrowserRequest,
  signal: AbortSignal
): Promise<Partial<BrowserResult> | void> {
  const { control } = tab
  switch (input.operation) {
    case "takeControl":
      return takeControl(tab, viewer, input)
    case "releaseControl":
      return releaseControl(tab, viewer)
    case "recordingStop":
      // Anyone watching may end a recording without taking control.
      if (!tab.recording) return
      return { artifact: await control.run(null, () => stopRecording(tab), tab.id) }
    case "recordingStart":
      throw new Error("Only the agent can record its tab")
    case "login":
      throw new Error("Only the agent can request sign-in")
  }
  if (control.viewer !== viewer) throw new Error("Take control before interacting")
  tab.privateWork = true
  tab.used = Date.now()
  switch (input.operation) {
    case "submitLogin":
    case "cancelLogin":
      return answerSignIn(tab, viewer, input)
    case "stopLoading":
      return stopLoading(tab)
  }
  const extra = await perform(tab, viewer, input, signal)
  await releaseWithoutPages(control, viewer)
  return extra
}

async function operateAsAgent(
  tab: Tab,
  caller: string,
  input: BrowserRequest,
  signal: AbortSignal
): Promise<Partial<BrowserResult> | void> {
  // The last agent to use a page decides when it closes.
  tab.caller = caller
  tab.finished = false
  tab.used = Date.now()
  switch (input.operation) {
    case "login":
      return requestSignIn(tab)
    case "stopLoading":
      return stopLoading(tab)
    case "takeControl":
    case "releaseControl":
      throw new Error("A human viewer is required")
    case "submitLogin":
    case "cancelLogin":
      throw new Error("Only a person can answer a sign-in")
    case "open":
      if (input.open !== false) tab.reveal = Date.now()
      tab.kept = input.keepOpen ?? tab.kept
  }
  return perform(tab, null, input, signal)
}

// A navigation owns the mutation queue until it finishes. Stopping it
// must interrupt Chromium directly instead of waiting behind it.
async function stopLoading(tab: Tab) {
  await tab.cdp.send("Page.stopLoading")
  tab.loading = false
  tab.navigation?.abort()
}

async function perform(
  tab: Tab,
  viewer: string | null,
  input: BrowserRequest,
  signal: AbortSignal
) {
  const { control } = tab
  const { operation, timeoutMs = operation === "recordingStop" ? 120000 : 15000 } = input
  const deadline = Date.now() + timeoutMs
  const execute = async (interruption: AbortSignal) => {
    signal.throwIfAborted()
    if (tab.dialog && !["dialog", "snapshot", "close"].includes(operation))
      throw new Error("Answer the pending browser dialog first")
    if (!viewer) await noticeSignIns(tab.session)
    if (["open", "navigate", "reload", "snapshot"].includes(operation)) tab.signInChanged = false
    if (!viewer && tab.signInChanged && operation !== "close")
      throw new Error(
        "The sign-in for this website changed in another conversation. Take a fresh snapshot and check the account before continuing."
      )
    return act(tab, input, AbortSignal.any([signal, interruption]), deadline)
  }
  try {
    const performed = control.run(viewer, execute, tab.id, deadline)
    if (!viewer) publishSession(control)
    return await performed
  } finally {
    tab.used = Date.now()
    publishSession(control)
  }
}

const cleanup = setInterval(() => {
  for (const tab of tabs.values()) {
    if (retained(tab) || tab.control.busy(tab.id)) continue
    if (tab.finished || Date.now() - tab.used > idleTabMs) void closeTab(tab).catch(() => {})
  }
}, 60000).unref()

export async function shutdown() {
  clearInterval(cleanup)
  await closeBrowser()
}
