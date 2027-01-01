"use client"

import { useQuery } from "@tanstack/react-query"
import {
  createContext,
  useContext,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useState,
  type ReactNode,
} from "react"
import { createPortal } from "react-dom"
import { z } from "zod"
import { watchAgentsQueryOptions } from "@/components/agent-readiness"
import { useMediaQuery } from "@/hooks/use-media-query"
import { BrowserSurface } from "./browser-surface"
import type { BrowserEntry } from "@/features/transcript/timeline"
import { useBrowser, type BrowserView } from "./use-browser"

const zPanel = z.object({ tab: z.string(), docked: z.boolean(), width: z.number() })
type Panel = z.infer<typeof zPanel>

const compactQuery = "(width < 64rem)"

// Chromium never makes a window narrower than this. A narrower page would sit
// beside an empty band, and the stream would squeeze both into its frame.
const minPageWidth = 500
// The page sizes the worker accepts.
const clamp = (size: number, max: number) => Math.round(Math.min(max, Math.max(240, size)))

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

/**
 * useBrowserState owns the chat's one live browser view. The page is drawn into
 * a detached element that moves between the card and the panel, so changing
 * layout never opens a second connection or reloads the picture.
 */
function useBrowserState({
  agentName,
  workspaceId,
  sessionId,
  coding,
  activity,
  startSession,
}: Omit<BrowserProviderProps, "children">) {
  const { data: agent } = useQuery({
    ...watchAgentsQueryOptions(workspaceId),
    select: (agents) => agents.find((agent) => agent.name === agentName),
  })
  const compact = useMediaQuery(compactQuery)
  const panelKey = `agentz.workspace.panel.${coding ? "coding" : "general"}`
  const [panel, setPanelState] = useState(() => readPanel(panelKey, coding ? "changes" : "files"))
  const [expanded, setExpanded] = useState(false)
  const [folded, setFolded] = useState(false)
  const [approvalSlot, setApprovalSlot] = useState<HTMLDivElement | null>(null)
  const [cardSlot, setCardSlot] = useState<HTMLDivElement | null>(null)
  const [panelSlot, setPanelSlot] = useState<HTMLDivElement | null>(null)
  const open = panel.docked && panel.tab === "browser"
  const fullscreen = open && (compact || expanded)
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
  if (open) view = fullscreen ? "fullscreen" : "panel"
  const browser = useBrowser({
    agentName,
    workspaceId,
    sessionId,
    enabled: agent?.status === "IDLE" && agent.browser.enabled,
    view,
    working: Boolean(activity),
    agentTabId: activity?.tabId,
    startSession,
  })

  const setPanel = (next: Partial<Panel>) => {
    const value = { ...panel, ...next }
    setPanelState(value)
    try {
      localStorage.setItem(panelKey, JSON.stringify(value))
    } catch {
      // Storage can be unavailable. The layout still applies to this chat.
    }
  }

  // A phone-sized page is readable and tappable. The worker restores the
  // automation size on return, and the keyboard never changes the width.
  const fitPage = useEffectEvent((width: number, height: number) => {
    if (browser.tab?.width !== width || browser.tab.height !== height)
      void browser.action({ operation: "takeControl", viewerWidth: width, viewerHeight: height })
  })
  const fits = compact && browser.controlling && browser.canOperate && !browser.tab?.dialog
  useEffect(() => {
    if (!fits || !panelSlot) return
    let width = 0
    const observer = new ResizeObserver(() => {
      if (!panelSlot.clientWidth || panelSlot.clientWidth === width) return
      width = panelSlot.clientWidth
      const scale = Math.max(1, minPageWidth / width)
      fitPage(clamp(width * scale, 1280), clamp(panelSlot.clientHeight * scale, 1000))
    })
    observer.observe(panelSlot)
    return () => observer.disconnect()
  }, [fits, panelSlot])

  return {
    ...browser,
    agentName,
    activity,
    compact,
    view,
    panel,
    setPanel,
    open,
    openPanel: () => setPanel({ tab: "browser", docked: true }),
    closePanel: () => {
      setExpanded(false)
      setPanel({ docked: false })
    },
    expanded,
    setExpanded,
    fullscreen,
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

export type BrowserSession = ReturnType<typeof useBrowserState>

const BrowserContext = createContext<BrowserSession | null>(null)

export function useBrowserSession() {
  const session = useContext(BrowserContext)
  if (!session) throw new Error("Browser views must be inside BrowserProvider")
  return session
}

export type BrowserActivity = Pick<BrowserEntry, "step" | "progress" | "tabId">

type BrowserProviderProps = {
  agentName: string
  workspaceId: string
  sessionId?: string
  coding: boolean
  // The agent's current browsing step, while it works.
  activity?: BrowserActivity
  startSession: () => Promise<string>
  children: ReactNode
}

export function BrowserProvider({ children, ...props }: BrowserProviderProps) {
  const session = useBrowserState(props)
  const { cardSlot, panelSlot, controlling, view } = session
  const slot = panelSlot ?? cardSlot
  const [host] = useState(() => {
    if (typeof document === "undefined") return null
    const element = document.createElement("div")
    element.className = "size-full"
    return element
  })
  useLayoutEffect(() => {
    if (!slot || !host) return
    slot.append(host)
    return () => host.remove()
  }, [slot, host])
  return (
    <BrowserContext value={session}>
      {children}
      {host && (view !== "hidden" || controlling)
        ? createPortal(<BrowserSurface session={session} />, host)
        : null}
    </BrowserContext>
  )
}
