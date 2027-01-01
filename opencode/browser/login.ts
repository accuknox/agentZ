import { randomUUID } from "node:crypto"
import type { EventEmitter } from "node:events"
import { readFile } from "node:fs/promises"
import type { IncomingMessage } from "node:http"
import { request } from "node:https"
import { json } from "node:stream/consumers"
import { setTimeout as sleep } from "node:timers/promises"
import type { Protocol } from "devtools-protocol"
import type { ProtocolMapping } from "devtools-protocol/types/protocol-mapping"
import { z } from "zod"
import type { BrowserRequest, BrowserTab } from "../config/lib/gateway/client/types.gen"
import type { Page } from "./chromium"

type Step = "username" | "password" | "code" | "manual"
export type LoginStatus = "submitted" | "help" | "rejected" | "changed"
export type LoginPrompt = NonNullable<BrowserTab["login"]>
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
const zAssigned = z.array(z.object({ name: z.string(), username: z.string() }))
const zCredential = z.object({ username: z.string(), password: z.string().min(1) })
const objectGroup = "agentz-login"

// Forms shadow their own properties with field names such as "action", so their
// attributes and methods are always reached through the prototype.
const inspectForm = `(() => {
  const attribute = (element, name) => Element.prototype.getAttribute.call(element, name) ?? "";
  const hint = (field, token) => attribute(field, "autocomplete").toLowerCase().split(/\\s+/).includes(token);
  const read = () => {
    if (location.protocol !== "https:" || self.origin !== location.origin) return;
    const fields = [...document.querySelectorAll("input")].filter(field =>
      !field.disabled && !field.readOnly &&
      field.checkVisibility({ opacityProperty: true, visibilityProperty: true }));
    const codes = fields.filter(field => hint(field, "one-time-code"));
    const passwords = fields.filter(field => field.type === "password" && !codes.includes(field));
    const names = fields.filter(field => hint(field, "username"));
    let step, username, secret;
    if (passwords.length === 1 && !codes.length && !hint(passwords[0], "new-password")) {
      step = "password";
      secret = passwords[0];
      const before = fields.slice(0, fields.indexOf(secret)).filter(field =>
        field.form === secret.form && ["text", "email", "tel"].includes(field.type));
      username = before.find(field => names.includes(field)) ?? before.at(-1);
    } else if (!passwords.length && codes.length === 1) {
      step = "code";
      secret = codes[0];
    } else if (!passwords.length && !codes.length && names.length === 1) {
      step = "username";
      username = names[0];
    } else return;
    const form = (secret ?? username).form;
    if (!form) return;
    const button = [...document.querySelectorAll("button, input")].find(item =>
      item.form === form && ["submit", "image"].includes(item.type));
    const setting = name => (button && attribute(button, "form" + name)) || attribute(form, name);
    const action = URL.parse(setting("action") || location.href, document.baseURI);
    if (action?.origin !== location.origin) return;
    if (!["", "_self", "_top"].includes(setting("target").toLowerCase())) return;
    if (setting("method").toLowerCase() === "dialog") return;
    if (button && attribute(button, "formmethod").toLowerCase() === "get") return;
    return { step, username, secret, form, button, action: action.href };
  };
  const bound = read();
  const same = () => {
    const now = read();
    return !!bound && !!now && ["step", "username", "secret", "form", "action"].every(key => now[key] === bound[key]);
  };
  const enter = (field, value) => {
    field.focus();
    field.value = value;
    field.dispatchEvent(new InputEvent("input", { bubbles: true, composed: true }));
    field.dispatchEvent(new Event("change", { bubbles: true }));
  };
  let submitted = false;
  return {
    step: bound?.step ?? "manual",
    origin: self.origin,
    fill(username, secret) {
      if (!same()) return false;
      // A page that fails to handle its own submission must not put values in the URL.
      Element.prototype.setAttribute.call(bound.form, "method", "post");
      addEventListener("submit", event => { submitted ||= event.target === bound.form; }, true);
      if (bound.username && username) enter(bound.username, username);
      if (!bound.secret) return true;
      if (!same()) return false;
      enter(bound.secret, secret);
      return true;
    },
    submit() {
      if (submitted || !same()) return;
      const { form, button } = bound;
      if (button?.disabled) return;
      if (Element.prototype.hasAttribute.call(form, "novalidate") || HTMLFormElement.prototype.checkValidity.call(form))
        HTMLFormElement.prototype.requestSubmit.call(form, button);
    },
    clear() {
      for (const field of [bound?.username, bound?.secret]) if (field?.value) enter(field, "");
    },
  };
})()`

// Returns whether the document still held a secret before this pass cleared it.
// Short secrets match whole values only because they occur in ordinary text.
const clearSecrets = `function (...secrets) {
  const found = text => secrets.some(secret => secret && (text === secret || (secret.length >= 8 && text.includes(secret))));
  let held = false;
  for (const field of document.querySelectorAll("input, textarea")) {
    const sensitive = field.type === "password" || field.autocomplete.includes("one-time-code");
    if (!(sensitive && field.value) && !found(field.value) && !found(field.defaultValue)) continue;
    held = true;
    field.value = field.defaultValue = "";
    field.dispatchEvent(new InputEvent("input", { bubbles: true, composed: true }));
  }
  const parameters = [location.search, location.hash.replace(/^#/, "")].flatMap(part => [...new URLSearchParams(part).values()]);
  const decode = text => { try { return decodeURIComponent(text); } catch { return text; } };
  if ([...parameters, decode(location.href), document.title, document.documentElement.textContent].some(found)) return true;
  for (const element of document.querySelectorAll("*"))
    for (const { value } of element.attributes) if (found(value)) return true;
  return held;
}`

