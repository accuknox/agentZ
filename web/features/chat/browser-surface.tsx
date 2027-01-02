import { useEffect, useEffectEvent, useRef } from "react"
import { MousePointer2 } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Spinner } from "@/components/ui/spinner"
import type { BrowserTab } from "@/lib/gateway/client"
import { cn } from "@/lib/utils"
import { BrowserKeyboard } from "./browser-keyboard"
import { BrowserPrompt } from "./browser-prompt"
import type { BrowserSession } from "./browser-session"
import { useBrowserTouch, type Point } from "./browser-touch"

const point = (event: Pick<MouseEvent, "clientX" | "clientY">): Point => ({
  x: event.clientX,
  y: event.clientY,
})

/** Shows the live page, and sends it what a person in control does there. */
export function BrowserSurface({ session }: { session: BrowserSession }) {
  const { tab, canvas, picture, textInput, send, view, compact, hasFrame, filling } = session
  const interactive = view === "panel"
  const control = interactive && session.held && session.canOperate
  const scroller = useRef<HTMLDivElement>(null)
  const page = useRef<HTMLDivElement>(null)
  const clicks = useRef(1)
  const mouseHeld = useRef(false)
  const tabId = tab?.id

  /** Where a point on screen is on the page its picture shows, and how large the page is there. */
  function locate(at: Point) {
    const shown = picture.current?.page ?? tab
    const rect = canvas.current?.getBoundingClientRect()
    if (!shown || !rect) return
    const scaleX = shown.width / rect.width
    const scaleY = shown.height / rect.height
    return { x: (at.x - rect.left) * scaleX, y: (at.y - rect.top) * scaleY, scale: scaleX }
  }

  const mouse = (action: "down" | "move" | "up", at: Point, button = 0) => {
    const target = locate(at)
    if (!target || (button !== 0 && button !== 2)) return
    const { x, y } = target
    if (action === "move") return send({ type: "mouse", action, x, y })
    send({
      type: "mouse",
      action,
      x,
      y,
      button: button === 2 ? "right" : "left",
      clickCount: clicks.current,
    })
  }

  const touch = useBrowserTouch({
    scroller,
    page,
    textInput,
    tabId,
    control,
    mouse,
    scroll(at, distance) {
      const target = locate(at)
      if (!target) return
      const { x, y, scale } = target
      send({ type: "wheel", x, y, deltaX: distance.x * scale, deltaY: distance.y * scale })
    },
    send,
  })

  const wheel = useEffectEvent((event: WheelEvent) => {
    const target = locate(point(event))
    if (!control || !tab || !target) return
    event.preventDefault()
    const units = {
      [WheelEvent.DOM_DELTA_PIXEL]: { x: 1, y: 1 },
      [WheelEvent.DOM_DELTA_LINE]: { x: 16, y: 16 },
      [WheelEvent.DOM_DELTA_PAGE]: { x: tab.width, y: tab.height },
    }[event.deltaMode]
    if (!units) return
    const { x, y } = target
    const { deltaX, deltaY } = event
    send({ type: "wheel", x, y, deltaX: deltaX * units.x, deltaY: deltaY * units.y })
  })
  useEffect(() => {
    const node = canvas.current
    if (!node) return
    const listener = (event: WheelEvent) => wheel(event)
    node.addEventListener("wheel", listener, { passive: false })
    return () => node.removeEventListener("wheel", listener)
  }, [canvas, tabId])

  const reset = () => {
    touch.cancel()
    mouseHeld.current = false
    if (control) send({ type: "resetInput" })
  }

  if (!tab) return null
  // The whole page fits its frame, except under control, where it fills the view, and on a small
  // screen, where a keyboard may cover most of that frame.
  const wide = interactive && (filling || compact)
  const width = wide ? "100%" : `min(100cqw, calc(100cqh * ${tab.width / tab.height}))`
  const fills = interactive && filling

  return (
    <div ref={scroller} className="relative flex size-full overflow-auto">
      <StreamStatus session={session} interactive={interactive} />
      <div
        ref={page}
        className={cn("relative m-auto shrink-0", fills && "h-full overflow-clip bg-background")}
        style={{
          aspectRatio: fills ? undefined : `${tab.width} / ${tab.height}`,
          width: `calc(${width} * var(--zoom, 1))`,
        }}
      >
        <canvas
          ref={canvas}
          tabIndex={control ? 0 : -1}
          aria-label="Live browser page"
          aria-busy={!hasFrame}
          data-filling={fills || undefined}
          className={cn(
            "block object-contain outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset",
            control ? "touch-none data-[page-pointer]:cursor-pointer" : "touch-auto",
            fills ? "h-[var(--page-height,100%)] w-[var(--page-width,100%)]" : "size-full",
            // A new page fades in, and the last one makes way for it at once.
            hasFrame ? "motion-safe:transition-opacity motion-safe:duration-150" : "opacity-0"
          )}
          onPointerDown={(event) => {
            if (!control) return
            event.currentTarget.setPointerCapture(event.pointerId)
            if (event.pointerType !== "touch") {
              mouseHeld.current = true
              textInput.current?.focus({ preventScroll: true })
              return
            }
            // Keeps the focused input, and so the keyboard, as it is. It also
            // stops the browser from repeating the tap as mouse events.
            event.preventDefault()
            clicks.current = 1
            touch.down(event.pointerId, point(event))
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
            if (event.pointerType === "touch") touch.move(event.pointerId, point(event))
            else mouse("move", point(event))
          }}
          onPointerUp={(event) => {
            if (!control || !event.currentTarget.hasPointerCapture(event.pointerId)) return
            if (event.pointerType === "touch") return touch.up(event.pointerId, point(event))
            mouseHeld.current = false
            mouse("up", point(event), event.button)
          }}
          onLostPointerCapture={(event) => {
            // A normal release loses its capture too. Only an interrupted press
            // is still held here, and a reset would also drop held modifier keys.
            if (mouseHeld.current || touch.isDown(event.pointerId)) reset()
          }}
          onPointerCancel={reset}
          onContextMenu={(event) => {
            if (control) event.preventDefault()
          }}
        />
        {hasFrame && !session.controlling ? <AgentCursor tab={tab} /> : null}
        {interactive ? (
          <>
            <BrowserPrompt {...session} control={control} />
            <BrowserKeyboard
              session={session}
              control={control}
              onLeave={() => canvas.current?.focus()}
            />
          </>
        ) : null}
      </div>
    </div>
  )
}

