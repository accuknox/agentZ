import { setTimeout as delay } from "node:timers/promises"
import type { Plugin } from "@opencode/plugin"
import type { ToolContext } from "@opencode/plugin/promise/tool"
import { z } from "zod"
import type { BrowserRequest, BrowserResult } from "./gateway/client/types.gen"
import type { Note } from "./browser-result"
import { HelpLink } from "./help-link"
import { findTab, Interrupted, Paused, type BrowserWorker, type Session } from "./browser-worker"
import { operationID } from "./operation"
import { ask } from "./permission"

export const zApproval = z.object({
  effect: z.string().min(1).max(200).describe('Such as "Pay for 2 tickets".'),
  details: z
    .array(z.string().min(1).max(200))
    .min(1)
    .max(8)
    .describe("Terms such as amount and recipient, quoted exactly from the page."),
})
export type Approval = z.infer<typeof zApproval>

export type Outcome = { result: BrowserResult; note?: Note }

const returned = "Someone used the browser and returned it."

export const host = (url = "") => URL.parse(url)?.host || "this page"

/** Why a group of actions must not continue on this tab, if it must not. */
function transition(before: BrowserResult, after: BrowserResult, tabId: string) {
  if (after.private) return "someone took control"
  const was = findTab(before, tabId)
  const now = findTab(after, tabId)
  if (!was || !now) return "the tab closed"
  if (now.dialog) return "a dialog opened"
  if (now.error && now.error !== was.error) return now.error
  if (now.fileChooser && !was.fileChooser) return "a file chooser opened"
  const page = (url: string) => url.split(/[?#]/)[0]
  if (page(now.url) !== page(was.url) || (now.loading && !was.loading))
    return "the page is navigating"
  const popups = ({ tabs }: BrowserResult) => tabs.filter((tab) => tab.openerTabId === tabId).length
  if (popups(after) > popups(before)) return "a new tab opened"
}

/** One tool call of an agent, which may take several actions in the browser. */
export class BrowserCall {
  constructor(
    private readonly ctx: Plugin.Context,
    private readonly worker: BrowserWorker,
    readonly session: Session,
    private readonly context: ToolContext
  ) {}

  /** Sends an action. Its step tells the actions of one call apart, so none runs twice. */
  send(input: BrowserRequest, step?: number) {
    const id = step === undefined ? undefined : operationID(this.context, String(step))
    return this.worker.send(this.session, input, this.context.signal, id)
  }

  async operate(input: BrowserRequest): Promise<Outcome> {
    const result = await this.send(input, 0)
    // Status answers during private use, but the agent must wait for the page.
    if (result.private) throw new Paused(returned)
    return { result }
  }

  /** Waits for a person to deal with the page, and returns it as they left it. */
  async requestHelp(tabId: string, site: string) {
    const link = await HelpLink.offer(
      this.session.root,
      operationID(this.context, "help"),
      site
    ).catch((error) => console.error("Could not link to this chat in AgentZ", error))
    try {
      return await this.observe(tabId, async () => !(await link?.dismissed()))
    } finally {
      await link?.withdraw().catch((error) => console.error("Could not withdraw the link", error))
    }
  }

  /** The page as it is once the agent may use it again, and no longer needs wanted help. */
  async observe(tabId?: string, help?: () => Promise<boolean>): Promise<BrowserResult> {
    while (true) {
      const status = await this.waitForBrowser(tabId, help)
      const tab = findTab(status, tabId)
      if (!tab) return status
      try {
        return await this.send({ operation: "snapshot", tabId: tab.id, observe: true })
      } catch (error) {
        this.context.signal.throwIfAborted()
        if (error instanceof Paused) continue
        const observationError = "Take a fresh snapshot before continuing."
        return { ...status, tabId: tab.id, observationError }
      }
    }
  }

  /** Runs actions in order and stops before acting on a page that changed unexpectedly. */
  async runSteps(steps: BrowserRequest[], approval?: Approval): Promise<Outcome> {
    const before = await this.send({ operation: "status" })
    if (before.private) throw new Paused(returned)
    const tabId = findTab(before, steps[0].tabId)?.id
    if (!tabId) throw new Error("No browser tab is open")
    let result = before
    let completedSteps = 0
    let refused = false
    let stopped: string | undefined
    try {
      for (const [index, step] of steps.entries()) {
        const last = index === steps.length - 1
        const previous = steps[index - 1]?.locator
        // A key press goes to whatever has focus, so confirm the page is still the same one.
        if (!step.locator && previous)
          await this.send({
            operation: "waitFor",
            tabId,
            locator: previous,
            observe: false,
            timeoutMs: 1000,
          })
        if (last && approval) {
          const shown = await this.readTerms(tabId, approval.details)
          await this.askApproval(tabId, shown.url, approval).catch((error) => {
            refused = true
            throw error
          })
          const current = await this.readTerms(tabId, approval.details)
          if (current.url !== shown.url || current.lines !== shown.lines) {
            stopped =
              "The page changed while the decision was pending, so the approval no longer applies."
            break
          }
        }
        result = await this.send({ ...step, tabId, observe: last ? step.observe : false }, index)
        completedSteps++
        const change = last && !result.private ? undefined : transition(before, result, tabId)
        if (change) {
          stopped = `Stopped after step ${completedSteps} because ${change}.`
          break
        }
      }
    } catch (error) {
      this.context.signal.throwIfAborted()
      if (refused || !(error instanceof Error)) throw error
      stopped = `Step ${completedSteps + 1} stopped: ${error.message}`
    }
    if (stopped) result = await this.observe(tabId)
    return { result, note: { completedSteps, stopped } }
  }

  /** Waits out private use, requested help and a worker restart. */
  private async waitForBrowser(tabId?: string, help?: () => Promise<boolean>) {
    const { signal } = this.context
    let waiting = false
    let failures = 0
    while (true) {
      let lost = false
      const status = await this.send({ operation: "status", tabId }).catch((error) => {
        if (error instanceof Paused) return
        if (!(error instanceof Interrupted) || ++failures >= 30) throw error
        lost = true
      })
      if (status && !status.private) {
        const wanted = status.needsHelp && (await help?.().catch(() => true))
        if (!wanted) return status
      }
      if (!lost) failures = 0
      if (!lost && !waiting) {
        waiting = true
        await this.context.progress({
          title: help ? "Waiting for your help" : "Waiting for you to return the browser",
          tabId,
          waiting: help ? "help" : "control",
        })
      }
      await delay(1000, undefined, { signal })
    }
  }

  /** The page's address and the lines stating the terms someone approves. */
  private async readTerms(tabId: string, values: string[]) {
    const view = await this.send({ operation: "snapshot", tabId, values })
    const url = findTab(view, tabId)?.url
    if (!url || !view.accessibilityTree || view.nextOffset)
      throw new Error("Could not verify all the details on this page. Use more specific terms.")
    return { url, lines: view.accessibilityTree }
  }

  private async askApproval(tabId: string, url: string, { effect, details }: Approval) {
    // A decision can outlast the idle limit for an unused tab.
    const active = setInterval(
      () => void this.send({ operation: "waitFor", tabId, urlIncludes: url }).catch(() => {}),
      60000
    )
    try {
      await ask(this.ctx, this.context, {
        action: "browser.submit",
        resources: [host(url)],
        save: [],
        metadata: { tabId, url, effect, details },
      })
    } finally {
      clearInterval(active)
    }
  }
}
