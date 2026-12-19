import { selectors, type CDPSession, type Page } from "playwright-core"

declare global {
  interface Window {
    azTargets?: Map<string, WeakRef<Element>>
    azFinish?: () => boolean
    azButtons?: WeakMap<Element, DOMRect>
  }
}

// Keep node identities in the isolated world. No attributes or script are installed
// in the site's own JavaScript environment.
await selectors.register(
  "aznode",
  () => ({
    query(_root: Node, key: string) {
      const node = window.azTargets?.get(key)?.deref()
      return node?.isConnected ? node : null
    },
    queryAll(root: Node, key: string) {
      const node = this.query(root, key)
      return node ? [node] : []
    },
  }),
  { contentScript: true }
)

// A modal can be last in DOM order, well beyond the first page of a snapshot.
await selectors.register(
  "azsurface",
  () => ({
    query() {
      let node = document.elementFromPoint(innerWidth / 2, innerHeight / 2)
      while (node && node !== document.body) {
        if (node.matches("dialog[open],[role=dialog],[role=alertdialog],[aria-modal=true]"))
          return node
        if (
          getComputedStyle(node).position === "fixed" &&
          node.querySelector("button,[role=button],input")
        )
          return node
        node = node.parentElement
      }
      return document.body
    },
    queryAll() {
      const node = this.query()
      return node ? [node] : []
    },
  }),
  { contentScript: true }
)

function inspect() {
  const elements = document.getElementsByTagName("*")
  window.azButtons = undefined
  if (elements.length > 250 || document.querySelector("iframe,frame")) return false
  let sensitive = false
  window.azTargets?.clear()
  const buttons = new WeakMap<Element, DOMRect>()
  for (const element of elements) {
    if (element.shadowRoot) return false
    if (element.matches("input,textarea,[contenteditable]")) {
      const dots = getComputedStyle(element).getPropertyValue("-webkit-text-security")
      if (element.matches("input[type=password]") || (dots && dots !== "none")) {
        sensitive = true
        const field = element instanceof HTMLInputElement || element instanceof HTMLTextAreaElement
        if (field ? element.value || element.defaultValue : element.textContent) return false
      }
    }
    if (element instanceof HTMLButtonElement) buttons.set(element, element.getBoundingClientRect())
  }
  window.azButtons = buttons
  return sensitive ? "empty" : "plain"
}

function prepare(this: Element | undefined, selector: string, action: string) {
  let element = this instanceof Element ? this : undefined
  if (!element) {
    if (!window.azButtons) return null
    const matches = document.querySelectorAll(selector)
    if (matches.length !== 1) return null
    element = matches[0]
  } else {
    if (!element.isConnected) return { stale: true }
    const targets = (window.azTargets ??= new Map())
    if (targets.size >= 512) {
      const oldest = targets.keys().next()
      if (!oldest.done) targets.delete(oldest.value)
    }
    targets.set(selector, new WeakRef(element))
  }
  if (
    action === "fill" &&
    element instanceof HTMLInputElement &&
    ["text", "search", "email", "url", "tel"].includes(element.type) &&
    !element.readOnly &&
    getComputedStyle(element).getPropertyValue("-webkit-text-security") === "none" &&
    !element.matches(":disabled,[inert] *,[aria-disabled=true],[aria-disabled=true] *") &&
    element.checkVisibility() &&
    getComputedStyle(element).visibility === "visible"
  ) {
    const { x, y, width, height } = element.getBoundingClientRect()
    if (
      width <= 0 ||
      height <= 0 ||
      x < 0 ||
      y < 0 ||
      x + width > innerWidth ||
      y + height > innerHeight
    )
      return null
    element.focus()
    if (document.activeElement !== element) return { stale: true }
    element.select()
    if (document.activeElement !== element) return { stale: true }
    return { x: x + width / 2, y: y + height / 2 }
  }
  if (action !== "click") return null
  const button = element
  if (
    !(button instanceof HTMLButtonElement) ||
    !button.isConnected ||
    (button.form && button.type === "submit") ||
    button.matches(":disabled,[inert] *,[aria-disabled=true],[aria-disabled=true] *") ||
    document.getAnimations().length
  )
    return null
  const previous = window.azButtons?.get(button)
  const { x, y, width, height } = button.getBoundingClientRect()
  if (
    !previous ||
    x !== previous.x ||
    y !== previous.y ||
    width !== previous.width ||
    height !== previous.height ||
    width < 2 ||
    height < 2 ||
    x < 0 ||
    y < 0 ||
    x + width > innerWidth ||
    y + height > innerHeight
  )
    return null
  const point = { x: Math.floor(x + width / 2), y: Math.floor(y + height / 2) }
  if (document.elementFromPoint(point.x, point.y) !== button) return null
  // Hover handlers can replace the target between the hit test and mouse-down.
  // Never retry after dispatch, even if a different element intercepted the click.
  let clicked = false
  const guard = (event: Event) => {
    if (!event.isTrusted) return
    if (event.target === button) {
      if (event.type === "click") clicked = true
      return
    }
    event.preventDefault()
    event.stopImmediatePropagation()
  }
  const events = ["pointerdown", "mousedown", "pointerup", "mouseup", "click"]
  const finish = () => {
    for (const type of events) removeEventListener(type, guard, true)
    delete window.azFinish
    clearTimeout(timer)
    return clicked
  }
  const timer = setTimeout(finish, 2000)
  window.azFinish = finish
  for (const type of events) addEventListener(type, guard, true)
  return point
}

type AXNode = Awaited<ReturnType<typeof tree>>["nodes"][number]
function tree(cdp: CDPSession) {
  return cdp.send("Accessibility.getFullAXTree")
}