async function requestLogins(method: "GET" | "POST", path: string, host: string) {
  const { LOGINS_CA_PATH, LOGINS_TOKEN_PATH, LOGINS_URL } = process.env
  if (!LOGINS_CA_PATH || !LOGINS_TOKEN_PATH) throw new Error()
  const url = new URL(path, LOGINS_URL)
  if (url.protocol !== "https:") throw new Error()
  url.searchParams.set("host", host)
  // Only the workspace CA is trusted, and the certificate must name the service.
  const ca = await readFile(LOGINS_CA_PATH)
  const headers = { authorization: `Bearer ${await readFile(LOGINS_TOKEN_PATH, "utf8")}` }
  const signal = AbortSignal.timeout(5000)
  const response = await new Promise<IncomingMessage>((resolve, reject) => {
    request(url, { method, ca, headers, signal }, resolve).on("error", reject).end()
  })
  if (response.statusCode !== 200) {
    response.destroy()
    throw new Error()
  }
  return json(response)
}

/** Resolves the only login assigned to a host. Parser errors can quote a response, so none escape. */
export async function assignedLogin(host: string) {
  if (!process.env.LOGINS_URL) return
  try {
    const logins = zAssigned.parse(await requestLogins("GET", "/logins", host))
    if (logins.length !== 1) return
    const path = `/logins/${encodeURIComponent(logins[0].name)}`
    return zCredential.parse(await requestLogins("POST", path, host))
  } catch {
    return
  }
}

/**
 * Signs in to the website in one tab. The caller must exclude automation, other
 * viewers and recording throughout, and close the tab if a sign-in throws.
 */
export class Login {
  private attempt?: { id: string; viewer: string; form: Form }

  constructor(private readonly page: LoginPage) {}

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
    const form = await this.inspect().catch(() => undefined)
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
    const secret = form.step === "code" ? values.code : values.password
    const activity = this.watch()
    try {
      const args = [{ value: values.username ?? "" }]
      if (form.step !== "username") args.push({ value: secret ?? "" })
      const filled = await this.call(form, "fill", args).catch(() => false)
      if (filled) {
        // Let the page react to the values before its form is checked again.
        await sleep(100)
        await this.call(form, "submit").catch(() => {})
        await activity.settled()
      }
      await this.call(form, "clear").catch(() => {})
      await this.clear(secrets)
      // A cached page or restored form would bring the values back.
      await this.bounded(this.page.send("Page.resetNavigationHistory"))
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
      const { result, exceptionDetails } = await this.bounded(
        this.page.send("Runtime.callFunctionOn", {
          executionContextId,
          functionDeclaration: clearSecrets,
          arguments: secrets.map((value) => ({ value })),
          returnByValue: true,
        })
      )
      if (!exceptionDetails && result.value === false) return
    }
    throw new Error("The website kept private input on the page.")
  }

  private watch() {
    const pending = new Map<string, string>()
    const started = (request: Protocol.Network.RequestWillBeSentEvent) => {
      if (["Document", "Script", "XHR", "Fetch"].includes(request.type ?? ""))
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
    const { frameTree } = await this.bounded(this.page.send("Page.getFrameTree"))
    const { executionContextId } = await this.bounded(
      this.page.send("Page.createIsolatedWorld", {
        frameId: frameTree.frame.id,
        worldName: objectGroup,
      })
    )
    return executionContextId
  }

  /** The returned object belongs to its document, so it cannot act on a page that replaced it. */
  private async inspect(): Promise<Form> {
    const contextId = await this.world()
    await this.bounded(this.page.send("Runtime.releaseObjectGroup", { objectGroup }))
    const { result } = await this.bounded(
      this.page.send("Runtime.evaluate", { contextId, expression: inspectForm, objectGroup })
    )
    if (!result.objectId) throw new Error("The website cannot be checked for a sign-in form.")
    const { objectId } = result
    const described = await this.bounded(
      this.page.send("Runtime.callFunctionOn", {
        objectId,
        functionDeclaration: "function () { return { step: this.step, origin: this.origin } }",
        returnByValue: true,
      })
    )
    return { ...zForm.parse(described.result.value), objectId }
  }

  private async call(
    { objectId }: Form,
    method: "fill" | "submit" | "clear",
    args: { value: string }[] = []
  ) {
    const { result, exceptionDetails } = await this.bounded(
      this.page.send("Runtime.callFunctionOn", {
        objectId,
        functionDeclaration: `function (...values) { return this.${method}(...values) }`,
        arguments: args,
        returnByValue: true,
      })
    )
    return !exceptionDetails && result.value === true
  }

  private bounded<T>(reply: Promise<T>) {
    const timeout = Promise.withResolvers<never>()
    const timer = setTimeout(
      () => timeout.reject(new Error("The website stopped responding.")),
      5000
    )
    return Promise.race([reply, timeout.promise]).finally(() => clearTimeout(timer))
  }
}