function StreamStatus({
  session: { streamError, hasFrame, setReconnect },
  interactive,
}: {
  session: BrowserSession
  interactive: boolean
}) {
  if (!streamError) return null
  return (
    <div
      role="status"
      className={cn(
        "absolute inset-x-0 z-10 flex justify-center px-2",
        hasFrame ? "bottom-3" : "inset-y-0 items-center"
      )}
    >
      <div className="flex items-center gap-2 rounded-md bg-background/90 px-2 py-1 text-xs text-muted-foreground shadow-xs">
        {streamError.retrying ? <Spinner className="size-3 shrink-0" /> : null}
        <span>{streamError.message}</span>
        {interactive ? (
          <Button size="xs" variant="ghost" onClick={() => setReconnect((value) => value + 1)}>
            Retry
          </Button>
        ) : null}
      </div>
    </div>
  )
}

// Moving a page-sized layer lets the compositor glide the cursor without
// layout. Clipping it keeps a cursor at the edge from adding scrollbars.
function AgentCursor({ tab: { cursor, width, height } }: { tab: BrowserTab }) {
  if (!cursor) return null
  const { x, y, click } = cursor
  return (
    <span aria-hidden className="pointer-events-none absolute inset-0 overflow-clip">
      <span
        className="absolute inset-0 motion-safe:transition-transform motion-safe:duration-200"
        style={{ transform: `translate(${(100 * x) / width}%, ${(100 * y) / height}%)` }}
      >
        {click ? (
          <span
            key={`${x}:${y}`}
            className="absolute -top-3 -left-3 size-6 rounded-full border-2 border-primary opacity-0 motion-safe:animate-in motion-safe:duration-500 motion-safe:fade-in-90 motion-safe:zoom-in-50 motion-reduce:hidden"
          />
        ) : null}
        <MousePointer2 className="absolute -top-0.75 -left-0.75 size-5 fill-primary stroke-white stroke-[1.5] drop-shadow-sm" />
      </span>
    </span>
  )
}
