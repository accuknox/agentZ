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
const zAssigned = z.array(z.object({ name: z.string() }))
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

// Returns whether a field still held a private value before this pass cleared it.
const clearSecrets = `function (...secrets) {
  let held = false;
  for (const field of document.querySelectorAll("input, textarea")) {
    const sensitive = field.type === "password" || field.autocomplete.includes("one-time-code");
    if (![field.value, field.defaultValue].some(value => value && (sensitive || secrets.includes(value)))) continue;
    held = true;
    field.value = field.defaultValue = "";
    field.dispatchEvent(new InputEvent("input", { bubbles: true, composed: true }));
  }
  return held;
}`

export const privateField =
  "input[type=password], [autocomplete~='one-time-code' i], [autocomplete*='cc-' i]"

/** What a person's input means for privacy, as trackEntries reports it. */
export interface Entry {
  id: number
  kind: "private" | "ordinary" | "unknown"
  value: string
}

/**
 * Follows the fields a person types into, from a world the page cannot reach.
 * It reports an Entry for each input, and needs the agentzViewer binding.
 *
 * A field is private by its type, autocomplete or wording. One that says nothing
 * about itself is private when it takes one character of a code, or a value that
 * looks like a code.
 */
export const trackEntries = `
  const entered = new Map();
  const work = new Set();
  const marked = new WeakSet();
  const watchedRoots = new WeakSet();
  const closedHosts = new Set();
  const seenHosts = new WeakSet();

  const choice = field => ["checkbox", "radio"].includes(field.type) || field instanceof HTMLSelectElement;
  const editable = field => field instanceof HTMLInputElement || field instanceof HTMLTextAreaElement ||
    field instanceof HTMLSelectElement || field.isContentEditable;
  const valueOf = field => choice(field) ? "" : field.value ?? field.textContent;

  const wording = field => {
    const root = field.getRootNode();
    const named = (field.getAttribute("aria-labelledby") ?? "").split(/\\s+/).map(id => id && root.getElementById?.(id)?.textContent);
    const labels = [...(field.labels ?? [])].map(label => label.textContent);
    return [field.getAttribute("name"), field.id, field.getAttribute("placeholder"), field.title, field.getAttribute("aria-label"), ...named, ...labels]
      .join(" ").replace(/([a-z])([A-Z])/g, "$1 $2").replace(/([a-z])(\\d)/gi, "$1 $2").replace(/[^\\p{L}\\p{N}]+/gu, " ").toLowerCase();
  };
  const ordinaryCode = /\\b(zip|postal|post|promo\\w*|coupon|discount|voucher|referral|country|area|dial\\w*|language|currency|airport|city|state|product|item|colou?r|source|qr|bar) ?code\\b/g;
  const secretWords = /\\b(otp|totp|2 ?fa|mfa|pin|cvv|cvc|csc|ssn|iban|pass ?(word|code|phrase|key)|secret|token|(api|license|encryption) key|(one time|verif\\w*|security|auth\\w*|access|log ?in|sign ?in|recovery|backup|sms|card|account|routing) (code|key|number|no|answer|digits)|code)\\b/;
  const ordinaryWords = /\\b(zip\\w*|postal|post ?code|pin ?code|promo\\w*|coupon|discount|voucher|country|language|currency|airport|search|query|find|filter|quantity|qty|amount|price|budget|count|number of|guests?|adults?|seats?|rooms?|age|year|month|day|date|time|birth\\w*|dob|phone|mobile|tel\\w*|user|e ?mail|login|name|address|street|city|town|state|house|flat|floor|building|company|title|subject|message|comments?|notes?|description|page|size|weight|height|width|length|min\\w*|max\\w*|from|to)\\b/;
  const ordinaryTypes = ["email", "search", "url", "date", "month", "week", "time", "datetime-local", "range", "color", "checkbox", "radio", "file", "select-one", "select-multiple"];
  const ordinaryHint = /^(name|given-name|family-name|additional-name|nickname|email|username|organization.*|street-address|address-.*|country.*|postal-code|bday.*|tel.*|url|language|sex)$/;

  const describedKind = field => {
    if (field.matches(${JSON.stringify(privateField)}) || getComputedStyle(field).webkitTextSecurity !== "none") return "private";
    const hints = (field.getAttribute("autocomplete") ?? "").toLowerCase().split(/\\s+/);
    if (ordinaryTypes.includes(field.type) || hints.some(hint => ordinaryHint.test(hint))) return "ordinary";
    const all = wording(field);
    const words = all.replace(ordinaryCode, " ").replace(/\\bpin ?code\\b/g, / (address|deliver\\w*|city|area|postal) /.test(" " + all + " ") ? " " : "code");
    if (secretWords.test(words)) return "private";
    return ordinaryWords.test(all) ? "ordinary" : "unknown";
  };
  // Codes are often split into boxes for one character each.
  const boxesAround = field => {
    if (!(field instanceof HTMLInputElement)) return [];
    const nearby = (field.form ?? field.getRootNode()).querySelectorAll("input");
    const boxes = [...new Set([...nearby, ...entered.keys()])].filter(box => box instanceof HTMLInputElement && !choice(box) &&
      (box.maxLength === 1 || (entered.has(box) && box.value.length === 1)));
    return boxes.includes(field) && boxes.length >= 3 && boxes.length <= 12 ? boxes : [];
  };
  const looksLikeCode = text => {
    const code = text.replace(/[\\s-]/g, "");
    return /^\\d{4,10}$/.test(code) || /^(?=.*\\d)(?=.*[A-Z])[A-Z\\d]{6,}$/.test(code) ||
      /^(?=.*\\d)(?=.*[a-z])[\\w+=~-]{16,}$/i.test(text);
  };
  const kindOf = field => {
    if (marked.has(field)) return "private";
    const kind = describedKind(field);
    if (kind === "private") marked.add(field);
    if (kind !== "unknown") return kind;
    return boxesAround(field).length || looksLikeCode(valueOf(field)) ? "private" : "unknown";
  };
  const enter = field => {
    if (!entered.has(field)) entered.set(field, entered.size + 1);
    const kind = kindOf(field);
    const boxes = kind === "ordinary" ? [] : boxesAround(field);
    let value = kind === "ordinary" ? "" : valueOf(field);
    if (boxes.length) value = boxes.map(box => box.value).join("");
    agentzViewer(JSON.stringify({ id: boxes.length ? 0 : entered.get(field), kind, value: value.slice(0, 512) }));
  };
  const follow = event => {
    if (!event.isTrusted) return;
    const field = event.composedPath()[0];
    if (!(field instanceof Element)) return;
    if (editable(field)) {
      // Remember a password field before the page reveals it as text.
      if (event.type === "input") enter(field);
      else kindOf(field);
      return;
    }
    // A closed shadow root reports its host in place of the field.
    if (field.shadowRoot || (event.type !== "input" && seenHosts.has(field))) return;
    seenHosts.add(field);
    closedHosts.add(field);
    agentzViewer(JSON.stringify({ id: 0, kind: "ordinary", value: "" }));
  };
  const filled = field => field.isConnected && valueOf(field) !== "";
  const changed = field => {
    if (field instanceof HTMLSelectElement) return [...field.options].some(option => option.selected !== option.defaultSelected);
    if (choice(field)) return field.checked !== field.defaultChecked;
    return valueOf(field) !== "" && valueOf(field) !== field.defaultValue;
  };
  const searches = field => field.type === "search" || /\\b(search|query|find|filter|q)\\b/.test(wording(field));

  globalThis.holdsEntry = strict => [...entered.keys()].some(field =>
    filled(field) && ["private", strict && "unknown"].includes(kindOf(field)));
  // Everything entered since handback is the agent's.
  globalThis.keepWork = () => {
    for (const field of entered.keys()) work.add(field);
    return holdsWork();
  };
  globalThis.holdsWork = () =>
    [...work].some(field => field.isConnected && changed(field) && !searches(field)) ||
    [...document.querySelectorAll("input[type=file]")].some(field => field.files.length);
  globalThis.forgetEntries = () => entered.clear();
  globalThis.nextClosedHost = () => closedHosts.values().next().value;
  globalThis.closeHost = host => closedHosts.delete(host);
  globalThis.watchRoot = root => {
    if (watchedRoots.has(root)) return;
    watchedRoots.add(root);
    root.addEventListener("focusin", follow, true);
    root.addEventListener("input", follow, true);
    const field = root.activeElement;
    if (field && editable(field) && valueOf(field)) enter(field);
  };
  watchRoot(document);
`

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

