import { randomUUID } from "node:crypto"
import { on } from "node:events"
import { readFile, rm, stat } from "node:fs/promises"
import { join } from "node:path"
import type { BrowserRequest, BrowserResult } from "../config/lib/gateway/client/types.gen"
import { driver, invalidateReferences, saveArtifact } from "./driver"
import {
  findText,
  prune,
  renderChanges,
  renderReferences,
  shortenData,
  type References,
  type Snapshot,
} from "./references"
import { scratch, type Tab } from "./tabs"

/** Reads the page for the agent, again if it navigates away meanwhile. */
export async function snapshotPage(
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
        extra.artifact = await saveArtifact(tab, path, {
          fileName: "screenshot.png",
          mimeType: "image/png",
          sizeBytes: (await stat(path)).size,
        })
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

/** Translates a reference the agent was given to the driver's. */
export function selector(tab: Tab, locator?: string) {
  if (!locator) return
  const trimmed = locator.trim()
  const key = trimmed.replace(/^aria-ref=/, "")
  const ref = tab.refs?.targets.get(key)
  if (ref) return "@" + ref
  if (/^(?:aria-ref=|(?:@|ref=)?e\d*$|\d+-e\d+$)/.test(trimmed))
    throw new Error("Element reference is stale. Take a fresh snapshot.")
  return locator
}
