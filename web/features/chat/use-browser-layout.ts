import { useEffect, useState } from "react"
import { z } from "zod"
import { useMediaQuery } from "@/hooks/use-media-query"
import { glide } from "@/lib/glide"
import type { BrowserView } from "./use-browser"

const zPanel = z.object({ tab: z.string(), docked: z.boolean(), width: z.number() })
type Panel = z.infer<typeof zPanel>

const compactQuery = "(width < 64rem)"

function readPanel(key: string, tab: string): Panel {
  const initial = { tab, docked: false, width: 560 }
  if (typeof window === "undefined") return initial
  try {
    const saved = zPanel.parse(JSON.parse(localStorage.getItem(key) ?? "null"))
    // A narrow screen opens the panel over the chat, so it waits to be asked.
    return { ...saved, docked: saved.docked && !matchMedia(compactQuery).matches }
  } catch {
    return initial
  }
}

/** Where the live browser shows: in its card, in the panel beside the chat, or nowhere. */
export function useBrowserLayout(coding: boolean) {
  const compact = useMediaQuery(compactQuery)
  const panelKey = `agentz.workspace.panel.${coding ? "coding" : "general"}`
  const [panel, setPanelState] = useState(() => readPanel(panelKey, coding ? "changes" : "files"))
  const [expanded, setExpanded] = useState(false)
  const [folded, setFolded] = useState(false)
  const [approvalSlot, setApprovalSlot] = useState<HTMLDivElement | null>(null)
  const [cardSlot, setCardSlot] = useState<HTMLDivElement | null>(null)
  const [panelSlot, setPanelSlot] = useState<HTMLDivElement | null>(null)
  const open = panel.docked && panel.tab === "browser"

  // The page moves between layouts a moment after one closes. Wait that out
  // before treating it as hidden, so the live connection carries over.
  const [lingering, setLingering] = useState(false)
  const displayed = open || cardSlot !== null
  if (displayed && !lingering) setLingering(true)
  useEffect(() => {
    if (displayed) return
    const timer = setTimeout(() => setLingering(false), 300)
    return () => clearTimeout(timer)
  }, [displayed])
  let view: BrowserView = displayed || lingering ? "card" : "hidden"
  if (open) view = "panel"

  const setPanel = (next: Partial<Panel>) => {
    const value = { ...panel, ...next }
    setPanelState(value)
    try {
      localStorage.setItem(panelKey, JSON.stringify(value))
    } catch {
      // Storage can be unavailable. The layout still applies to this chat.
    }
  }

  return {
    compact,
    view,
    panel,
    setPanel,
    open,
    openPanel: () => glide(() => setPanel({ tab: "browser", docked: true })),
    closePanel: () =>
      glide(() => {
        setExpanded(false)
        setPanel({ docked: false })
      }),
    expanded,
    setExpanded,
    /** The panel covers the chat. */
    fullscreen: open && (compact || expanded),
    folded,
    setFolded,
    cardSlot,
    setCardSlot,
    approvalSlot,
    setApprovalSlot,
    panelSlot,
    setPanelSlot,
  }
}
