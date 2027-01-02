/// <reference lib="dom" />

import type { FieldTools } from "./fields"

/**
 * Finds the one sign-in form of a page, and fills, submits and clears it. Pages run its source.
 *
 * Forms shadow their own properties with field names such as "action", so their attributes and
 * methods are always reached through the prototype.
 */
export async function readLoginForm({ hint, isCode, write, focus }: FieldTools, initial: boolean) {
  type Step = "username" | "password" | "code"
  type Button = HTMLButtonElement | HTMLInputElement

  const attribute = (element: Element, name: string) =>
    Element.prototype.getAttribute.call(element, name) ?? ""
  const choices = ["checkbox", "radio", "submit", "button", "image", "reset"]

  // A code is one field, or one box for each character. Without an autocomplete
  // hint, nothing else may be asked for in the form.
  function findCode(fields: HTMLInputElement[]) {
    const hinted = fields.filter((field) => hint(field, "one-time-code"))
    const labelled = fields.filter(isCode)
    const form = labelled[0]?.form
    const asked = fields.filter((field) => field.form === form && !choices.includes(field.type))
    if (form && labelled.every((field) => asked.includes(field))) {
      const split = asked.every(
        (field) => field.maxLength === 1 || (field.maxLength < 0 && labelled.includes(field))
      )
      if (split && asked.length >= 4 && asked.length <= 10) return asked
      const roomy = asked[0].maxLength < 0 || asked[0].maxLength >= 4
      if (!hinted.length && asked.length === 1 && roomy) return asked
    }
    return hinted.length === 1 ? hinted : []
  }

  function findStep(
    fields: HTMLInputElement[]
  ): { step: Step; username?: HTMLInputElement; secrets: HTMLInputElement[] } | undefined {
    const codes = findCode(fields)
    const hinted = fields.some((field) => hint(field, "one-time-code"))
    const passwords = fields.filter((field) => field.type === "password" && !codes.includes(field))
    const names = fields.filter((field) => hint(field, "username"))
    if (!passwords.length) {
      if (codes.length) return { step: "code", secrets: codes }
      if (hinted || names.length !== 1) return
      return { step: "username", username: names[0], secrets: [] }
    }
    const [password] = passwords
    if (passwords.length > 1 || hinted || hint(password, "new-password")) return
    const before = fields
      .slice(0, fields.indexOf(password))
      .filter(
        (field) => field.form === password.form && ["text", "email", "tel"].includes(field.type)
      )
    const username = before.find((field) => names.includes(field)) ?? before.at(-1)
    return { step: "password", username, secrets: passwords }
  }

  function read() {
    if (location.protocol !== "https:" || self.origin !== location.origin) return
    const fields = [...document.querySelectorAll("input")].filter(
      (field) =>
        !field.disabled &&
        !field.readOnly &&
        field.checkVisibility({ opacityProperty: true, visibilityProperty: true })
    )
    const found = findStep(fields)
    const form = (found?.secrets[0] ?? found?.username)?.form
    if (!found || !form) return
    const button = [...document.querySelectorAll<Button>("button, input")].find(
      (item) => item.form === form && ["submit", "image"].includes(item.type)
    )
    const setting = (name: string) =>
      (button && attribute(button, "form" + name)) || attribute(form, name)
    const action = URL.parse(setting("action") || location.href, document.baseURI)
    if (action?.origin !== location.origin) return
    if (!["", "_self", "_top"].includes(setting("target").toLowerCase())) return
    if (setting("method").toLowerCase() === "dialog") return
    if (button && attribute(button, "formmethod").toLowerCase() === "get") return
    return { ...found, form, button, action: action.href }
  }

  // The document can finish loading before the app renders its sign-in or next step.
  let bound = read()
  const blank = () => !document.body?.innerText.trim()
  if (!bound && location.protocol === "https:" && (initial || blank())) {
    const deadline = performance.now() + 3500
    while (!bound && performance.now() < deadline) {
      await new Promise((resolve) => setTimeout(resolve, 100))
      bound = read()
      if (!initial && !blank()) break
    }
  }

  /** The form, if it is still the one that was found. */
  function current() {
    const now = read()
    if (!bound || !now) return
    const same =
      now.step === bound.step &&
      now.username === bound.username &&
      now.form === bound.form &&
      now.action === bound.action &&
      now.secrets.length === bound.secrets.length &&
      now.secrets.every((field, index) => field === bound?.secrets[index])
    return same ? bound : undefined
  }

  async function enter(field: HTMLInputElement, value: string) {
    await focus(field)
    if (!current()) return false
    write(field, value)
    field.dispatchEvent(new Event("change", { bubbles: true }))
    return true
  }

  let submitted = false
  return {
    step: bound?.step ?? "manual",
    origin: self.origin,

    async fill(name: string, secret: string) {
      const found = current()
      if (!found) return false
      const { form, username, secrets } = found
      // A page that fails to handle its own submission must not put values in the URL.
      Element.prototype.setAttribute.call(form, "method", "post")
      addEventListener("submit", (event) => (submitted ||= event.target === form), true)
      if (username && name && !(await enter(username, name))) return false
      const values = secrets.length > 1 ? [...secret.replace(/[\s-]/g, "")] : [secret]
      // A code that does not fit is rejected without entering any of it.
      if (values.length !== secrets.length) return true
      for (const [index, field] of secrets.entries())
        if (!(await enter(field, values[index]))) return false
      return true
    },

    submit() {
      const found = current()
      if (submitted || !found) return
      const { form, button, secrets } = found
      if (secrets.length > 1 && secrets.some((field) => !field.value)) return
      if (button?.disabled) return
      const valid =
        Element.prototype.hasAttribute.call(form, "novalidate") ||
        HTMLFormElement.prototype.checkValidity.call(form)
      if (valid) HTMLFormElement.prototype.requestSubmit.call(form, button)
    },

    async clear() {
      // Split boxes can shift left as one is emptied, so the last goes first.
      for (const field of [bound?.username, ...(bound?.secrets ?? [])].toReversed()) {
        if (!field?.value) continue
        await focus(field)
        write(field, "")
        field.dispatchEvent(new Event("change", { bubbles: true }))
      }
    },
  }
}

/** Clears private fields, and says whether one still held a value. Pages run its source. */
export async function clearSecrets({ isCode, write, focus }: FieldTools, ...secrets: string[]) {
  const fields = [
    ...document.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>("input, textarea"),
  ]
  const codes = fields.filter(isCode)
  let held = false
  for (const field of fields.toReversed()) {
    const box = field.maxLength === 1 && codes.some((code) => code.form === field.form)
    const sensitive = field.type === "password" || codes.includes(field) || box
    const values = [field.value, field.defaultValue].filter(Boolean)
    if (!values.some((value) => sensitive || secrets.includes(value))) continue
    held = true
    await focus(field)
    field.defaultValue = ""
    write(field, "")
  }
  return held
}
