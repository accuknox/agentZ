import { useEffect, useEffectEvent, useRef } from "react"
import { MousePointer2 } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import type { BrowserTab } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"
import { BrowserPrompt } from "./browser-prompt"
import type { BrowserSession } from "./browser-session"

// The hidden input keeps one zero-width character so Backspace still produces an input event.
const inputSentinel = "\u200b"
const dragDelay = 450
const maxZoom = 4

type Point = { x: number; y: number }
type Gesture =
  | { kind: "tap" | "scroll" | "drag"; last: Point }
  | { kind: "pinch"; distance: number; zoom: number; anchor: Point }
  | { kind: "done" }

function pageCoordinates(event: Point, canvas: HTMLCanvasElement, tab: BrowserTab): Point {
  const rect = canvas.getBoundingClientRect()
  return {
    x: ((event.x - rect.left) * tab.width) / rect.width,
    y: ((event.y - rect.top) * tab.height) / rect.height,
  }
}

const point = (event: Pick<MouseEvent, "clientX" | "clientY">): Point => ({
  x: event.clientX,
  y: event.clientY,
})

export function BrowserSurface({ session }: { session: BrowserSession }) {
  const {
    tab,
    canvas,
    textInput,
    send,
    view,
    compact,
    hasFrame,
    connected,
    streamError,
    setReconnect,
  } = session
  const interactive = view === "panel" || view === "fullscreen"
  const control = interactive && session.controlling && session.canOperate
  const scroller = useRef<HTMLDivElement>(null)
  const page = useRef<HTMLDivElement>(null)
  const composing = useRef(false)
  const clicks = useRef(1)
  const forwardedKeys = useRef(new Set<string>())
  const touches = useRef(new Map<number, Point>())
  const gesture = useRef<Gesture>({ kind: "done" })
  const hold = useRef<ReturnType<typeof setTimeout>>(undefined)
  const zoom = useRef(1)
  // Where the last tap landed, as a fraction of the page's height.
  const tapped = useRef(0)
  const tabId = tab?.id

  const wheel = useEffectEvent((event: WheelEvent) => {
    if (!control || !tab || !canvas.current) return
    event.preventDefault()
    let deltaX = event.deltaX
    let deltaY = event.deltaY
    switch (event.deltaMode) {
      case WheelEvent.DOM_DELTA_LINE:
        deltaX *= 16
        deltaY *= 16
        break
      case WheelEvent.DOM_DELTA_PAGE:
        deltaX *= tab.width
        deltaY *= tab.height
        break
    }
    send({ type: "wheel", ...pageCoordinates(point(event), canvas.current, tab), deltaX, deltaY })
  })
  useEffect(() => {
    const node = canvas.current
    if (!node) return
    const listener = (event: WheelEvent) => wheel(event)
    node.addEventListener("wheel", listener, { passive: false })
    return () => node.removeEventListener("wheel", listener)
  }, [canvas, tabId])

  // Zoom belongs to one page under control. It never changes the page itself.
  useEffect(() => {
    const node = page.current
    return () => {
      clearTimeout(hold.current)
      zoom.current = 1
      if (node) node.style.width = ""
    }
  }, [tabId, control])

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
  }, [control, textInput])

  if (!tab) return null
  const contained = view === "card" || (view === "fullscreen" && !compact)

  const mouse = (action: "down" | "move" | "up", at: Point, button = 0) => {
    if (!canvas.current || button === 1) return
    const position = pageCoordinates(at, canvas.current, tab)
    if (action === "move") send({ type: "mouse", action, ...position })
    else
      send({
        type: "mouse",
        action,
        ...position,
        button: button === 2 ? "right" : "left",
        clickCount: clicks.current,
      })
  }

  function touchDown(id: number, at: Point) {
    touches.current.set(id, at)
    clearTimeout(hold.current)
    const [first, second] = touches.current.values()
    if (!first || !second) {
      const next: Gesture = { kind: "tap", last: at }
      gesture.current = next
      clicks.current = 1
      hold.current = setTimeout(() => {
        next.kind = "drag"
        mouse("down", next.last)
      }, dragDelay)
      return
    }
    if (gesture.current.kind === "drag") send({ type: "resetInput" })
    const rect = page.current?.getBoundingClientRect()
    if (!rect) return
    gesture.current = {
      kind: "pinch",
      distance: Math.hypot(first.x - second.x, first.y - second.y),
      zoom: zoom.current,
      anchor: {
        x: ((first.x + second.x) / 2 - rect.left) / rect.width,
        y: ((first.y + second.y) / 2 - rect.top) / rect.height,
      },
    }
  }

  function touchMove(id: number, at: Point) {
    if (!touches.current.has(id)) return
    touches.current.set(id, at)
    const current = gesture.current
    if (current.kind === "pinch") {
      const [first, second] = touches.current.values()
      const view = scroller.current
      if (!first || !second || !page.current || !view) return
      const distance = Math.hypot(first.x - second.x, first.y - second.y)
      zoom.current = Math.min(
        maxZoom,
        Math.max(1, (current.zoom * distance) / Math.max(1, current.distance))
      )
      // Resized directly, because a render per touch event would lag the fingers.
      page.current.style.width = `${zoom.current * 100}%`
      const rect = view.getBoundingClientRect()
      const centre = { x: (first.x + second.x) / 2, y: (first.y + second.y) / 2 }
      view.scrollLeft = current.anchor.x * page.current.offsetWidth - (centre.x - rect.left)
      view.scrollTop = current.anchor.y * page.current.offsetHeight - (centre.y - rect.top)
      return
    }
    if (current.kind === "done") return
    if (current.kind === "drag") {
      current.last = at
      mouse("move", at)
      return
    }
    const deltaX = current.last.x - at.x
    const deltaY = current.last.y - at.y
    if (current.kind === "tap" && Math.abs(deltaX) + Math.abs(deltaY) < 8) return
    clearTimeout(hold.current)
    current.kind = "scroll"
    current.last = at
    if (!canvas.current || !tab) return
    const scale = tab.width / canvas.current.getBoundingClientRect().width
    send({
      type: "wheel",
      ...pageCoordinates(at, canvas.current, tab),
      deltaX: deltaX * scale,
      deltaY: deltaY * scale,
    })
  }

  function touchUp(id: number, at: Point) {
    touches.current.delete(id)
    clearTimeout(hold.current)
    const { kind } = gesture.current
    gesture.current = { kind: "done" }
    if (kind === "tap") mouse("down", at)
    if (kind === "tap" || kind === "drag") mouse("up", at)
    const rect = canvas.current?.getBoundingClientRect()
    if (rect) tapped.current = (at.y - rect.top) / rect.height
  }

  const resetPointer = () => {
    touches.current.clear()
    clearTimeout(hold.current)
    gesture.current = { kind: "done" }
    if (control) send({ type: "resetInput" })
  }

  return (
    <div ref={scroller} className="relative flex size-full overflow-auto">
      {(!hasFrame && !tab.dialog) || streamError ? (
        <div
          role="status"
          className={cn(
            "absolute inset-x-0 z-10 flex justify-center px-2",
            hasFrame ? "bottom-3" : "inset-y-0 items-center"
          )}
        >
          <div className="flex items-center gap-2 rounded-md bg-background/90 px-2 py-1 text-xs text-muted-foreground shadow-xs">
            {!streamError || streamError.retrying ? <Spinner className="size-3 shrink-0" /> : null}
            <span>
              {streamError?.message ?? (connected ? "Waiting for the page..." : "Connecting...")}
            </span>
            {streamError && interactive ? (
              <Button size="xs" variant="ghost" onClick={() => setReconnect((value) => value + 1)}>
                Retry
              </Button>
            ) : null}
          </div>
        </div>
      ) : null}
      <div
        ref={page}
        className={cn("relative m-auto shrink-0", !contained && "w-full")}
        style={{
          aspectRatio: `${tab.width} / ${tab.height}`,
          // Scale the picture to its frame. The automated page keeps its size.
          width: contained ? `min(100cqw, calc(100cqh * ${tab.width / tab.height}))` : undefined,
        }}
      >
        <canvas
          ref={canvas}
          tabIndex={control ? 0 : -1}
          aria-label="Live browser page"
          aria-busy={!hasFrame}
          className={cn(
            "block size-full bg-white outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset",
            control ? "touch-none data-[page-pointer]:cursor-pointer" : "touch-auto",
            !hasFrame && "invisible"
          )}
          onPointerDown={(event) => {
            if (!control) return
            event.currentTarget.setPointerCapture(event.pointerId)
            if (event.pointerType !== "touch") {
              textInput.current?.focus({ preventScroll: true })
              return
            }
            // Keeps the focused input, and so the keyboard, as it is. It also
            // stops the browser from repeating the tap as mouse events.
            event.preventDefault()
            touchDown(event.pointerId, point(event))
          }}
          onMouseDown={(event) => {
            if (!control) return
            // Prevent the canvas's default mouse focus from stealing the
            // textarea. Mouse events carry the browser's click count.
            event.preventDefault()
            clicks.current = Math.max(1, Math.min(3, event.detail))
            mouse("down", point(event), event.button)
          }}
          onPointerMove={(event) => {
            if (!control) return
            if (event.pointerType === "touch") touchMove(event.pointerId, point(event))
            else mouse("move", point(event))
          }}
          onPointerUp={(event) => {
            if (!control || !event.currentTarget.hasPointerCapture(event.pointerId)) return
            if (event.pointerType === "touch") touchUp(event.pointerId, point(event))
            else mouse("up", point(event), event.button)
          }}
          onLostPointerCapture={(event) => {
            // Lifting a finger releases its capture too. Only an interrupted
            // gesture, or a mouse leaving the window, still holds a button.
            if (event.pointerType !== "touch" || touches.current.has(event.pointerId))
              resetPointer()
          }}
          onPointerCancel={resetPointer}
          onContextMenu={(event) => {
            if (control) event.preventDefault()
          }}
        />
        {tab.cursor && hasFrame ? (
          <span
            aria-hidden
            className="pointer-events-none absolute motion-safe:transition-[left,top] motion-safe:duration-200"
            style={{
              left: `${(100 * tab.cursor.x) / tab.width}%`,
              top: `${(100 * tab.cursor.y) / tab.height}%`,
            }}
          >
            {tab.cursor.click ? (
              <span
                key={`${tab.cursor.x}:${tab.cursor.y}`}
                className="absolute -top-3 -left-3 size-6 rounded-full border-2 border-primary opacity-0 motion-safe:animate-in motion-safe:duration-500 motion-safe:fade-in-90 motion-safe:zoom-in-50 motion-reduce:hidden"
              />
            ) : null}
            <MousePointer2 className="absolute -top-0.75 -left-0.75 size-5 fill-primary stroke-white stroke-[1.5] drop-shadow-sm" />
          </span>
        ) : null}
        {interactive ? (
          <>
            <BrowserPrompt {...session} control={control} />
            <textarea
              ref={textInput}
              aria-label="Browser keyboard input"
              title="Press Shift+Escape to leave the browser page."
              defaultValue={inputSentinel}
              onFocus={(event) => {
                event.currentTarget.value = inputSentinel
                event.currentTarget.setSelectionRange(1, 1)
              }}
              className="absolute top-0 left-0 size-px text-base opacity-0"
              disabled={!control}
              autoCapitalize="off"
              autoCorrect="off"
              autoComplete="off"
              spellCheck={false}
              onKeyDown={(event) => {
                if (!control || composing.current || event.nativeEvent.isComposing) return
                if (event.key === "Escape" && event.shiftKey) {
                  event.preventDefault()
                  event.currentTarget.blur()
                  canvas.current?.focus()
                  return
                }
                if (
                  (event.ctrlKey || event.metaKey) &&
                  ["c", "v"].includes(event.key.toLowerCase())
                )
                  return
                if (event.shiftKey && event.key === "Insert") return
                if (event.key.length === 1 && !event.ctrlKey && !event.metaKey && !event.altKey)
                  return
                event.preventDefault()
                forwardedKeys.current.add(event.key)
                send({ type: "key", action: "down", key: event.key })
              }}
              onKeyUp={(event) => {
                if (control && !composing.current && forwardedKeys.current.delete(event.key))
                  send({ type: "key", action: "up", key: event.key })
              }}
              onInput={(event) => {
                if (!control || composing.current) return
                const native = event.nativeEvent
                if (native instanceof InputEvent && native.isComposing) return
                if (
                  native instanceof InputEvent &&
                  ["deleteContentBackward", "deleteContentForward"].includes(native.inputType)
                ) {
                  const key = native.inputType === "deleteContentBackward" ? "Backspace" : "Delete"
                  send({ type: "key", action: "down", key })
                  send({ type: "key", action: "up", key })
                } else {
                  const text = event.currentTarget.value.replace(inputSentinel, "")
                  if (text) send({ type: "text", text })
                }
                event.currentTarget.value = inputSentinel
              }}
              onCompositionStart={() => {
                composing.current = true
              }}
              onCompositionEnd={(event) => {
                composing.current = false
                if (control && event.data) send({ type: "text", text: event.data })
                event.currentTarget.value = inputSentinel
              }}
              onPaste={(event) => {
                if (!control) return
                event.preventDefault()
                send({ type: "text", text: event.clipboardData.getData("text/plain") })
              }}
              onCopy={(event) => {
                if (!control) return
                event.preventDefault()
                send({ type: "copy" })
              }}
            />
          </>
        ) : null}
      </div>
    </div>
  )
}
