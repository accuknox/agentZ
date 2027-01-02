import { randomUUID } from "node:crypto"
import type { BrowserRequest } from "../config/lib/gateway/client/types.gen"
import { answerWithin } from "./chromium"
import { BrowserPaused, type Control } from "./control"
import { invalidateReferences, stopRecording } from "./driver"
import { Identity, readSnapshot } from "./identity"
import { resetInput } from "./input"
import { Login } from "./login"
import { clearClipboards, closeTab, fit, offerSignIn, openTab, viewport } from "./pages"
import {
  forgetSecrets,
  forgetTyping,
  hasPrivateInput,
  refreshUnsaved,
  secretsOf,
  showsSecret,
  valuesIn,
  watchFrames,
} from "./privacy"
import { LoginsUnavailable } from "./saved-logins"
import {
  controlFor,
  controls,
  controlsElsewhere,
  pagesOf,
  pageUrl,
  publishSession,
  refreshMetadata,
  tabs,
  userOf,
  type Tab,
} from "./tabs"

/** Callers who have not heard yet that their person's work expired, by conversation. */
export const expired = new Map<string, Set<string>>()

const identity = new Identity<Tab>(
  (pages) => readSnapshot(pages.map((tab) => ({ cdp: tab.cdp, url: pageUrl(tab) }))),
  pageUrl
)

/** Keeps the agent out of private work, and tells each caller once when that work expired. */
export function admit(session: string, caller: string, operation?: BrowserRequest["operation"]) {
  if (operation === "finish" || operation === "closeSession") return
  if (controls.get(session)?.paused) {
    if (operation === "status") return
    throw new BrowserPaused()
  }
  if (expired.get(session)?.delete(caller))
    throw new Error(
      "The person using the browser disconnected, so their unfinished work was discarded and its pages were closed. Tell the user which step is blocked and wait for them before continuing."
    )
}

/** Makes other conversations look again before acting on a website whose sign-in changed. */
export async function noticeSignIns(session: string) {
  const controlled = [...controls].flatMap(([id, control]) => (control.paused ? [id] : []))
  for (const tab of await identity.enter(session, controlled, tabs.values())) {
    tab.signInChanged = true
    invalidateReferences(tab)
  }
}

/** Readies a page for a person. */
async function lendPage(tab: Tab) {
  if (tab.recording)
    await stopRecording(tab, AbortSignal.timeout(5000)).catch(() => {
      tab.error = "Recording could not be saved"
    })
  // An interrupted action's last input must not land in the person's work.
  if (!tab.dialog) await answerWithin(tab.inputHandled).catch(() => {})
  invalidateReferences(tab)
  tab.privateWork = false
  if (!tab.user) forgetTyping(tab)
  watchFrames(tab)
}

async function beginControl(control: Control, session: string, viewer: string) {
  const changed = await control.begin(viewer, async () => {
    const known = noticeSignIns(session).catch(() => {})
    await Promise.all([known, ...pagesOf(control).map(lendPage)])
  })
  if (changed) awaitReturn(control, session, viewer)
  return changed
}

/** Ends control once its last page closed, because no page is left to return it from. */
export async function releaseWithoutPages(control: Control, viewer: string) {
  if (pagesOf(control).length) return
  await control.release(viewer, async () => {
    await clearClipboards()
    forgetSecrets(control)
  })
}

/** The size that fills the person's view, if they gave one. */
function requestedSize({
  viewerWidth: width,
  viewerHeight: height,
  viewerScale = 1,
}: BrowserRequest) {
  if (!width || !height) return
  return { width, height, deviceScaleFactor: Math.min(viewerScale, 2560 / width, 1600 / height) }
}

export async function openManualTab(
  session: string,
  viewer: string,
  input: BrowserRequest,
  signal: AbortSignal
) {
  const control = controlFor(session)
  const changed = await beginControl(control, session, viewer)
  try {
    const owner = { session, caller: session, user: userOf(viewer), control }
    const tab = await openTab(owner, signal, requestedSize(input))
    awaitReturn(control, session, viewer)
    for (const page of pagesOf(control)) void offerSignIn(page, viewer)
    return tab
  } catch (error) {
    if (changed) await control.release(viewer, async () => {})
    throw error
  }
}

