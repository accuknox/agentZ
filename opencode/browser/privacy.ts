import { WebSocket } from "ws"
import type { BrowserCursorHint } from "../config/lib/gateway/client/types.gen"
import { answerWithin, type Chromium, type Page } from "./chromium"
import type { Control } from "./control"
import { inPage, withFields } from "./fields"
import { holdsSecret } from "./login"
import { holdsPrivateField, preparePage } from "./page-scripts"
import { pageUrl, tabs, type Tab } from "./tabs"
import { privateField, watchTyping, type Entry } from "./typing"

/** Private values entered during control, so handback can prove that no page still holds them. */
const privateValues = new WeakMap<Control, Map<Tab, Map<string, string>>>()

/** A page opened to get help signing in shares its promise of privacy. */
function helps(tab: Tab): boolean {
  const opener = tab.opener ? tabs.get(tab.opener) : undefined
  return !!tab.help || (!!opener && helps(opener))
}

export function valuesIn(tab: Tab) {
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

export async function watchPage(tab: Tab, page: Page) {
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
  // Chromium handles these in order, so they need not wait for each other.
  await Promise.all([
    page.send("Runtime.enable"),
    page.send("Runtime.addBinding", { name: "agentzViewer", executionContextName: worldName }),
    page.send("Page.addScriptToEvaluateOnNewDocument", {
      worldName,
      runImmediately: true,
      source: `${inPage(preparePage)};${withFields(watchTyping, privateField)}`,
    }),
  ])
}

// Frames from other websites run in their own targets, outside the page's contexts.
export function frameOwner(chrome: Chromium, targetId: string) {
  let target = chrome.targets.get(targetId)
  while (target?.type === "iframe") target = chrome.targets.get(target.parentId ?? "")
  return target && tabs.get(target.targetId)
}

export function watchFrame(tab: Tab, targetId: string) {
  const watched = tab.privateFrames.get(targetId)
  if (watched) return watched
  const { chrome } = tab.cdp
  const frame = chrome.attach(targetId).then(async (page) => {
    await watchPage(tab, page)
    return page
  })
  tab.privateFrames.set(targetId, frame)
  frame.catch(() => tab.privateFrames.delete(targetId))
  return frame
}

export function watchFrames(tab: Tab) {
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
      expression: "typing.nextClosedHost()",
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
      await on(object.objectId, "function () { typing.watchRoot(this) }")
    }
    await on(objectId, "function () { typing.closeHost(this) }")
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
export async function hasPrivateInput(tab: Tab) {
  // A page nobody has used cannot hold private input, and may be too busy loading to answer.
  if (!tab.touched && !tab.privateWork && !tab.user) return false
  await answerWithin(tab.inputHandled)
  tab.touched = false
  return anyFrame(tab, async (page) => {
    if (await anyDocument(tab, page, `typing.holdsEntry(${helps(tab)})`)) return true
    if (page === tab.cdp) return false
    // A frame can be filled before it starts reporting.
    const { result } = await answerWithin(
      page.send("Runtime.evaluate", { expression: inPage(holdsPrivateField, privateField) })
    )
    return result.value !== false
  })
}

/** Whether the page shows a private value, wherever it was entered. */
export async function showsSecret(tab: Tab, secrets: string[], source: Tab) {
  if (!secrets.length) return false
  const host = (page: Tab) => URL.parse(pageUrl(page))?.hostname
  return anyFrame(tab, (page) => answerWithin(holdsSecret(page, secrets), 10000)).catch((error) => {
    // An unrelated page that is busy cannot have received the value.
    if (tab.privateWork || tab === source || host(tab) === host(source)) throw error
    return false
  })
}

/** Keeps a person's unfinished input safe from cleanup, but not a page they only clicked. */
export async function refreshUnsaved(tab: Tab, check: "keepWork" | "holdsWork") {
  if (!tab.unsaved) return
  let held = false
  const noted = anyFrame(tab, async (page) => {
    held = (await anyDocument(tab, page, `typing.${check}()`)) || held
    return false
  })
  tab.unsaved = await noted.then(
    () => held,
    () => !tab.closed
  )
}

export const secretsOf = (control: Control) =>
  [...(privateValues.get(control)?.values() ?? [])].flatMap((values) => [...values.values()])

/** Starts counting what is entered from here on. A dialog or a busy page may delay the reply. */
export function forgetTyping(tab: Tab) {
  const expression = "typing.forgetEntries()"
  for (const [page, used] of tab.privateContexts)
    for (const contextId of used)
      void page.send("Runtime.evaluate", { contextId, expression }).catch(() => {})
}

/** A page that stays private can still be returned later, so its values are kept. */
export function forgetSecrets(control: Control) {
  const entered = privateValues.get(control)
  for (const page of entered?.keys() ?? []) if (page.closed || !page.user) entered?.delete(page)
}