/** Saved logins could not be read. Nothing was entered, so trying again is safe. */
export class LoginsUnavailable extends Error {
  constructor() {
    super(
      "Saved sign-ins are temporarily unavailable. Nothing was entered on this step. Try again shortly, and tell the person if it keeps failing."
    )
  }
}

async function requestLogins(method: "GET" | "POST", path: string, host: string) {
  const { LOGINS_CA_PATH, LOGINS_TOKEN_PATH, LOGINS_URL } = process.env
  if (!LOGINS_CA_PATH || !LOGINS_TOKEN_PATH) throw new Error("not configured")
  const url = new URL(path, LOGINS_URL)
  if (url.protocol !== "https:") throw new Error("not HTTPS")
  url.searchParams.set("host", host)
  // Only the workspace CA is trusted, and the certificate must name the service.
  const ca = await readFile(LOGINS_CA_PATH)
  const headers = { authorization: `Bearer ${await readFile(LOGINS_TOKEN_PATH, "utf8")}` }
  const signal = AbortSignal.timeout(5000)
  const response = await new Promise<IncomingMessage>((resolve, reject) => {
    request(url, { method, ca, headers, signal }, resolve).on("error", reject).end()
  })
  if (response.statusCode === 200) return json(response)
  response.destroy()
  // The login was revoked or replaced after it was listed.
  if (response.statusCode === 404) return
  throw new Error(`HTTP ${response.statusCode}`)
}

async function readLogins<T>(
  schema: z.ZodType<T>,
  ...[method, path, host]: Parameters<typeof requestLogins>
) {
  for (let attempt = 1; ; attempt++) {
    try {
      const body = await requestLogins(method, path, host)
      if (body === undefined) return
      return schema.parse(body)
    } catch {
      // Parser errors can quote credentials. Keep them out of logs and tool output.
      if (attempt === 3) {
        console.error(`Website logins are unavailable: ${method} failed after three attempts`)
        throw new LoginsUnavailable()
      }
      await sleep(attempt * 250)
    }
  }
}

/** Resolves the only login assigned to a host. Throws LoginsUnavailable when that is unknown. */
export async function assignedLogin(host: string) {
  if (!process.env.LOGINS_URL) return
  const logins = await readLogins(zAssigned, "GET", "/logins", host)
  if (logins?.length !== 1) return
  return readLogins(zCredential, "POST", `/logins/${encodeURIComponent(logins[0].name)}`, host)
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
    for (const value of secrets) this.secrets.add(value)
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
      const cleared = !exceptionDetails && result.value === false
      if (cleared && !(await this.bounded(holdsSecret(this.page, secrets)))) return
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
