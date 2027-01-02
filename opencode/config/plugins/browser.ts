import { realpath, rm } from "node:fs/promises"
import { join, relative, sep } from "node:path"
import type { Plugin } from "@opencode/plugin"
import type { Result, ToolContext } from "@opencode/plugin/promise/tool"
import { z } from "zod"

import { zBrowserDevTarget, zBrowserRequest } from "../lib/gateway/client/zod.gen"
import type { BrowserRequest } from "../lib/gateway/client/types.gen"
import { BrowserCall, host, zApproval, type Approval, type Outcome } from "../lib/browser-call"
import { closeUploads, multipart, openUploads } from "../lib/browser-files"
import { browserResult } from "../lib/browser-result"
import {
  BrowserWorker,
  coding,
  findTab,
  home,
  Interrupted,
  type Session,
} from "../lib/browser-worker"
import { ask } from "../lib/permission"

const maxFileBytes = 90 * 1024 * 1024
const credentials =
  "Passwords and codes go only through preview_login. Never ask for, repeat or enter one yourself, even one someone sends in chat."

const zStep = z
  .object({
    ...zBrowserRequest.pick({
      text: true,
      clear: true,
      key: true,
      values: true,
    }).shape,
    action: z.enum(["click", "type", "select", "check", "uncheck", "hover", "press"]),
    // Other selectors could match a control on a page that replaced this one.
    locator: z
      .string()
      .regex(/^aria-ref=\S+$/)
      .optional(),
  })
  .refine(
    ({ action, locator }) => locator || action === "press" || action === "type",
    "A locator is required"
  )

/** The element or point an action names. */
function locate(locator?: string): Pick<BrowserRequest, "locator" | "x" | "y"> {
  const point = locator?.match(/^\s*(\d+(?:\.\d+)?)\s*,\s*(\d+(?:\.\d+)?)\s*$/)
  return point ? { x: Number(point[1]), y: Number(point[2]) } : { locator }
}

type Labels = {
  name: string
  title: string
  tabId?: string
  action?: string
}

const shape = zBrowserRequest.shape
const definitions = {
  preview_status: [
    { operation: "status" },
    "Check the browser",
    "List this session's tabs, dialogs, downloads and control state. Other tools already report the current tab.",
    {},
  ],
  preview_recording_start: [
    { operation: "recordingStart" },
    "Start recording",
    "Record this tab as a silent MP4 with the pointer and clicks shown, only when someone asks for a recording. Stop it before closing the tab or handing off. Recording ends on its own at takeover, after ten minutes or near 80 MiB.",
    { tabId: shape.tabId },
  ],
  preview_recording_stop: [
    { operation: "recordingStop" },
    "Finish recording",
    "Finish the tab's recording. Put the returned videoMarkdown in your reply verbatim, so people can play or download it.",
    { tabId: shape.tabId },
  ],
  preview_snapshot: [
    { operation: "snapshot" },
    "Read the page",
    "Read the page's accessibility tree with aria-ref locators. text finds matching lines anywhere on the page, and offset continues from a returned nextOffset. Searches and pages keep the refs of unchanged elements, while a full snapshot, navigation or control handoff resets them. frame limits it to one iframe.",
    zBrowserRequest.pick({
      tabId: true,
      frame: true,
      text: true,
      offset: true,
      timeoutMs: true,
    }).shape,
  ],
  preview_screenshot: [
    { operation: "snapshot", observe: true, includeImage: true },
    "Look at the page",
    "See the visible part of the page, for what the tree cannot show, such as a photo, chart or seat map. Also returns what changed in the tree. save=true keeps a PNG.",
    zBrowserRequest.pick({ tabId: true, save: true, timeoutMs: true }).shape,
  ],
  preview_wait_for: [
    { operation: "waitFor" },
    "Wait for the page",
    "Wait until every given locator, text and URL condition holds, then return a fresh page view. Text matches visible elements, placeholders and image alt text, ignoring case and extra whitespace.",
    zBrowserRequest.pick({
      tabId: true,
      frame: true,
      locator: true,
      text: true,
      urlIncludes: true,
      timeoutMs: true,
    }).shape,
  ],
  preview_dialog: [
    { operation: "dialog" },
    "Answer the dialog",
    "Accept or dismiss a pending dialog. promptText answers a prompt.",
    zBrowserRequest.pick({ tabId: true, accept: true, promptText: true }).shape,
  ],
  preview_close: [
    { operation: "close" },
    "Close the tab",
    "Close a tab you no longer need during a long task. Tabs close on their own when your turn ends.",
    { tabId: shape.tabId },
  ],
} as const

