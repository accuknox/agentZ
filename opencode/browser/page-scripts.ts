/// <reference lib="dom" />

// Pages run the source of these functions, so each may use only its own
// parameters and what a page provides.

/** Makes a page cheap to stream, and reports when the pointer is over a link. */
export function preparePage() {
  function addStyle(css: string) {
    const sheet = new CSSStyleSheet()
    sheet.replaceSync(css)
    document.adoptedStyleSheets = [...document.adoptedStyleSheets, sheet]
  }
  // Each blink would send the whole page to every viewer.
  addStyle(":root { caret-animation: manual; }")
  // Native picker windows are outside the screencast. Use an in-page picker for
  // focused, single-row selects in browsers that support it.
  if (CSS.supports("appearance", "base-select")) {
    const picker = "select:is(:hover, :focus, :open):not([multiple]):not([size])"
    addStyle(
      `${picker}, ${picker}::picker(select) { appearance: base-select !important; }
       ${picker}::picker-icon { display: none; }`
    )
  }

  let active: boolean | undefined
  function hint(pointer: boolean) {
    if (active === pointer) return
    active = pointer
    agentzViewer(pointer ? "1" : "0")
  }
  addEventListener(
    "pointerover",
    ({ isTrusted, target }) => {
      if (isTrusted) hint(target instanceof Element && !!target.closest("a:any-link"))
    },
    true
  )
  addEventListener(
    "pointerout",
    ({ isTrusted, relatedTarget }) => {
      if (isTrusted && !relatedTarget) hint(false)
    },
    true
  )
}

/** The person's security key is not attached to this machine, so sites must offer another way. */
export function refusePasskeys() {
  if (!window.PublicKeyCredential) return
  const container = CredentialsContainer.prototype
  const { get, create } = container
  const refuse = () =>
    Promise.reject(new DOMException("Use another sign-in method", "NotAllowedError"))
  container.get = function (options) {
    return options?.publicKey ? refuse() : get.call(this, options)
  }
  container.create = function (options) {
    return options?.publicKey ? refuse() : create.call(this, options)
  }
  PublicKeyCredential.isConditionalMediationAvailable = async () => false
  PublicKeyCredential.isUserVerifyingPlatformAuthenticatorAvailable = async () => false
}

/** The selected text, in whichever frame or shadow root has focus. Never that of a password. */
export function readSelection() {
  let root = document
  let field = root.activeElement
  for (;;) {
    const inner = field instanceof HTMLIFrameElement ? field.contentDocument : undefined
    if (field?.shadowRoot?.activeElement) field = field.shadowRoot.activeElement
    else if (inner?.activeElement) {
      root = inner
      field = inner.activeElement
    } else break
  }
  const { type, value, selectionStart, selectionEnd } = (field ?? {}) as Partial<HTMLInputElement>
  if (type === "password") return ""
  const start = selectionStart ?? 0
  const end = selectionEnd ?? 0
  if (typeof value === "string" && end > start) return value.slice(start, end)
  return root.getSelection()?.toString() ?? ""
}

/** Whether a password or code is filled in, typed or not. */
export function holdsPrivateField(privateField: string) {
  return [...document.querySelectorAll("input")].some((field) => {
    const masked = getComputedStyle(field).getPropertyValue("-webkit-text-security") !== "none"
    return field.value && (masked || field.matches(privateField))
  })
}

/** Whether the page is at an address and visibly shows a text, placeholder or image description. */
export function showsPage(urlIncludes: string, text: string) {
  if (!location.href.includes(urlIncludes)) return false
  const clean = (value: string) => value.toLowerCase().trim().replace(/\s+/g, " ")
  const wanted = clean(text)
  if (!wanted || clean(document.body?.innerText ?? "").includes(wanted)) return true
  const described = document.querySelectorAll("[placeholder], [alt]")
  return [...described].some((element) => {
    const words = element.getAttribute("placeholder") || element.getAttribute("alt") || ""
    return element.checkVisibility() && clean(words).includes(wanted)
  })
}
