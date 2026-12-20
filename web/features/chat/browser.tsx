"use client"

import { useLayoutEffect, useRef, useState } from "react"
import { FocusScope } from "@radix-ui/react-focus-scope"
import { Globe, Maximize2, Minimize2, MousePointer2 } from "lucide-react"
import { cn } from "@/lib/utils"
import { Button, buttonVariants } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Spinner } from "@/components/ui/spinner"
import { BrowserNavigation } from "./browser-navigation"
import { BrowserControls } from "./browser-controls"
import { type BrowserProps, useBrowser, pageCoordinates } from "./use-browser"

// The hidden input keeps one zero-width character so Backspace still produces an input event.
const inputSentinel = "\u200b"
const mouseButtons = ["left", "middle", "right"] as const

export function Browser(props: BrowserProps) {
  const [fullscreen, setFullscreen] = useState(false)
  const toggle = useRef<HTMLButtonElement>(null)
  const wasFullscreen = useRef(false)
  const { query } = props
  const browser = useBrowser(props, fullscreen)
  const {
    textInput,
    connected,
    hasFrame,
    streamError,
    setReconnect,
    control,
    busy,
    canvas,
    tab,
    send,
    action,
  } = browser
  if (fullscreen && (!props.visible || !tab)) setFullscreen(false)
  useLayoutEffect(() => {
    if (fullscreen !== wasFullscreen.current) toggle.current?.focus({ preventScroll: true })
    wasFullscreen.current = fullscreen
  }, [fullscreen])
  const input = useRef<HTMLInputElement>(null)
  const composingRef = useRef(false)
  const clicksRef = useRef(1)
  const touchRef = useRef<{ x: number; y: number; moved: boolean }>(null)
  const forwardedKeys = useRef(new Set<string>())
  const resetPointer = () => {
    touchRef.current = null
    if (control) send({ type: "resetInput" })
  }
  return (
    <FocusScope
      asChild
      trapped={fullscreen}
      loop={fullscreen}
      onMountAutoFocus={(event) => event.preventDefault()}
      onUnmountAutoFocus={(event) => event.preventDefault()}
    >
      <section
        role={fullscreen ? "dialog" : undefined}
        aria-modal={fullscreen || undefined}
        aria-label="Browser"
        className={cn(
          "flex min-h-0 flex-col outline-none",
          fullscreen ? "fixed inset-0 z-50 bg-sidebar px-2 pb-2" : "h-full overflow-y-auto p-3"
        )}
        onKeyDown={(event) => {
          if (fullscreen && event.key === "Escape" && !event.defaultPrevented) {
            event.stopPropagation()
            setFullscreen(false)
          }
        }}
      >
        {fullscreen && (
          <header className="flex h-10 shrink-0 items-center gap-2">
            <BrowserNavigation {...browser} />
            <Button
              ref={toggle}
              aria-label="Exit fullscreen"
              title="Exit fullscreen"
              variant="ghost"
              size="icon"
              className="ml-auto"
              onClick={() => setFullscreen(false)}
            >
              <Minimize2 />
            </Button>
          </header>
        )}
        {query.isError && !hasFrame ? (
          <Alert variant="destructive" className="m-3 w-auto">
            <AlertDescription>Cannot reach the browser. Retrying automatically…</AlertDescription>
            <Button variant="outline" size="sm" onClick={() => void query.refetch()}>
              Retry
            </Button>
          </Alert>
        ) : null}
        {tab?.error ? (
          <Alert variant="destructive">
            <AlertDescription>{tab.error}</AlertDescription>
          </Alert>
        ) : null}
        {tab?.dialog && control ? (
          <div className="space-y-2 border-b p-3">
            <p className="text-sm">{tab.dialog.message}</p>
            {tab.dialog.type === "prompt" ? (
              <Input
                key={tab.dialog.message}
                ref={input}
                aria-label="Dialog answer"
                defaultValue={tab.dialog.defaultValue}
                disabled={busy}
              />
            ) : null}
            <Button
              size="sm"
              disabled={busy}
              onClick={() =>
                void action({ operation: "dialog", accept: true, promptText: input.current?.value })
              }
            >
              Accept
            </Button>
            <Button
              size="sm"
              variant="outline"
              disabled={busy}
              onClick={() => void action({ operation: "dialog", accept: false })}
            >
              Dismiss
            </Button>
          </div>
        ) : null}
        <div
          className={cn(
            "relative flex items-center justify-center",
            (fullscreen || !tab) && "[container-type:size] min-h-0 flex-1"
          )}
        >
          {!tab && query.isPending ? <Spinner className="m-auto" /> : null}
          {!tab && query.isSuccess ? (
            <div className="max-w-72 space-y-2 px-4 text-center text-sm">
              <Globe className="mx-auto mb-4 size-8 text-muted-foreground" />
              <p className="font-medium">No open tabs</p>
              <p className="text-muted-foreground">
                When the agent browses, you can watch here and take over at any time.
              </p>
            </div>
          ) : null}
          {tab ? (
            <div className={cn("relative inline-flex max-w-full", !fullscreen && "w-full")}>
              {(!hasFrame && !tab.dialog) || streamError ? (
                <div
                  className={cn(
                    "absolute inset-x-0 z-10 flex justify-center px-2",
                    hasFrame ? "bottom-10" : "inset-y-0 items-center"
                  )}
                  role="status"
                >
                  <div className="flex items-center gap-2 rounded-md border bg-background px-2 py-1 text-xs text-muted-foreground">
                    <Spinner className="size-3 shrink-0" />
                    <span>
                      {streamError ?? (connected ? "Waiting for the page…" : "Connecting…")}
                    </span>
                    {streamError ? (
                      <Button
                        size="xs"
                        variant="ghost"
                        onClick={() => setReconnect((value) => value + 1)}
                      >
                        Retry
                      </Button>
                    ) : null}
                  </div>
                </div>
              ) : null}
              <canvas
                ref={canvas}
                tabIndex={control ? 0 : -1}
                aria-label="Live browser page"
                aria-busy={!hasFrame}
                style={{
                  aspectRatio: `${tab.width} / ${tab.height}`,
                  width: fullscreen
                    ? `min(100cqw, calc(100cqh * ${tab.width / tab.height}))`
                    : "100%",
                }}
                className={cn(
                  "h-auto max-w-full touch-none rounded-lg bg-white outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background",
                  !control && "touch-auto",
                  !hasFrame && "invisible",
                  control && "data-[page-pointer]:cursor-pointer"
                )}
                onPointerDown={(event) => {
                  if (!control) return
                  textInput.current?.focus({ preventScroll: true })
                  event.currentTarget.setPointerCapture(event.pointerId)
                  if (event.pointerType === "touch") {
                    event.preventDefault()
                    clicksRef.current = 1
                    touchRef.current = { x: event.clientX, y: event.clientY, moved: false }
                  }
                }}
                onMouseDown={(event) => {
                  if (!control) return
                  // Prevent the canvas's default mouse focus from stealing the
                  // textarea. Mouse events carry the browser's click count.
                  event.preventDefault()
                  clicksRef.current = Math.max(1, Math.min(3, event.detail))
                  send({
                    type: "mouse",
                    action: "down",
                    ...pageCoordinates(event, event.currentTarget, tab),
                    button: mouseButtons[event.button] ?? "left",
                    clickCount: clicksRef.current,
                  })
                }}
                onPointerMove={(event) => {
                  if (!control) return
                  if (event.pointerType === "touch" && touchRef.current) {
                    const previous = touchRef.current
                    const deltaX = previous.x - event.clientX
                    const deltaY = previous.y - event.clientY
                    if (Math.abs(deltaX) + Math.abs(deltaY) > 3 || previous.moved) {
                      const rect = event.currentTarget.getBoundingClientRect()
                      send({
                        type: "wheel",
                        ...pageCoordinates(event, event.currentTarget, tab),
                        deltaX: (deltaX * tab.width) / rect.width,
                        deltaY: (deltaY * tab.height) / rect.height,
                      })
                      touchRef.current = { x: event.clientX, y: event.clientY, moved: true }
                    }
                    return
                  }
                  send({
                    type: "mouse",
                    action: "move",
                    ...pageCoordinates(event, event.currentTarget, tab),
                  })
                }}
                onPointerUp={(event) => {
                  if (!control) return
                  if (!event.currentTarget.hasPointerCapture(event.pointerId)) return
                  if (event.pointerType === "touch") {
                    const gesture = touchRef.current
                    touchRef.current = null
                    if (!gesture || gesture.moved) return
                    send({
                      type: "mouse",
                      action: "down",
                      button: "left",
                      ...pageCoordinates(event, event.currentTarget, tab),
                    })
                  }
                  send({
                    type: "mouse",
                    action: "up",
                    ...pageCoordinates(event, event.currentTarget, tab),
                    button: mouseButtons[event.button] ?? "left",
                    clickCount: clicksRef.current,
                  })
                }}
                onLostPointerCapture={resetPointer}
                onPointerCancel={resetPointer}
                onContextMenu={(event) => event.preventDefault()}
              />
              {tab.cursor && hasFrame ? (
                <MousePointer2
                  aria-hidden
                  className={cn(
                    "pointer-events-none absolute size-5 origin-[3px_3px] -translate-0.75 fill-white text-blue-600 drop-shadow-sm",
                    tab.owner === "agent" &&
                      "motion-safe:transition-[left,top] motion-safe:duration-100"
                  )}
                  style={{
                    left: `${(100 * tab.cursor.x) / tab.width}%`,
                    top: `${(100 * tab.cursor.y) / tab.height}%`,
                    scale: `${tab.cursor.x > tab.width * 0.9 ? -1 : 1} ${tab.cursor.y > tab.height * 0.9 ? -1 : 1}`,
                  }}
                />
              ) : null}
              {!fullscreen && (
                <button
                  ref={toggle}
                  type="button"
                  aria-label="Open browser fullscreen"
                  aria-haspopup="dialog"
                  className="group absolute inset-0 flex cursor-pointer items-center justify-center rounded-lg outline-none focus-visible:ring-2 focus-visible:ring-ring"
                  onClick={() => setFullscreen(true)}
                >
                  <span
                    className={cn(
                      buttonVariants(),
                      "bg-foreground text-background shadow-md transition-opacity group-hover:opacity-100 group-focus-visible:opacity-100 pointer-fine:opacity-0"
                    )}
                  >
                    <Maximize2 /> Open
                  </span>
                </button>
              )}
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
                spellCheck={false}
                onKeyDown={(event) => {
                  if (!control || composingRef.current || event.nativeEvent.isComposing) return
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
                  if (event.key.length === 1 && !event.ctrlKey && !event.metaKey && !event.altKey)
                    return
                  event.preventDefault()
                  forwardedKeys.current.add(event.key)
                  send({ type: "key", action: "down", key: event.key })
                }}
                onKeyUp={(event) => {
                  if (control && !composingRef.current && forwardedKeys.current.delete(event.key))
                    send({ type: "key", action: "up", key: event.key })
                }}
                onInput={(event) => {
                  if (!control || composingRef.current) return
                  const native = event.nativeEvent
                  if (native instanceof InputEvent && native.isComposing) return
                  if (
                    native instanceof InputEvent &&
                    ["deleteContentBackward", "deleteContentForward"].includes(native.inputType)
                  ) {
                    const key =
                      native.inputType === "deleteContentBackward" ? "Backspace" : "Delete"
                    send({ type: "key", action: "down", key })
                    send({ type: "key", action: "up", key })
                  } else {
                    const text = event.currentTarget.value.replace(inputSentinel, "")
                    if (text) send({ type: "text", text })
                  }
                  event.currentTarget.value = inputSentinel
                }}
                onCompositionStart={() => {
                  composingRef.current = true
                }}
                onCompositionEnd={(event) => {
                  composingRef.current = false
                  if (control && event.data) send({ type: "text", text: event.data })
                  event.currentTarget.value = inputSentinel
                }}
                onPaste={(event) => {
                  if (control) {
                    event.preventDefault()
                    send({
                      type: "text",
                      text: event.clipboardData.getData("text/plain"),
                    })
                  }
                }}
                onCopy={(event) => {
                  if (!control) return
                  event.preventDefault()
                  send({ type: "copy" })
                }}
              />
            </div>
          ) : null}
        </div>
        <BrowserControls {...browser} />
      </section>
    </FocusScope>
  )
}