export async function takeControl(tab: Tab, viewer: string, input: BrowserRequest) {
  if (!tab.viewers.has(viewer)) throw new Error("Connect the browser viewer first")
  if (controlsElsewhere(tab, viewer)) {
    await tab.control.transfer(viewer)
    for (const page of pagesOf(tab.control)) if (!page.dialog) await resetInput(page)
    awaitReturn(tab.control, tab.session, viewer)
  }
  await beginControl(tab.control, tab.session, viewer)
  // Any page waiting for help may be the one this person opens next.
  for (const page of pagesOf(tab.control)) if (page !== tab) void offerSignIn(page, viewer)
  await offerSignIn(tab, viewer)
  const size = requestedSize(input)
  if (size && !tab.dialog) await tab.control.run(viewer, () => fit(tab, size))
}

const unfinishedSignIn = "Sign-in could not finish privately. The page was closed."

/** Signs in with the agent's assigned login, or leaves the page waiting for a person. */
export async function requestSignIn(tab: Tab) {
  if (tab.help) return
  const { control } = tab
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
        try {
          if (await showsSecret(page, secrets, tab)) throw new Error("The page shows a credential")
          if (page.privateWork) await forgetHistory(page)
          page.privateWork = false
        } catch {
          await closeTab(page)
        }
      }
      await clearClipboards()
    })
  }
  if (tab.closed) throw new Error(unfinishedSignIn)
}

/** Skips the sign-in a page waits for, or answers it with what the person entered. */
export async function answerSignIn(tab: Tab, viewer: string, input: BrowserRequest) {
  const { attemptId, username, password, code } = input
  const { control, help: login } = tab
  if (!attemptId || !login) throw new Error("This sign-in request has ended.")
  const answer = async () => {
    if (input.operation === "cancelLogin")
      return login.cancel(viewer, attemptId) ? "cancelled" : "changed"
    try {
      return await login.submit(viewer, { attemptId, username, password, code })
    } catch {
      await closeTab(tab)
      throw new Error(unfinishedSignIn)
    } finally {
      for (const secret of login.secrets) valuesIn(tab).set(secret, secret)
      login.secrets.clear()
    }
  }
  const status = await control
    .run(viewer, answer, tab.id)
    .finally(() => releaseWithoutPages(control, viewer))
  publishSession(control)
  if (status === "changed")
    throw new Error("The sign-in page changed. Check the destination and try again.")
  if (status === "rejected")
    throw new Error("The site still needs you to sign in. Check your details.")
  if (status !== "help") await releaseControl(tab, viewer)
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
  if (tab.privateWork || tab.user) await forgetHistory(tab)
  tab.cursor = undefined
  // A request nobody dealt with stays open, but its attempt ends with this person's control.
  tab.help = tab.help && !helped ? new Login(tab.cdp) : undefined
  await resetInput(tab)
  await fit(tab, viewport)
  invalidateReferences(tab)
  await refreshUnsaved(tab, "keepWork")
  tab.privateWork = false
  tab.user = undefined
}

/** Gives every page to the agents, once none holds or shows something private. */
export async function releaseControl(tab: Tab, viewer: string) {
  const { control } = tab
  await control.release(viewer, async () => {
    const pages = pagesOf(control)
    for (const page of pages) {
      if (page.dialog) throw new Error("Answer the dialog before releasing control.")
      if (await hasPrivateInput(page))
        throw new Error(
          "Finish signing in or clear private fields, including any codes, before releasing control."
        )
    }
    const secrets = secretsOf(control)
    for (const page of pages)
      if (await showsSecret(page, secrets, tab))
        throw new Error(
          "A page still shows a password or code you entered. Clear it or leave that page before releasing control."
        )
    for (const page of pages) await returnPage(page, page === tab || page.privateWork)
    await clearClipboards()
    forgetSecrets(control)
  })
}

/** Discards what a person left behind, and keeps the pages it did not touch. */
async function expirePrivateWork(control: Control, session: string) {
  const pages = pagesOf(control)
  const callers = expired.get(session) ?? new Set()
  for (const { caller, user } of pages) if (!user) callers.add(caller)
  const secrets = secretsOf(control)
  const used = pages.find((page) => page.privateWork)
  const holdsPrivateWork = async (tab: Tab) => {
    if (tab.user) return hasPrivateInput(tab)
    return tab.privateWork || !!tab.dialog || showsSecret(tab, secrets, used ?? tab)
  }
  for (const tab of pages) {
    if (await holdsPrivateWork(tab).catch(() => true)) await closeTab(tab)
    else if (!tab.user) await returnPage(tab, true).catch(() => closeTab(tab))
  }
  await clearClipboards()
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
    void tab.control.run(viewer, () => resetInput(tab), tab.id).catch(() => {})
  awaitReturn(tab.control, tab.session, viewer)
}
