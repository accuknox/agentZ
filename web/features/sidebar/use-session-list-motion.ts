import { useCallback, useLayoutEffect, useRef } from "react"

export function useSessionListMotion(
  key: string,
  visible = true,
  origin: "above" | "below" = "below"
) {
  const ref = useRef<HTMLUListElement>(null)
  const positions = useRef<Map<
    HTMLLIElement,
    { top: number; left: number; width: number; height: number }
  > | null>(null)
  const running = useRef(
    new Map<HTMLLIElement, { animation: Animation; offset: number; opacity: number }>()
  )
  const exiting = useRef(new Set<HTMLLIElement>())
  const layout = useRef({ top: 0, left: 0, scrollTop: 0 })

  const cancel = useCallback(() => {
    for (const { animation } of running.current.values()) animation.cancel()
    running.current.clear()
    for (const node of exiting.current) node.remove()
    exiting.current.clear()
  }, [])

  useLayoutEffect(() => {
    if (!visible) return
    const media = window.matchMedia("(prefers-reduced-motion: reduce)")
    const onChange = () => {
      if (!media.matches) return
      cancel()
      positions.current = null
    }
    const onResize = () => {
      cancel()
      positions.current = null
    }
    window.addEventListener("resize", onResize)
    media.addEventListener("change", onChange)
    return () => {
      window.removeEventListener("resize", onResize)
      media.removeEventListener("change", onChange)
      cancel()
      positions.current = null
    }
  }, [cancel, visible])

  useLayoutEffect(() => {
    const parent = ref.current
    if (!parent || !visible || window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
      cancel()
      positions.current = null
      return
    }
    const next: NonNullable<typeof positions.current> = new Map()
    const offsets = new Map<HTMLLIElement, { offset: number; opacity: number }>()
    for (const [node, previous] of running.current) {
      const progress = previous.animation.effect?.getComputedTiming().progress ?? 0
      offsets.set(node, {
        offset: previous.offset * (1 - progress),
        opacity: previous.opacity + (1 - previous.opacity) * progress,
      })
    }
    // Read all geometry before writing styles, avoiding a reflow for each row.
    for (const node of parent.querySelectorAll<HTMLLIElement>(":scope > li:not([data-exiting])")) {
      next.set(node, {
        top: node.offsetTop,
        left: node.offsetLeft,
        width: node.offsetWidth,
        height: node.offsetHeight,
      })
    }
    const previous = positions.current
    positions.current = next
    let changed = 0
    for (const node of previous?.keys() ?? []) if (!next.has(node)) changed++
    for (const node of next.keys()) if (!previous?.has(node)) changed++
    const animate = previous !== null && changed <= 40
    const bounds = parent.getBoundingClientRect()
    const scroller = parent.closest<HTMLElement>(".overflow-y-auto")
    const scrollTop = scroller?.scrollTop ?? 0
    const previousLayout = layout.current
    layout.current = { top: bounds.top, left: bounds.left, scrollTop }
    const top = bounds.top
    const oldTop = previousLayout.top - (scrollTop - previousLayout.scrollTop)
    const height = parent.ownerDocument.documentElement.clientHeight
    // Shelf expansion moves the list without changing its row order.
    const observer = new ResizeObserver(() => {
      if (!parent.isConnected) {
        observer.disconnect()
        return
      }
      const rect = parent.getBoundingClientRect()
      layout.current = { top: rect.top, left: rect.left, scrollTop: scroller?.scrollTop ?? 0 }
    })
    observer.observe(parent.closest("[data-session-shelves]") ?? parent)
    if (!animate) {
      cancel()
      return () => observer.disconnect()
    }
    const timing = { duration: 150, easing: "ease-out" }
    for (const [node, position] of previous) {
      if (next.has(node) || position.height === 0) continue
      if (oldTop + position.top >= height || oldTop + position.top + position.height <= 0) continue
      const current = offsets.get(node)
      const travel = (origin === "above" ? -1 : 1) * Math.min(40, position.height)
      const clone = parent.ownerDocument.importNode(node, true)
      clone.dataset.exiting = ""
      clone.inert = true
      clone.setAttribute("aria-hidden", "true")
      clone.removeAttribute("id")
      for (const child of clone.querySelectorAll("[id]")) {
        if (child.namespaceURI !== "http://www.w3.org/2000/svg") child.removeAttribute("id")
      }
      Object.assign(clone.style, {
        // Exit geometry must survive the source shelf shrinking underneath it.
        position: "fixed",
        top: `${oldTop + position.top + (current?.offset ?? 0)}px`,
        left: `${previousLayout.left + position.left}px`,
        zIndex: "50",
        width: `${position.width}px`,
        height: `${position.height}px`,
        margin: "0",
        pointerEvents: "none",
        transform: "none",
        transition: "none",
      })
      parent.ownerDocument.body.append(clone)
      exiting.current.add(clone)
      const animation = clone.animate(
        [
          { opacity: current?.opacity ?? 1, transform: "translateY(0)" },
          { opacity: 0, transform: `translateY(${travel}px)` },
        ],
        timing
      )
      running.current.get(node)?.animation.cancel()
      running.current.delete(node)
      running.current.set(clone, { animation, offset: 0, opacity: 1 })
      animation.onfinish = () => {
        clone.remove()
        exiting.current.delete(clone)
        running.current.delete(clone)
      }
    }
    for (const [node, position] of next) {
      const old = previous.get(node)
      // Offscreen rows need no animation or compositor layers.
      const start = top + (old?.top ?? position.top)
      const end = top + position.top
      if (Math.min(start, end) >= height || Math.max(start, end) + position.height <= 0) continue
      // Leave an in-flight entry alone when a second update changes another row.
      if (old?.top === position.top && running.current.has(node)) continue
      const offset = old
        ? old.top - position.top + (offsets.get(node)?.offset ?? 0)
        : (origin === "above" ? -1 : 1) * Math.min(40, position.height)
      if ((old && offset === 0) || position.height === 0) continue
      const opacity = offsets.get(node)?.opacity ?? (old ? 1 : 0)
      running.current.get(node)?.animation.cancel()
      const animation = node.animate(
        [
          { transform: `translateY(${offset}px)`, opacity },
          { transform: "translateY(0)", opacity: 1 },
        ],
        timing
      )
      running.current.set(node, { animation, offset, opacity })
      animation.onfinish = () => {
        if (running.current.get(node)?.animation === animation) running.current.delete(node)
      }
    }
    return () => observer.disconnect()
  }, [cancel, key, origin, visible])
  return ref
}
