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
import { watchAgentsQueryOptions } from "@/components/agent-readiness"
import { BrowserSurface } from "./browser-surface"
import { viewport } from "./browser-viewport"
import type { BrowserEntry } from "@/features/transcript/timeline"
import { useBrowser } from "./use-browser"
import { useBrowserLayout } from "./use-browser-layout"
import { useFitPage } from "./use-fit-page"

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
  const layout = useBrowserLayout(coding)
  const { compact, view, panel, expanded, panelSlot, closePanel } = layout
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

  // What the agent says it is doing holds until it moves on to another page.
  const progress = activity?.progress
  const page = browser.tab?.url.match(/^https?:[^?#]+/)?.[0]
  const [claim, setClaim] = useState({ progress, page, outdated: false })
  if (claim.progress !== progress) setClaim({ progress, page, outdated: false })
  else if (page && page !== claim.page)
    setClaim({ progress, page, outdated: claim.outdated || claim.page !== undefined })

  const [offered, setOffered] = useState<string>()
  if (offered && !browser.tabs.some((tab) => tab.id === offered && tab.needsHelp))
    setOffered(undefined)

  const viewerSize = () =>
    panelSlot ? viewport(panelSlot.clientWidth, panelSlot.clientHeight) : undefined

  async function takeControl() {
    if (browser.tab?.needsHelp) setOffered(browser.tab.id)
    const fitted = !browser.tab?.needsHelp && !browser.tab?.dialog
    const result = await browser.takeControl(fitted ? viewerSize() : undefined)
    if (panel.docked && (compact || expanded) && result?.tabs.some((tab) => tab.login)) closePanel()
  }

  // Only the active window should claim a private request in a shared chat.
  const helpTab =
    activity &&
    browser.tab?.needsHelp &&
    browser.tab.id !== offered &&
    !browser.controlling &&
    !browser.isPrivate &&
    browser.ready
      ? browser.tab.id
      : undefined
  // Another window has the person's attention, so this one asks before it takes the page.
  const [unfocused, setUnfocused] = useState(false)
  const showLogin = useEffectEvent(takeControl)
  useEffect(() => {
    if (!helpTab) return
    const focus = () => void showLogin()
    const frame = requestAnimationFrame(() => {
      if (document.hasFocus()) return focus()
      setUnfocused(true)
      window.addEventListener("focus", focus, { once: true })
    })
    return () => {
      cancelAnimationFrame(frame)
      setUnfocused(false)
      window.removeEventListener("focus", focus)
    }
  }, [helpTab])

  // The prompt holds its place while the site checks an answer, until the next step replaces it.
  const { tab, switching } = browser
  const answering = browser.busy || switching === "take"
  const signingIn =
    browser.controlling && Boolean(tab?.needsHelp) && (Boolean(tab?.login) || answering)
  const [prompted, setPrompted] = useState(tab?.login)
  const login = signingIn ? (tab?.login ?? prompted) : undefined
  if (login !== prompted) setPrompted(login)

  const filling = useFitPage(browser, panelSlot, compact)

  return {
    ...browser,
    ...layout,
    takeControl,
    openPage: (url?: string) => browser.openPage(viewerSize(), url),
    signingIn,
    login,
    // Nobody has answered the agent's request, and this window will not do so by itself.
    unclaimed: Boolean(tab?.needsHelp) && !browser.controlling && (!helpTab || unfocused),
    filling,
    activity: activity && claim.outdated ? { ...activity, progress: undefined } : activity,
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
