import type { BrowserInput } from "../config/lib/gateway/client/types.gen"
import { answerWithin } from "./chromium"
import { moveCursor, trackInput } from "./driver"
import type { Tab } from "./tabs"

const modifierBits: Record<string, number> = {
  Alt: 1,
  Control: 2,
  Meta: 4,
  Shift: 8,
}

export function dispatchInput(tab: Tab, input: BrowserInput) {
  const down = input.action === "down"
  if (down || input.type === "text") tab.privateWork = true
  tab.touched = true
  const modifiers = Object.entries(modifierBits).reduce(
    (bits, [key, bit]) => (tab.keys.has(key) ? bits | bit : bits),
    0
  )
  switch (input.type) {
    case "text":
      if (input.text) trackInput(tab, tab.cdp.send("Input.insertText", { text: input.text }))
      return
    case "key": {
      const { key = "", code, keyCode, text } = input
      if (down) tab.keys.set(key, input)
      else tab.keys.delete(key)
      const bit = modifierBits[key] ?? 0
      let type: "keyDown" | "rawKeyDown" | "keyUp" = "keyUp"
      if (down) type = text ? "keyDown" : "rawKeyDown"
      const event = {
        type,
        key,
        code,
        text: down ? text : undefined,
        windowsVirtualKeyCode: keyCode,
        modifiers: down ? modifiers | bit : modifiers & ~bit,
      }
      trackInput(tab, tab.cdp.send("Input.dispatchKeyEvent", event))
      return
    }
    case "mouse":
    case "wheel": {
      const { button = "left", x = 0, y = 0, deltaX = 0, deltaY = 0, clickCount = 1 } = input
      const up = input.action === "up"
      if (down) tab.buttons.add(button)
      if (up) tab.buttons.delete(button)
      let type: "mouseMoved" | "mouseWheel" | "mousePressed" | "mouseReleased" = "mouseMoved"
      if (input.type === "wheel") type = "mouseWheel"
      else if (down) type = "mousePressed"
      else if (up) type = "mouseReleased"
      moveCursor(tab, x, y, down)
      const event = {
        type,
        x,
        y,
        modifiers,
        button: down || up ? button : ("none" as const),
        buttons: (tab.buttons.has("left") ? 1 : 0) | (tab.buttons.has("right") ? 2 : 0),
        clickCount: down || up ? clickCount : 0,
        deltaX,
        deltaY,
      }
      trackInput(tab, tab.cdp.send("Input.dispatchMouseEvent", event))
      return
    }
  }
}

/** Releases every key and button a person still holds. */
export function resetInput(tab: Tab) {
  for (const input of tab.keys.values()) dispatchInput(tab, { ...input, action: "up" })
  const { x, y } = tab.cursor ?? { x: 0, y: 0 }
  for (const button of tab.buttons)
    dispatchInput(tab, { type: "mouse", action: "up", button, x, y })
  return answerWithin(tab.inputHandled)
}
