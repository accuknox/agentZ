import { useEffect, useRef, type RefObject } from "react"
import type { BrowserInput } from "@/lib/gateway/client"

const dragDelay = 450
const maxZoom = 4

export type Point = { x: number; y: number }
type Gesture =
  | { kind: "tap" | "scroll" | "drag"; last: Point }
  | { kind: "pinch"; distance: number; zoom: number; anchor: Point }
  | { kind: "done" }

const between = (a: Point, b: Point): Point => ({ x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 })

/** Turns touches on the page into taps, drags, scrolling and zoom. */
export function useBrowserTouch({
  scroller,
  page,
  textInput,
  tabId,
  control,
  mouse,
  scroll,
  send,
}: {
  scroller: RefObject<HTMLDivElement | null>
  page: RefObject<HTMLDivElement | null>
  textInput: RefObject<HTMLTextAreaElement | null>
  tabId?: string
  control: boolean
  mouse: (action: "down" | "move" | "up", at: Point) => void
  /** Scrolls by a distance on screen. */
  scroll: (at: Point, distance: Point) => void
  send: (input: BrowserInput) => void
}) {
  const touches = useRef(new Map<number, Point>())
  const gesture = useRef<Gesture>({ kind: "done" })
  const hold = useRef<ReturnType<typeof setTimeout>>(undefined)
  const zoom = useRef(1)
  // Where the last tap landed, as a fraction of the page's height.
  const tapped = useRef(0)

  // Zoom belongs to one page under control. It never changes the page itself.
  useEffect(() => {
    const node = page.current
    return () => {
      clearTimeout(hold.current)
      zoom.current = 1
      node?.style.removeProperty("--zoom")
    }
  }, [page, tabId, control])

  // Opening the keyboard shrinks the view. Keep the tapped field inside it.
  useEffect(() => {
    const node = scroller.current
    if (!control || !node) return
    const observer = new ResizeObserver(() => {
      if (document.activeElement !== textInput.current) return
      node.scrollTop = tapped.current * node.scrollHeight - node.clientHeight / 2
    })
    observer.observe(node)
    return () => observer.disconnect()
  }, [control, scroller, textInput])

  function down(id: number, at: Point) {
    touches.current.set(id, at)
    clearTimeout(hold.current)
    const [first, second] = touches.current.values()
    if (!first || !second) {
      const next: Gesture = { kind: "tap", last: at }
      gesture.current = next
      hold.current = setTimeout(() => {
        next.kind = "drag"
        mouse("down", next.last)
      }, dragDelay)
      return
    }
    if (gesture.current.kind === "drag") send({ type: "resetInput" })
    const rect = page.current?.getBoundingClientRect()
    if (!rect) return
    const centre = between(first, second)
    gesture.current = {
      kind: "pinch",
      distance: Math.hypot(first.x - second.x, first.y - second.y),
      zoom: zoom.current,
      anchor: { x: (centre.x - rect.left) / rect.width, y: (centre.y - rect.top) / rect.height },
    }
  }

  function pinch({ distance, zoom: initial, anchor }: Extract<Gesture, { kind: "pinch" }>) {
    const [first, second] = touches.current.values()
    const view = scroller.current
    if (!first || !second || !page.current || !view) return
    const ratio = Math.hypot(first.x - second.x, first.y - second.y) / Math.max(1, distance)
    zoom.current = Math.min(maxZoom, Math.max(1, initial * ratio))
    // Resized directly, because a render per touch event would lag the fingers.
    page.current.style.setProperty("--zoom", String(zoom.current))
    const rect = view.getBoundingClientRect()
    const centre = between(first, second)
    view.scrollTo(
      anchor.x * page.current.offsetWidth - (centre.x - rect.left),
      anchor.y * page.current.offsetHeight - (centre.y - rect.top)
    )
  }

  function move(id: number, at: Point) {
    if (!touches.current.has(id)) return
    touches.current.set(id, at)
    const current = gesture.current
    switch (current.kind) {
      case "done":
        return
      case "pinch":
        return pinch(current)
      case "drag":
        current.last = at
        return mouse("move", at)
    }
    const distance = { x: current.last.x - at.x, y: current.last.y - at.y }
    if (current.kind === "tap" && Math.abs(distance.x) + Math.abs(distance.y) < 8) return
    clearTimeout(hold.current)
    current.kind = "scroll"
    current.last = at
    scroll(at, distance)
  }

  function up(id: number, at: Point) {
    touches.current.delete(id)
    clearTimeout(hold.current)
    const { kind } = gesture.current
    gesture.current = { kind: "done" }
    if (kind === "tap") mouse("down", at)
    if (kind === "tap" || kind === "drag") mouse("up", at)
    const rect = page.current?.getBoundingClientRect()
    if (rect) tapped.current = (at.y - rect.top) / rect.height
  }

  return {
    down,
    move,
    up,
    isDown: (id: number) => touches.current.has(id),
    cancel: () => {
      touches.current.clear()
      clearTimeout(hold.current)
      gesture.current = { kind: "done" }
    },
  }
}
