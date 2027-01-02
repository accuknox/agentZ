/// <reference lib="dom" />

import type { FieldTools } from "./fields"

export const privateField =
  "input[type=password], [autocomplete~='one-time-code' i], [autocomplete*='cc-' i]"

/** What a person's input means for privacy, as watchTyping reports it. */
export interface Entry {
  id: number
  kind: "private" | "ordinary" | "unknown"
  value: string
}

interface Typing {
  /** Whether a field a person typed in still holds something private. */
  holdsEntry(strict: boolean): boolean
  /** Counts everything entered so far as the person's work, then answers holdsWork. */
  keepWork(): boolean
  holdsWork(): boolean
  forgetEntries(): void
  /** Closed shadow roots hide their fields, so the worker opens each for watchRoot. */
  nextClosedHost(): Element | undefined
  closeHost(host: Element): void
  watchRoot(root: Document | ShadowRoot): void
}

declare global {
  function agentzViewer(payload: string): void
  var typing: Typing
}

/**
 * Follows the fields a person types into, from a world the page cannot reach. It reports an
 * Entry for each input. Pages run its source.
 *
 * A field is private by its type, autocomplete or wording. One that says nothing about itself is
 * private when it takes one character of a code, or a value that looks like a code.
 */
export function watchTyping({ wording }: FieldTools, privateField: string) {
  type Field = HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement | HTMLElement

  const entered = new Map<Field, number>()
  const work = new Set<Field>()
  const marked = new WeakSet<Field>()
  const watchedRoots = new WeakSet<Document | ShadowRoot>()
  const closedHosts = new Set<Element>()
  const seenHosts = new WeakSet<Element>()

  const typeOf = (field: Field) => ("type" in field ? field.type : "")
  const isChoice = (field: Field) =>
    field instanceof HTMLSelectElement || ["checkbox", "radio"].includes(typeOf(field))
  const isEditable = (field: Element): field is Field =>
    field instanceof HTMLInputElement ||
    field instanceof HTMLTextAreaElement ||
    field instanceof HTMLSelectElement ||
    (field instanceof HTMLElement && field.isContentEditable)
  function valueOf(field: Field) {
    if (isChoice(field)) return ""
    return "value" in field ? field.value : (field.textContent ?? "")
  }

  const ordinaryCode =
    /\b(zip|postal|post|promo\w*|coupon|discount|voucher|referral|country|area|dial\w*|language|currency|airport|city|state|product|item|colou?r|source|qr|bar) ?code\b/g
  const secretWords =
    /\b(otp|totp|2 ?fa|mfa|pin|cvv|cvc|csc|ssn|iban|pass ?(word|code|phrase|key)|secret|token|(api|license|encryption) key|(one time|verif\w*|security|auth\w*|access|log ?in|sign ?in|recovery|backup|sms|card|account|routing) (code|key|number|no|answer|digits)|code)\b/
  const ordinaryWords =
    /\b(zip\w*|postal|post ?code|pin ?code|promo\w*|coupon|discount|voucher|country|language|currency|airport|search|query|find|filter|quantity|qty|amount|price|budget|count|number of|guests?|adults?|seats?|rooms?|age|year|month|day|date|time|birth\w*|dob|phone|mobile|tel\w*|user|e ?mail|login|name|address|street|city|town|state|house|flat|floor|building|company|title|subject|message|comments?|notes?|description|page|size|weight|height|width|length|min\w*|max\w*|from|to)\b/
  const postalWords = / (address|deliver\w*|city|area|postal) /
  const ordinaryTypes = [
    "email",
    "search",
    "url",
    "date",
    "month",
    "week",
    "time",
    "datetime-local",
    "range",
    "color",
    "checkbox",
    "radio",
    "file",
    "select-one",
    "select-multiple",
  ]
  const ordinaryHint =
    /^(name|given-name|family-name|additional-name|nickname|email|username|organization.*|street-address|address-.*|country.*|postal-code|bday.*|tel.*|url|language|sex)$/

  function describedKind(field: Field): Entry["kind"] {
    const masked = getComputedStyle(field).getPropertyValue("-webkit-text-security") !== "none"
    if (masked || field.matches(privateField)) return "private"
    const hints = (field.getAttribute("autocomplete") ?? "").toLowerCase().split(/\s+/)
    if (ordinaryTypes.includes(typeOf(field)) || hints.some((hint) => ordinaryHint.test(hint)))
      return "ordinary"
    const all = wording(field)
    const pinCode = postalWords.test(` ${all} `) ? " " : "code"
    const words = all.replace(ordinaryCode, " ").replace(/\bpin ?code\b/g, pinCode)
    if (secretWords.test(words)) return "private"
    return ordinaryWords.test(all) ? "ordinary" : "unknown"
  }

  /** Codes are often split into boxes for one character each. */
  function boxesAround(field: Field) {
    if (!(field instanceof HTMLInputElement)) return []
    const root = field.form ?? (field.getRootNode() as Document | ShadowRoot)
    const boxes = [...new Set<Field>([...root.querySelectorAll("input"), ...entered.keys()])]
      .filter((box) => box instanceof HTMLInputElement)
      .filter((box) => !isChoice(box))
      .filter((box) => box.maxLength === 1 || (entered.has(box) && box.value.length === 1))
    return boxes.includes(field) && boxes.length >= 3 && boxes.length <= 12 ? boxes : []
  }

  function looksLikeCode(text: string) {
    const code = text.replace(/[\s-]/g, "")
    return (
      /^\d{4,10}$/.test(code) ||
      /^(?=.*\d)(?=.*[A-Z])[A-Z\d]{6,}$/.test(code) ||
      /^(?=.*\d)(?=.*[a-z])[\w+=~-]{16,}$/i.test(text)
    )
  }

  function kindOf(field: Field): Entry["kind"] {
    if (marked.has(field)) return "private"
    const kind = describedKind(field)
    if (kind === "private") marked.add(field)
    if (kind !== "unknown") return kind
    return boxesAround(field).length || looksLikeCode(valueOf(field)) ? "private" : "unknown"
  }

  const report = (entry: Entry) => agentzViewer(JSON.stringify(entry))

  function enter(field: Field) {
    const id = entered.get(field) ?? entered.size + 1
    entered.set(field, id)
    const kind = kindOf(field)
    if (kind === "ordinary") return report({ id, kind, value: "" })
    const boxes = boxesAround(field)
    if (!boxes.length) return report({ id, kind, value: valueOf(field).slice(0, 512) })
    report({
      id: 0,
      kind,
      value: boxes
        .map((box) => box.value)
        .join("")
        .slice(0, 512),
    })
  }

  function follow(event: Event) {
    if (!event.isTrusted) return
    const [field] = event.composedPath()
    if (!(field instanceof Element)) return
    if (isEditable(field)) {
      // Remember a password field before the page reveals it as text.
      if (event.type === "input") enter(field)
      else kindOf(field)
      return
    }
    // A closed shadow root reports its host in place of the field.
    if (field.shadowRoot || (event.type !== "input" && seenHosts.has(field))) return
    seenHosts.add(field)
    closedHosts.add(field)
    report({ id: 0, kind: "ordinary", value: "" })
  }

  function isChanged(field: Field) {
    if (field instanceof HTMLSelectElement)
      return [...field.options].some((option) => option.selected !== option.defaultSelected)
    if (field instanceof HTMLInputElement && isChoice(field))
      return field.checked !== field.defaultChecked
    const initial = "defaultValue" in field ? field.defaultValue : undefined
    return valueOf(field) !== "" && valueOf(field) !== initial
  }
  const searches = (field: Field) =>
    typeOf(field) === "search" || /\b(search|query|find|filter|q)\b/.test(wording(field))

  globalThis.typing = {
    holdsEntry(strict) {
      for (const field of entered.keys()) {
        if (!field.isConnected || valueOf(field) === "") continue
        const kind = kindOf(field)
        if (kind === "private" || (strict && kind === "unknown")) return true
      }
      return false
    },
    keepWork() {
      for (const field of entered.keys()) work.add(field)
      return this.holdsWork()
    },
    holdsWork() {
      const files = document.querySelectorAll<HTMLInputElement>("input[type=file]")
      return (
        [...work].some((field) => field.isConnected && isChanged(field) && !searches(field)) ||
        [...files].some((field) => field.files?.length)
      )
    },
    forgetEntries: () => entered.clear(),
    nextClosedHost: () => closedHosts.values().next().value,
    closeHost: (host) => void closedHosts.delete(host),
    watchRoot(root) {
      if (watchedRoots.has(root)) return
      watchedRoots.add(root)
      root.addEventListener("focusin", follow, true)
      root.addEventListener("input", follow, true)
      const field = root.activeElement
      if (field && isEditable(field) && valueOf(field)) enter(field)
    },
  }
  typing.watchRoot(document)
}
