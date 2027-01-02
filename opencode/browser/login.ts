import { randomUUID } from "node:crypto"
import type { EventEmitter } from "node:events"
import { setTimeout as sleep } from "node:timers/promises"
import type { Protocol } from "devtools-protocol"
import type { ProtocolMapping } from "devtools-protocol/types/protocol-mapping"
import { z } from "zod"
import type { BrowserRequest, BrowserTab } from "../config/lib/gateway/client/types.gen"
import { answerWithin, type Page } from "./chromium"
import { fieldTools, withFields } from "./fields"
import { clearSecrets, readLoginForm } from "./login-form"
import { assignedLogin } from "./saved-logins"

type Step = "username" | "password" | "code" | "manual"
type LoginStatus = "submitted" | "help" | "rejected" | "changed"
type LoginPrompt = NonNullable<BrowserTab["login"]>
type Values = Pick<BrowserRequest, "username" | "password" | "code">
type LoginPage = Pick<Page, "send"> & EventEmitter<ProtocolMapping.Events & { closed: [] }>
interface Form {
  step: Step
  origin: string
  objectId: string
}

const zForm = z.object({
  step: z.enum(["username", "password", "code", "manual"]),
  origin: z.string(),
})
const objectGroup = "agentz-login"

const sameSite = (url: string, origin: string) => {
  // Hosts under a shared suffix such as co.uk also match, which only waits for longer.
  const site = (address: string) => URL.parse(address)?.hostname.split(".").slice(-2).join(".")
  return site(url) === site(origin)
}

const visibleStrings = ({ documents, strings }: Protocol.DOMSnapshot.CaptureSnapshotResponse) =>
  documents.flatMap(({ documentURL, nodes: { nodeValue = [], inputValue, textValue } }) => {
    const url = URL.parse(strings[documentURL] ?? "")
    const parameters = [url?.search, url?.hash.replace(/^#/, "")].flatMap((part) => [
      ...new URLSearchParams(part).values(),
    ])
    const indexes = [...nodeValue, ...(inputValue?.value ?? []), ...(textValue?.value ?? [])]
    return [...parameters, ...indexes.map((index) => strings[index] ?? "")]
  })

/**
 * Whether anything in the page still holds one of the values: its address, text,
 * fields and attributes, including closed shadow roots and frames in its process.
 * The shorter a value, the more exactly it must match, because short ones occur
 * in ordinary pages. Values under four characters are not looked for.
 */
export async function holdsSecret(page: Pick<Page, "send">, secrets: Iterable<string>) {
  const wanted = new Set<string>()
  for (const secret of secrets)
    for (const form of [secret, secret.replace(/[\s-]/g, ""), encodeURIComponent(secret)])
      if (form.length >= 4) wanted.add(form)
  if (!wanted.size) return false
  const snapshot = await page.send("DOMSnapshot.captureSnapshot", { computedStyles: [] })
  const visible = new Set(visibleStrings(snapshot).map((text) => text.trim()))
  return wanted.values().some((secret) => {
    if (secret.length < 6) return visible.has(secret)
    if (secret.length >= 8) return snapshot.strings.some((text) => text.includes(secret))
    const exact = new RegExp(`(?<![\\p{L}\\p{N}])${RegExp.escape(secret)}(?![\\p{L}\\p{N}])`, "u")
    return snapshot.strings.some((text) => text.includes(secret) && exact.test(text))
  })
}

/**
 * Signs in to the website in one tab. The caller must exclude automation, other
 * viewers and recording throughout. If a sign-in throws anything but LoginsUnavailable,
 * close the tab. Afterwards, check every other page for the entered secrets.
 */
export class Login {
  private attempt?: { id: string; viewer: string; form: Form }
  /** Everything private this sign-in has entered. */
  readonly secrets = new Set<string>()

  constructor(private readonly page: LoginPage) {}