function format(nodes: AXNode[]) {
  const byId = new Map(nodes.map((n) => [n.nodeId, n]))
  const lines: string[] = []
  const ids = new Set<string>()
  function visit(node: AXNode, depth: number, parentName?: string) {
    const role = String(node.role?.value)
    if (role === "InlineTextBox" || role === "ListMarker") return
    const name = String(node.name?.value ?? "")
    const text = role === "StaticText"
    if (text && (!name.trim() || name === parentName)) return
    if (!node.ignored && !["none", "generic", "LabelText", "RootWebArea"].includes(role)) {
      let line = "  ".repeat(depth) + "- " + (text ? "text" : role)
      if (name) line += " " + JSON.stringify(name)
      for (const property of node.properties ?? []) {
        const value = property.value.value
        if (["checked", "pressed", "expanded"].includes(property.name))
          line += " [" + property.name + "=" + value + "]"
        else if (
          ["selected", "disabled", "focused", "required", "readonly"].includes(property.name) &&
          value
        )
          line += " [" + property.name + "]"
        else if (property.name === "level") line += " [level=" + value + "]"
        else if (property.name === "url" && role === "link") line += " " + JSON.stringify(value)
      }
      if (!text && node.backendDOMNodeId) {
        const id = "c" + node.backendDOMNodeId
        ids.add(id)
        line += " [ref=" + id + "]"
      }
      if (node.value?.value !== undefined) line += ": " + JSON.stringify(node.value.value)
      lines.push(line)
      depth++
    }
    const label = String(node.value?.value ?? (name || parentName || ""))
    for (const id of node.childIds ?? []) {
      const child = byId.get(id)
      if (child) visit(child, depth, label)
    }
  }
  if (nodes[0]) visit(nodes[0], 0)
  return { tree: lines.join("\n"), ids }
}

export class ChromiumActions {
  private world?: number
  constructor(
    private cdp: CDPSession,
    private page: Page
  ) {}
  // A Playwright change to the utility world name disables this optimization.
  // Never evaluate these helpers in the site's default context.
  async start() {
    const { frameTree } = await this.cdp.send("Page.getFrameTree")
    this.cdp.on("Runtime.executionContextCreated", ({ context }) => {
      const aux = context.auxData
      if (
        aux?.type === "isolated" &&
        aux.frameId === frameTree.frame.id &&
        context.name.startsWith("__playwright_utility_world_")
      )
        this.world = context.id
    })
    this.cdp.on("Runtime.executionContextDestroyed", ({ executionContextId }) => {
      if (this.world === executionContextId) this.world = undefined
    })
    this.cdp.on("Runtime.executionContextsCleared", () => {
      this.world = undefined
    })
    await this.cdp.send("Runtime.enable")
  }
  private async evaluate(expression: string) {
    if (!this.world) return
    const { result, exceptionDetails } = await this.cdp.send("Runtime.evaluate", {
      expression,
      contextId: this.world,
      returnByValue: true,
    })
    if (exceptionDetails) throw new Error("Page changed. Take a fresh snapshot.")
    return result.value
  }
  async snapshot() {
    if (!this.world || this.page.frames().length !== 1) return
    const check = `(${inspect})()`
    const eligibility = await this.evaluate(check)
    if (!eligibility) return
    const { nodes } = await tree(this.cdp)
    // Autofill can populate a blank password field while Chromium builds the tree.
    if (eligibility === "empty" && (await this.evaluate(check)) !== "empty") return
    const data = format(nodes)
    if (data.tree) return { ...data, title: String(nodes[0].name?.value ?? "") }
  }
  async prepare(
    selector: string,
    key: string,
    ref: string | undefined,
    action: string,
    signal: AbortSignal
  ) {
    const world = this.world
    if (!world) {
      if (ref) throw new Error("Page changed. Take a fresh snapshot.")
      return
    }
    if (!ref && (!action || !/^[.#a-zA-Z][\w.# -]*$/.test(selector))) return

    let objectId: string | undefined
    if (ref) {
      const { object } = await this.cdp
        .send("DOM.resolveNode", { backendNodeId: Number(ref.slice(1)), executionContextId: world })
        .catch(() => {
          throw new Error("Element is stale. Take a fresh snapshot.")
        })
      if (!object.objectId) throw new Error("Element is stale. Take a fresh snapshot.")
      objectId = object.objectId
    }
    try {
      signal.throwIfAborted()
      const { result, exceptionDetails } = await this.cdp.send("Runtime.callFunctionOn", {
        ...(objectId ? { objectId } : { executionContextId: world }),
        functionDeclaration: prepare.toString(),
        arguments: [{ value: ref ? key : selector }, { value: action }],
        returnByValue: true,
      })
      if (exceptionDetails) throw new Error("Element is unavailable. Take a fresh snapshot.")
      const prepared: ReturnType<typeof prepare> = result.value
      if (world !== this.world || (prepared && "stale" in prepared))
        throw new Error("Page changed. Take a fresh snapshot.")
      return prepared
    } finally {
      if (objectId) void this.cdp.send("Runtime.releaseObject", { objectId }).catch(() => {})
    }
  }

  async click(point: { x: number; y: number }, signal: AbortSignal) {
    const world = this.world
    try {
      signal.throwIfAborted()
      await this.page.mouse.click(point.x, point.y)
    } finally {
      if (world === this.world) {
        const confirmed = await this.evaluate("window.azFinish?.()").catch((error) => {
          // A navigation can destroy the guard's execution context during dispatch.
          if (world === this.world) throw error
        })
        if (!confirmed && world === this.world)
          throw new Error("Click could not be confirmed. Inspect the page before continuing.")
      }
    }
  }
}
