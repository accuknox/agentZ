/// <reference lib="dom" />

// Pages run the source of these functions, so each may use only its own
// parameters and what a page provides.

type Labelled = HTMLElement & { labels?: NodeListOf<HTMLLabelElement> | null }

/** Helpers for every script that reads the fields of a page. */
export function fieldTools() {
  /** Everything that names a field, as lowercase words. */
  function wording(field: Labelled) {
    const root = field.getRootNode() as Document
    const labelledBy = (field.getAttribute("aria-labelledby") ?? "").split(/\s+/)
    return [
      field.getAttribute("name"),
      field.id,
      field.getAttribute("placeholder"),
      field.title,
      field.getAttribute("aria-label"),
      ...labelledBy.map((id) => id && root.getElementById?.(id)?.textContent),
      ...[...(field.labels ?? [])].map((label) => label.textContent),
    ]
      .join(" ")
      .replace(/([a-z])([A-Z])/g, "$1 $2")
      .replace(/([a-z])(\d)/gi, "$1 $2")
      .replace(/[^\p{L}\p{N}]+/gu, " ")
      .toLowerCase()
  }

  function hint(field: Element, token: string) {
    const tokens = (field.getAttribute("autocomplete") ?? "").toLowerCase().split(/\s+/)
    return tokens.includes(token)
  }

  // Wording must name a sign-in code. A field for where to send one is not a code.
  const signInCode =
    /\b(t?otp|one time (pass ?)?(code|word|pin)|(mfa|2 ?fa|two factor|verif\w*|auth\w*|security|sms|log ?in|sign ?in) (pass ?)?(code|pin))\b/
  const otherPurpose =
    /\b(get|receive|request|send|generate|phone|mobile|tel|e ?mail|name|device|address|card|cvv|cvc|csc|gift|voucher|product|secret|key|recovery|backup|(?<!one time )pass ?word)\b/

  function isCode(field: HTMLInputElement | HTMLTextAreaElement) {
    if (hint(field, "one-time-code")) return true
    if (!["text", "tel", "number", "password"].includes(field.type)) return false
    if (!["", "on", "off"].includes(field.getAttribute("autocomplete") ?? "")) return false
    const words = wording(field)
    return signInCode.test(words) && !otherPurpose.test(words)
  }

  function write(field: HTMLInputElement | HTMLTextAreaElement, value: string) {
    field.value = value
    // Split code inputs ignore an emptied box unless the event says it was deleted.
    const inputType = value ? "insertText" : "deleteContentBackward"
    const data = value || null
    field.dispatchEvent(new InputEvent("input", { bubbles: true, composed: true, inputType, data }))
  }

  /** Frameworks handle focus in a microtask. Waiting for one cannot outlast the document. */
  async function focus(field: HTMLElement) {
    field.focus()
    await null
  }

  return { wording, hint, isCode, write, focus }
}

export type FieldTools = ReturnType<typeof fieldTools>

/** An expression that runs a function inside a page. Arguments must survive JSON. */
export function inPage<Args extends unknown[]>(run: (...args: Args) => unknown, ...args: Args) {
  return `(${run})(${args.map((arg) => JSON.stringify(arg)).join(", ")})`
}

/** The same for a function that reads fields. */
export function withFields<Args extends unknown[]>(
  run: (tools: FieldTools, ...args: Args) => unknown,
  ...args: Args
) {
  const values = args.map((arg) => JSON.stringify(arg))
  return `(${run})(${[`(${fieldTools})()`, ...values].join(", ")})`
}
