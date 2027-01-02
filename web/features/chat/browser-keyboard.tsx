import { useRef } from "react"
import type { BrowserSession } from "./browser-session"

// The hidden input keeps one zero-width character so Backspace still produces an input event.
const sentinel = "\u200b"

type Key = { key: string; code?: string; keyCode?: number; text?: string }

const deleteKeys: Record<string, Key> = {
  deleteContentBackward: { key: "Backspace", keyCode: 8 },
  deleteContentForward: { key: "Delete", keyCode: 46 },
}

/** The key as the page should receive it. Chromium there follows Linux shortcuts. */
function pageKey({ key, code, keyCode, ctrlKey, metaKey, altKey }: React.KeyboardEvent): Key {
  const mac = /mac/i.test(navigator.platform)
  if (mac && key === "Meta") return { key: "Control", code: "ControlLeft", keyCode: 17 }
  if (key === "Enter") return { key, code, keyCode, text: "\r" }
  const types = key.length === 1 && !ctrlKey && !metaKey && !altKey
  return { key, code, keyCode, text: types ? key : undefined }
}

/** An invisible field that takes the keyboard for the page while a person controls it. */
export function BrowserKeyboard({
  session,
  control,
  onLeave,
}: {
  session: BrowserSession
  control: boolean
  onLeave: () => void
}) {
  const { tab, textInput, addressInput, send, action } = session
  const composing = useRef(false)
  const held = useRef(new Map<string, Key>())

  /** Runs the shortcuts people expect from a browser, which the page itself never sees. */
  function shortcut(event: React.KeyboardEvent) {
    const { key, ctrlKey, metaKey, altKey, shiftKey } = event
    const command = (ctrlKey || metaKey) && !altKey && !shiftKey
    const alt = altKey && !ctrlKey && !metaKey
    if (key === "F5" || (command && key === "r")) void action({ operation: "reload" })
    else if (command && key === "l") addressInput.current?.focus()
    else if (alt && key === "ArrowLeft" && tab?.canGoBack)
      void action({ operation: "history", delta: -1 })
    else if (alt && key === "ArrowRight" && tab?.canGoForward)
      void action({ operation: "history", delta: 1 })
    else return false
    return true
  }

  function release(released?: string) {
    for (const [code, key] of held.current) {
      if (released && code !== released) continue
      held.current.delete(code)
      if (control) send({ type: "key", action: "up", ...key })
    }
  }

  return (
    <textarea
      ref={textInput}
      aria-label="Browser keyboard input"
      title="Press Shift+Escape to leave the browser page."
      defaultValue={sentinel}
      className="absolute top-0 left-0 size-px text-base opacity-0"
      disabled={!control}
      autoCapitalize="off"
      autoCorrect="off"
      autoComplete="off"
      spellCheck={false}
      onFocus={(event) => {
        event.currentTarget.value = sentinel
        event.currentTarget.setSelectionRange(1, 1)
      }}
      onKeyDown={(event) => {
        if (!control || composing.current || event.nativeEvent.isComposing) return
        if (event.key === "Escape" && event.shiftKey) {
          event.preventDefault()
          event.currentTarget.blur()
          onLeave()
          return
        }
        const command = event.ctrlKey || event.metaKey
        // These continue as clipboard events below.
        if (command && ["c", "v"].includes(event.key.toLowerCase())) return
        if (event.shiftKey && event.key === "Insert") return
        // The keyboard is still composing this character. It arrives as text.
        if (event.keyCode === 229 || event.key === "Dead") return
        if (event.getModifierState("AltGraph") && event.key.length === 1) return
        event.preventDefault()
        if (shortcut(event)) return
        // Chromium there cuts to its own clipboard. Bring a copy back first.
        if (command && event.key.toLowerCase() === "x") send({ type: "copy" })
        const key = pageKey(event)
        held.current.set(event.code, key)
        send({ type: "key", action: "down", ...key })
      }}
      // macOS never reports the release of keys pressed together with Command.
      onKeyUp={(event) => release(event.key === "Meta" ? undefined : event.code)}
      onBlur={() => release()}
      onInput={(event) => {
        if (!control || composing.current) return
        const native = event.nativeEvent
        if (native instanceof InputEvent && native.isComposing) return
        const text = event.currentTarget.value.replace(sentinel, "")
        event.currentTarget.value = sentinel
        const erase = native instanceof InputEvent && deleteKeys[native.inputType]
        if (erase) {
          send({ type: "key", action: "down", ...erase })
          send({ type: "key", action: "up", ...erase })
          return
        }
        if (text) send({ type: "text", text })
      }}
      onCompositionStart={() => {
        composing.current = true
      }}
      onCompositionEnd={(event) => {
        composing.current = false
        if (control && event.data) send({ type: "text", text: event.data })
        event.currentTarget.value = sentinel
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
  )
}