  // A page may take a few seconds to show its form.
  private readonly ask: Page["send"] = (method, ...params) =>
    answerWithin(this.page.send(method, ...params), 5000)

  prompt(viewer: string): LoginPrompt | undefined {
    if (this.attempt?.viewer !== viewer) return
    const { id, form } = this.attempt
    const kind = form.step === "username" ? "password" : form.step
    return { attemptId: id, origin: form.origin, kind }
  }

  async start(viewer: string) {
    this.attempt = undefined
    this.attempt = { id: randomUUID(), viewer, form: await this.inspect() }
  }

  cancel(viewer: string, attemptId: string) {
    if (this.prompt(viewer)?.attemptId !== attemptId) return false
    this.attempt = undefined
    return true
  }

  async useAssigned(): Promise<"submitted" | "help"> {
    this.attempt = undefined
    const form = await this.inspect(true).catch(() => undefined)
    if (!form || (form.step !== "username" && form.step !== "password")) return "help"
    const { hostname, port } = new URL(form.origin)
    if (port) return "help"
    const status = await this.signIn(form, () => assignedLogin(hostname))
    return status === "submitted" ? status : "help"
  }

  async submit(viewer: string, input: Values & { attemptId?: string }): Promise<LoginStatus> {
    const prompt = this.prompt(viewer)
    const form = this.attempt?.form
    if (!form || !prompt || prompt.attemptId !== input.attemptId) return "changed"
    if (prompt.kind === "manual" || !input[prompt.kind]) return "changed"
    this.attempt = undefined
    const status = await this.signIn(form, async () => input)
    if (status !== "submitted") await this.start(viewer)
    return status
  }

  private async signIn(form: Form, resolve: () => Promise<Values | undefined>) {
    let current = form
    for (;;) {
      // Resolve for each step so a revoked login is not used later in the same attempt.
      const values = await resolve()
      if (!values) return "help"
      const next = await this.send(current, values)
      if (!next) return "changed"
      const sent = current.step
      const sameOrigin = next.origin === current.origin
      if (sent === "username" && next.step === "password" && sameOrigin) {
        current = next
        continue
      }
      if (next.step === "manual") return sent === "username" ? "help" : "submitted"
      if (!sameOrigin || (next.step === "code" && sent !== "code")) return "help"
      return "rejected"
    }
  }

  /** Enters one step and returns the form that follows it, once the page holds no private value. */
  private async send(form: Form, values: Values) {
    const secrets = [values.password, values.code].filter((value) => value !== undefined)
    for (const value of secrets) this.secrets.add(value)
    const secret = form.step === "code" ? values.code : values.password
    const { frameTree } = await this.ask("Page.getFrameTree")
    const activity = this.watch(form.origin, frameTree.frame)
    try {
      const args = [{ value: values.username ?? "" }]
      if (form.step !== "username") args.push({ value: secret ?? "" })
      const filled = await this.call(form, "fill", args).catch(() => false)
      if (filled) {
        // Let the page react to the values before its form is checked again.
        await sleep(100)
        activity.submitting()
        await this.call(form, "submit").catch(() => {})
        await activity.settled()
      }
      await this.call(form, "clear").catch(() => {})
      await this.clear(secrets)
      // A cached page or restored form would bring the values back.
      await this.ask("Page.resetNavigationHistory")
      return filled ? await this.inspect() : undefined
    } finally {
      activity.stop()
    }
  }

  private async clear(secrets: string[]) {
    // Frameworks can restore a cleared value, so one pass must find nothing.
    for (let pass = 0; pass < 4; pass++) {
      if (pass) await sleep(100)
      const executionContextId = await this.world()
      const { result, exceptionDetails } = await this.ask("Runtime.callFunctionOn", {
        executionContextId,
        functionDeclaration: `function (...secrets) {
            return (${clearSecrets})((${fieldTools})(), ...secrets)
          }`,
        arguments: secrets.map((value) => ({ value })),
        awaitPromise: true,
        returnByValue: true,
      })
      const cleared = !exceptionDetails && result.value === false
      if (cleared && !(await holdsSecret({ send: this.ask }, secrets))) return
    }
    throw new Error("The website kept private input on the page.")
  }