export default {
  id: "agentz.browser",
  async setup(ctx) {
    const tokenPath = process.env.AGENTZ_BROWSER_TOKEN_PATH ?? ""
    if (!tokenPath) return
    const url = process.env.AGENTZ_BROWSER_URL ?? "http://127.0.0.1:4098/"
    const worker = new BrowserWorker(url, tokenPath)
    const sessions = new Map<string, Session>()

    async function resolveSession(id: string) {
      const cached = sessions.get(id)
      if (cached) return cached
      const ancestors = new Set([id])
      let current = await ctx.session.get({ sessionID: id })
      let workflowRun = false
      while (true) {
        workflowRun ||= current.metadata?.["agentz.dev/workflow-run"] !== undefined
        if (!current.parentID) break
        if (ancestors.has(current.parentID)) throw new Error("Session ancestry contains a cycle")
        ancestors.add(current.parentID)
        current = await ctx.session.get({ sessionID: current.parentID })
      }
      const session: Session = {
        id,
        root: current.id,
        directory: current.location.directory,
        workflowRun,
        exported: new Map(),
      }
      sessions.set(id, session)
      return session
    }

    /** Checks the policy for a tool, runs it and reports the page if it was interrupted. */
    async function execute(
      context: ToolContext,
      { name, title, tabId, action }: Labels,
      run: (call: BrowserCall) => Promise<Outcome>
    ): Promise<Result> {
      const { signal } = context
      signal.throwIfAborted()
      await ask(ctx, context, {
        action: name,
        resources: ["*"],
        save: ["*"],
        metadata: { ...(tabId && { tabId }), ...(action && { action }) },
      })
      const session = await resolveSession(context.sessionID)
      const call = new BrowserCall(ctx, worker, session, context)
      await context.progress({ title, ...(tabId && { tabId }) })
      const { result, note } = await run(call).catch(async (error) => {
        signal.throwIfAborted()
        if (!(error instanceof Interrupted)) throw error
        return { result: await call.observe(tabId), note: { notice: error.message } }
      })
      try {
        const files = [result.artifact, ...(result.downloads ?? [])]
        for (const file of files) if (file) await worker.save(session, file, signal)
      } catch (cause) {
        signal.throwIfAborted()
        throw new Error(
          "Browser operation completed, but saving artifacts failed. Inspect browser state before retrying.",
          { cause }
        )
      }
      return browserResult(result, {
        title,
        note,
        full: name === "preview_status" || note?.notice !== undefined,
        path: ({ id }) => session.exported.get(id),
      })
    }

    async function uploadFiles(
      call: BrowserCall,
      input: BrowserRequest,
      paths: string[],
      signal: AbortSignal
    ) {
      const { session } = call
      const real = await realpath(home)
      const status = await call.send({ operation: "status" })
      const tabId = findTab(status, input.tabId)?.id
      if (!tabId) throw new Error("No browser tab is open")
      let allowed = [real]
      if (coding) {
        const checkout = relative(home, session.directory)
        if (!checkout || checkout === ".." || checkout.startsWith(`..${sep}`))
          throw new Error("Session checkout must be under the agent home")
        allowed = [join(real, checkout), join(real, ".agentz", "attachments", session.root)]
      }
      const files = await openUploads(paths, session.directory, allowed, maxFileBytes)
      const boundary = crypto.randomUUID()
      const contentType = `multipart/form-data; boundary=${boundary}`
      try {
        const body = { bytes: multipart(files, boundary), contentType }
        await worker.upload(session, { ...input, tabId }, body, signal)
      } finally {
        await closeUploads(files)
      }
      const names = files.map(({ name }) => name).join(", ")
      return { result: { ...status, tabId }, note: { notice: `Selected ${names}` } }
    }

    await ctx.tool.transform((tools) => {
      const options = { codemode: false }
      for (const [name, [request, title, description, args]] of Object.entries(definitions)) {
        tools.add({
          name,
          options,
          description,
          input: z.object(args),
          execute: (input, context) => {
            const body: BrowserRequest = { ...input, ...request }
            const labels = { name, title, tabId: body.tabId }
            return execute(context, labels, (call) => call.operate(body))
          },
        })
      }
      tools.add({
        name: "preview_open",
        options,
        description:
          "Open a URL and return the page view, so read that before taking a snapshot. Reuses your tab unless reuseExistingTab=false. target connects to a development server in the agent's environment. open=false leaves the current tab selected. Set keepOpen=true only when someone asks to keep the page after your turn, and language, timezone or a location only when the task needs them.",
        input: z.object({
          ...zBrowserRequest.pick({
            url: true,
            tabId: true,
            reuseExistingTab: true,
            open: true,
            keepOpen: true,
            language: true,
            timezone: true,
            latitude: true,
            longitude: true,
            timeoutMs: true,
          }).shape,
          target: zBrowserDevTarget.optional(),
        }),
        execute: ({ target, ...input }, context) => {
          const site = input.url?.replace(/^[a-z][a-z0-9+.-]*:\/\//i, "").split(/[/?#]/)[0]
          const title = site ? `Open ${site.split("@").at(-1)}` : "Open the browser"
          const { port, protocol, path } = target ?? {}
          return execute(context, { name: "preview_open", title, tabId: input.tabId }, (call) =>
            call.operate({ ...input, operation: "open", port, protocol, path })
          )
        },
      })
      tools.add({
        name: "preview_navigate",
        options,
        description: "Go back, go forward or reload the page. Use preview_open for a URL.",
        input: z.object({
          tabId: shape.tabId,
          to: z.enum(["back", "forward", "reload"]),
        }),
        execute: ({ tabId, to }, context) => {
          const title = to === "reload" ? "Reload the page" : `Go ${to}`
          const input: BrowserRequest =
            to === "reload"
              ? { operation: "reload", tabId }
              : { operation: "history", tabId, delta: to === "back" ? -1 : 1 }
          return execute(context, { name: "preview_navigate", title, tabId }, (call) =>
            call.operate(input)
          )
        },
      })
      tools.add({
        name: "preview_login",
        options,
        description: `Get past a sign-in, one-time code, MFA prompt, CAPTCHA or other step only a person may do on the tab's current page. Uses the agent's assigned login when there is one, and otherwise asks the person and waits for them. You never receive the credential. Returns the page as it is afterwards: check that it shows the signed-in account, and call this again for a step that follows, such as a code after the password. ${credentials}`,
        input: z.object({ tabId: z.string().max(128) }),
        execute: ({ tabId }, context) =>
          execute(context, { name: "preview_login", title: "Sign in", tabId }, async (call) => {
            const requested = await call.send({ operation: "login", tabId }, 0)
            if (!requested.needsHelp) return { result: await call.observe(tabId) }
            const site = host(findTab(requested, tabId)?.url)
            if (call.session.workflowRun)
              throw new Error(
                `${site} needs a person to sign in or verify, and nobody is watching this run. Do not retry. Fail the node and the run with this message: what you finished and verified, what remains, and that someone must open this agent's browser, sign in to that site, then continue the failed run with continue_run.`
              )
            return {
              result: await call.requestHelp(tabId, site),
              note: {
                notice: `The request for help ended, which does not mean the step was done. If the page shows a new step, such as a code after the password, call preview_login again. If it shows the same step, the person skipped it, so tell them what is blocked without asking again. ${credentials}`,
              },
            }
          }),
      })

      function act(
        context: ToolContext,
        labels: Labels,
        steps: BrowserRequest[],
        approval?: Approval
      ) {
        return execute(context, { ...labels, tabId: steps[0].tabId }, async (call) => {
          if (approval && call.session.workflowRun)
            throw new Error(
              `"${approval.effect}" needs a person's approval, and nobody is watching this run. Nothing was submitted. Fail the node and the run with this message: what you finished and verified, and that someone must either complete this step or authorize it in the workflow's instructions, then continue the failed run with continue_run.`
            )
          const group = approval || steps.length > 1 || labels.name === "preview_steps"
          return group ? call.runSteps(steps, approval) : call.operate(steps[0])
        })
      }
      const locator = z
        .string()
        .min(1)
        .max(2048)
        .describe(
          'Which element, as "aria-ref=<ref>" from the page view, or a point on a screenshot as "x,y".'
        )
      const approval = zApproval
        .optional()
        .describe(
          "Only when this pays, sends, publishes, deletes or commits to something the person has not authorized. It asks them once, right before the action."
        )
      const target = zBrowserRequest.pick({ tabId: true, frame: true, timeoutMs: true }).shape
      tools.add({
        name: "preview_click",
        options,
        description: "Click an element and return the page view that follows.",
        input: z.object({
          locator,
          ...target,
          ...zBrowserRequest.pick({ button: true, clickCount: true }).shape,
          approval,
        }),
        execute: ({ locator, approval, ...input }, context) => {
          const step: BrowserRequest = { ...input, ...locate(locator), operation: "click" }
          return act(context, { name: "preview_click", title: "Click" }, [step], approval)
        },
      })
      tools.add({
        name: "preview_type",
        options,
        description: `Type into a field. clear=true replaces its text, and submit=true presses Enter afterwards and returns the page view that follows. ${credentials}`,
        input: z.object({
          locator,
          text: z.string().max(64000),
          clear: z.boolean().optional(),
          submit: z.boolean().optional(),
          ...target,
          approval,
        }),
        execute: ({ locator, text, clear, submit, approval, ...shared }, context) => {
          const at = locate(locator)
          const steps: BrowserRequest[] = [
            { ...shared, text, clear, locator: at.locator, operation: "type", observe: true },
          ]
          // Text without an element goes to whatever a click on that point focused.
          if (!at.locator) steps.unshift({ ...shared, ...at, operation: "click" })
          if (submit) steps.push({ ...shared, operation: "press", key: "Enter", observe: true })
          return act(context, { name: "preview_type", title: "Type" }, steps, approval)
        },
      })
      tools.add({
        name: "preview_scroll",
        options,
        description:
          "Scroll the page, or the element under locator, and return what changed in the page view. includeImage=true also shows the result, for working through a feed or results list.",
        input: z.object({
          deltaY: z.number().describe("Pixels down, or up when negative. The page is 800 high."),
          deltaX: shape.deltaX,
          locator: locator.optional(),
          includeImage: shape.includeImage,
          ...target,
        }),
        execute: ({ locator, ...input }, context) => {
          const at = locate(locator)
          const step: BrowserRequest = { ...input, ...at, operation: "scroll", observe: true }
          return act(context, { name: "preview_scroll", title: "Scroll" }, [step])
        },
      })
      tools.add({
        name: "preview_steps",
        options,
        description: `Run predictable actions together, such as filling a form, and return one page view. It stops when the page changes unexpectedly and reports completedSteps, so continue only with what remains. An approval covers the last step. ${credentials}`,
        input: z.object({
          steps: z
            .array(zStep)
            .min(1)
            .max(20)
            .refine(([first]) => first.locator, "The first step needs a locator")
            .describe("press and type without a locator go to the element the previous step used."),
          ...target,
          approval,
        }),
        execute: ({ steps, approval, ...shared }, context) => {
          const requests = steps.map(({ action, ...step }): BrowserRequest => ({
            ...shared,
            ...step,
            operation: action,
            observe: true,
          }))
          const title = `Do ${steps.length} steps`
          return act(context, { name: "preview_steps", title }, requests, approval)
        },
      })
      tools.add({
        name: "preview_act",
        options,
        description:
          "Do one of the less common actions. hover, check and uncheck need locator. select needs locator and values. press needs key. drag needs source and target locators, or locator with deltaX and deltaY. To upload, click the attachment button first, then give paths without a locator. An upload locator must target an input[type=file]. In coding workspaces, upload only from the session checkout or its attachments. observe=true returns the page view after hover and drag.",
        input: z.object({
          action: z.enum(["hover", "select", "check", "uncheck", "press", "drag", "upload"]),
          locator: locator.optional(),
          ...zBrowserRequest.pick({
            values: true,
            key: true,
            modifiers: true,
            deltaX: true,
            deltaY: true,
            source: true,
            target: true,
            paths: true,
            observe: true,
          }).shape,
          ...target,
          approval,
        }),
        execute: ({ action, locator, approval, ...input }, context) => {
          const step: BrowserRequest = { ...input, ...locate(locator), operation: action }
          const title = action.charAt(0).toUpperCase() + action.slice(1)
          const labels = { name: "preview_act", title, tabId: step.tabId, action }
          const { paths } = step
          if (action !== "upload" || !paths?.length) return act(context, labels, [step], approval)
          if (approval)
            throw new Error("Upload first, then set approval on the action that submits")
          return execute(context, labels, (call) => uploadFiles(call, step, paths, context.signal))
        },
      })
    })

    /**
     * Closes the tabs an agent used once its turn ends, and saves files that finished after its
     * last tool call. Tabs a person uses or asked to keep are left alone.
     */
    async function finish(id: string) {
      // After a restart, a resumed session can end without touching the browser again.
      const session = await resolveSession(id)
      const signal = AbortSignal.timeout(60000)
      const { downloads = [] } = await worker.send(session, { operation: "finish" }, signal)
      for (const artifact of downloads) await worker.save(session, artifact, signal)
    }

    async function forget(id: string) {
      const signal = AbortSignal.timeout(10000)
      // The ancestry of a deleted session is gone. Unless it is known, only a root has tabs to find.
      const unknown = { id, root: id, directory: "", workflowRun: false, exported: new Map() }
      const session: Session = sessions.get(id) ?? unknown
      sessions.delete(id)
      await Promise.all([
        worker.send(session, { operation: "closeSession" }, signal),
        // Export receipts only matter while the conversation can ask for its files again.
        session.root === id &&
          rm(join(home, ".agentz", "browser", id), { force: true, recursive: true }),
      ])
    }

    const events = new AbortController()
    void (async () => {
      for await (const { type, data } of ctx.event.subscribe({
        types: [
          "session.deleted",
          "session.execution.succeeded",
          "session.execution.failed",
          "session.execution.interrupted",
        ],
        signal: events.signal,
      })) {
        const ended = type === "session.deleted" ? forget(data.sessionID) : finish(data.sessionID)
        // One slow cleanup must not delay another session's into its next turn.
        void ended.catch(() => {})
      }
    })().catch(() => undefined)
    const stopReporting = worker.reportMemory()
    return () => {
      stopReporting()
      events.abort()
    }
  },
} satisfies Plugin.Plugin
