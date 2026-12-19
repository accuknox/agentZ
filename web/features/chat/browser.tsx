"use client"

import { MousePointer2 } from "lucide-react"
import { cn } from "@/lib/utils"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Alert, AlertDescription } from "@/components/ui/alert"
import { Spinner } from "@/components/ui/spinner"
import { BrowserWindow } from "./browser-window"
import { BrowserNavigation } from "./browser-navigation"
import { BrowserDevices } from "./browser-devices"
import { BrowserControls } from "./browser-controls"
import { type BrowserProps, useBrowser, pageCoordinates } from "./use-browser"

// The hidden input keeps one zero-width character so Backspace still produces an input event.
const inputSentinel = "\u200b"
const mouseButtons = ["left", "middle", "right"] as const

export function Browser(props: BrowserProps) {
  const {
    query,
    floating,
    onDock,
    onClosePreview,
    viewport,
    textInput,
    composingRef,
    clicksRef,
    touchRef,
    connected,
    hasFrame,
    streamError,
    setReconnect,
    picking,
    pickingGestureRef,
    forwardedKeys,
    control,
    busy,
    canvas,
    addressInput,
    input,
    tab,
    send,
    action,
    inspectElement,
    clipboard,
    navigation,
    devices,
    controls,
  } = useBrowser(props)
  const resetPointer = () => {
    touchRef.current = null
    pickingGestureRef.current = false
    if (control) send({ type: "resetInput" })
  }
  return (
    <BrowserWindow
      floating={floating}
      title={tab?.title || "Browser"}
      width={tab?.width ?? 1280}
      height={tab?.height ?? 800}
      onDock={onDock}
      onClose={onClosePreview}
      onKeyDownCapture={(event) => {
        if (!(event.ctrlKey || event.metaKey)) return
        if (event.key.toLowerCase() === "l" && !floating) {
          event.preventDefault()
          event.stopPropagation()
          send({ type: "resetInput" })
          forwardedKeys.current.clear()
          addressInput.current?.focus()
          addressInput.current?.select()
        }
      }}
    >
      <BrowserNavigation {...navigation} />
      <BrowserDevices {...devices} />
      {query.isError ? (
        <Alert variant="destructive" className="m-3 w-auto">
          <AlertDescription>
            Browser unavailable. Check agent readiness and try again.
          </AlertDescription>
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
      {tab?.dialog ? (
        <div className="space-y-2 border-b p-3">
          <p className="text-sm">{tab.dialog.message}</p>
          {tab.dialog.type === "prompt" ? (
            <Input
              key={tab.dialog.message}
              ref={input}
              aria-label="Dialog answer"
              defaultValue={tab.dialog.defaultValue}
              disabled={!control || busy}
            />
          ) : null}
          <Button
            size="sm"
            disabled={!control || busy}
            onClick={() =>
              void action({ operation: "dialog", accept: true, promptText: input.current?.value })
            }
          >
            Accept
          </Button>
          <Button
            size="sm"
            variant="outline"
            disabled={!control || busy}
            onClick={() => void action({ operation: "dialog", accept: false })}
          >
            Dismiss
          </Button>
        </div>
      ) : null}
      <div
        ref={viewport}
        className={
          floating
            ? "[container-type:size] relative flex min-h-0 flex-1 items-center justify-center overflow-hidden bg-muted/20"
            : "[container-type:size] relative flex min-h-0 flex-1 items-start justify-center overflow-hidden bg-muted/20 p-2"
        }
      >
        {!tab && query.isPending ? <Spinner className="m-auto" /> : null}
        {tab ? (
          <div className={cn("relative inline-flex max-w-full", !floating && "self-start")}>
            {!hasFrame || !connected || streamError ? (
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
              tabIndex={0}
              aria-label="Live browser page"
              aria-busy={!hasFrame}
              style={{
                aspectRatio: `${tab.width} / ${tab.height}`,
                width: floating
                  ? `min(100cqw, calc(100cqh * ${tab.width / tab.height}))`
                  : `min(100cqw, calc(100cqh * ${tab.width / tab.height}), ${tab.width}px)`,
              }}
              className={cn(
                "peer h-auto max-w-full touch-none bg-white outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background",
                !floating && "self-start rounded-sm ring-1 ring-border",
                !hasFrame && "invisible",
                control && (picking ? "cursor-crosshair" : "data-[page-pointer]:cursor-pointer")
              )}
              onPointerDown={(event) => {
                if (!control) return
                if (picking) {
                  event.preventDefault()
                  pickingGestureRef.current = true
                  event.currentTarget.setPointerCapture(event.pointerId)
                  return
                }
                textInput.current?.focus({ preventScroll: true })
                event.currentTarget.setPointerCapture(event.pointerId)
                if (event.pointerType === "touch") {
                  event.preventDefault()
                  clicksRef.current = 1
                  touchRef.current = { x: event.clientX, y: event.clientY, moved: false }
                }
              }}
              onMouseDown={(event) => {
                if (!control || pickingGestureRef.current) return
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
                if (!control || pickingGestureRef.current) return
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
                if (pickingGestureRef.current) {
                  pickingGestureRef.current = false
                  const point = pageCoordinates(event, event.currentTarget, tab)
                  void inspectElement(point.x, point.y)
                  return
                }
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
                  control && tab.owner === "human" && "peer-hover:hidden",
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
                  ["c", "v", "x"].includes(event.key.toLowerCase())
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
                void clipboard(false)
              }}
              onCut={(event) => {
                if (!control) return
                event.preventDefault()
                void clipboard(true)
              }}
              onBlur={() => {
                forwardedKeys.current.clear()
                if (control) send({ type: "resetInput" })
              }}
            />
          </div>
        ) : null}
      </div>
      <BrowserControls {...controls} />
    </BrowserWindow>
  )
}