  /**
   * Follows what the site does with a submitted form. Ads and trackers can load forever, so a
   * request to another site only counts when the submission itself sent it or moves the page there.
   */
  private watch(origin: string, page: Protocol.Page.Frame) {
    const pending = new Map<string, string>()
    let submitted = Infinity
    const started = (request: Protocol.Network.RequestWillBeSentEvent) => {
      if (!["Document", "Script", "XHR", "Fetch"].includes(request.type ?? "")) return
      const navigates = request.type === "Document" && request.frameId === page.id
      const sent = request.loaderId === page.loaderId && Date.now() - submitted < 500
      if (navigates || sent || sameSite(request.request.url, origin))
        pending.set(request.requestId, request.loaderId)
    }
    const ended = ({ requestId }: { requestId: string }) => pending.delete(requestId)
    const navigated = ({ frame }: { frame: { parentId?: string; loaderId: string } }) => {
      if (frame.parentId) return
      for (const [id, loader] of pending) if (loader !== frame.loaderId) pending.delete(id)
    }
    // An open dialog stops the page from answering, and its text may repeat an entered value.
    const dialog = ({ type }: { type: string }) => {
      const accept = type === "alert" || type === "beforeunload"
      void this.page.send("Page.handleJavaScriptDialog", { accept }).catch(() => {})
    }
    this.page.on("Network.requestWillBeSent", started)
    this.page.on("Network.loadingFinished", ended)
    this.page.on("Network.loadingFailed", ended)
    this.page.on("Page.frameNavigated", navigated)
    this.page.on("Page.javascriptDialogOpening", dialog)
    return {
      submitting: () => (submitted = Date.now()),
      async settled() {
        const deadline = Date.now() + 10000
        for (let quiet = 0; quiet < 4 && Date.now() < deadline;) {
          await sleep(250)
          quiet = pending.size ? 0 : quiet + 1
        }
      },
      stop: () => {
        this.page.off("Network.requestWillBeSent", started)
        this.page.off("Network.loadingFinished", ended)
        this.page.off("Network.loadingFailed", ended)
        this.page.off("Page.frameNavigated", navigated)
        this.page.off("Page.javascriptDialogOpening", dialog)
      },
    }
  }

  private async world() {
    const { frameTree } = await this.ask("Page.getFrameTree")
    const { executionContextId } = await this.ask("Page.createIsolatedWorld", {
      frameId: frameTree.frame.id,
      worldName: objectGroup,
    })
    return executionContextId
  }

  /** The returned object belongs to its document, so it cannot act on a page that replaced it. */
  private async inspect(initial = false): Promise<Form> {
    const contextId = await this.world()
    await this.ask("Runtime.releaseObjectGroup", { objectGroup })
    const { result } = await this.ask("Runtime.evaluate", {
      contextId,
      expression: withFields(readLoginForm, initial),
      awaitPromise: true,
      objectGroup,
    })
    if (!result.objectId) throw new Error("The website cannot be checked for a sign-in form.")
    const { objectId } = result
    const described = await this.ask("Runtime.callFunctionOn", {
      objectId,
      functionDeclaration: "function () { return { step: this.step, origin: this.origin } }",
      returnByValue: true,
    })
    return { ...zForm.parse(described.result.value), objectId }
  }

  private async call(
    { objectId }: Form,
    method: "fill" | "submit" | "clear",
    args: { value: string }[] = []
  ) {
    const { result, exceptionDetails } = await this.ask("Runtime.callFunctionOn", {
      objectId,
      functionDeclaration: `function (...values) { return this.${method}(...values) }`,
      arguments: args,
      awaitPromise: true,
      returnByValue: true,
    })
    return !exceptionDetails && result.value === true
  }
}
