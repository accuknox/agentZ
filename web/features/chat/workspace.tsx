"use client"

import { createPortal } from "react-dom"
import { ChatHeaderContext } from "./chat-context"
import {
  DropdownMenu,
  DropdownMenuTrigger,
  DropdownMenuItem,
  DropdownMenuContent,
} from "@/components/ui/dropdown-menu"
import { FocusScope } from "@radix-ui/react-focus-scope"
import { useContext, useEffect, useEffectEvent, useRef, useState, type ReactNode } from "react"
import dynamic from "next/dynamic"
import {
  Globe,
  Files,
  PanelRight,
  Maximize2,
  Minimize2,
  PanelRightClose,
  type LucideIcon,
} from "lucide-react"
import { useQuery } from "@tanstack/react-query"
import {
  AgentStatusGlyph,
  agentReadiness,
  useWakeAgent,
  watchAgentsQueryOptions,
} from "@/components/agent-readiness"
import { useFileWorkspace } from "./file-workspace-store"
import { Button } from "@/components/ui/button"
import { glide } from "@/lib/glide"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { cn } from "@/lib/utils"
import { Browser } from "./browser"
import { useBrowserSession } from "./browser-session"
import { BrowserTabs } from "./browser-tabs"

const loadFiles = () => import("./files-workspace")
const FilesWorkspace = dynamic(() => loadFiles().then((module) => module.FilesWorkspace), {
  ssr: false,
})

type WorkspaceTool = {
  id: string
  label: string
  icon: LucideIcon
  count?: number
  render: (panel: {
    visible: boolean
    expanded: boolean
    onExpand: () => void
    onClose: () => void
  }) => ReactNode
}

export function Workspace({
  agentName,
  sessionId,
  workspaceId,
  onPreviewerOpenChange,
  tools = [],
  files = true,
  footer,
}: {
  agentName: string
  sessionId?: string
  workspaceId: string
  onPreviewerOpenChange: (open: boolean) => void
  tools?: WorkspaceTool[]
  files?: boolean
  footer?: ReactNode
}): React.JSX.Element | null {
  const { pendingPreview } = useFileWorkspace()
  const { data: agents = [] } = useQuery(watchAgentsQueryOptions(workspaceId))
  const agent = agents.find((agent) => agent.name === agentName)
  // Tools talk to the Agent: none opens while it is away, and open ones stay
  // mounted behind the status so unsaved edits survive a sleep.
  const readiness = agentReadiness(agent)
  const away = readiness.kind !== "idle" && readiness.kind !== "unknown"
  const browser = useBrowserSession()
  const { panel, setPanel, expanded, setExpanded, compact, fullscreen } = browser
  const { tab, width } = panel
  const { wake } = useWakeAgent(workspaceId, agentName)
  const [visited, setVisited] = useState(() => new Set<string>())
  const [editorOpen, setEditorOpen] = useState(false)
  const views: WorkspaceTool[] = []
  if (files)
    views.push({
      id: "files",
      label: "Files",
      icon: Files,
      render: () => (
        <FilesWorkspace
          agentName={agentName}
          sessionId={sessionId}
          workspaceId={workspaceId}
          editorOpen={editorOpen}
          onEditorOpenChange={setEditorOpen}
        />
      ),
    })
  if (agent?.browser.enabled)
    views.push({
      id: "browser",
      label: "Browser",
      icon: Globe,
      render: ({ visible }) => <Browser visible={visible} />,
    })
  views.push(...tools)
  const active = views.find((view) => view.id === tab)
  // A remembered panel waits for its tool, and stays closed where there is none.
  const docked = panel.docked && Boolean(active)
  const visibleTool = docked ? tab : undefined
  const header = useContext(ChatHeaderContext)
  const overlay = docked && (compact || expanded)
  // A small screen has no room beside the browser, so it covers the whole app.
  const covering = docked && fullscreen && compact
  const closeButton = useRef<HTMLButtonElement>(null)
  const expandButton = useRef<HTMLButtonElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const aside = useRef<HTMLElement>(null)
  useEffect(() => {
    if (!overlay) return
    // A menu that opened the panel is gone by the time focus returns.
    const active = document.activeElement
    const previous =
      active?.closest("[role=menu]") || active === document.body ? trigger.current : active
    const frame = requestAnimationFrame(() => {
      const button = compact ? closeButton.current : expandButton.current
      button?.focus({ preventScroll: true })
    })
    return () => {
      cancelAnimationFrame(frame)
      if (previous instanceof HTMLElement && previous.isConnected)
        previous.focus({ preventScroll: true })
    }
  }, [overlay, compact])

  // A phone keyboard covers the page instead of resizing it.
  useEffect(() => {
    const node = aside.current
    const viewport = window.visualViewport
    if (!fullscreen || !compact || !node || !viewport) return
    const resize = () => {
      if (viewport.scale > 1) return
      node.style.height = `${viewport.height}px`
      node.style.top = `${viewport.offsetTop}px`
    }
    resize()
    viewport.addEventListener("resize", resize)
    viewport.addEventListener("scroll", resize)
    return () => {
      viewport.removeEventListener("resize", resize)
      viewport.removeEventListener("scroll", resize)
      node.style.height = ""
      node.style.top = ""
    }
  }, [fullscreen, compact])

  useEffect(() => {
    onPreviewerOpenChange(docked && tab === "files" && editorOpen)
    return () => onPreviewerOpenChange(false)
  }, [docked, tab, editorOpen, onPreviewerOpenChange])

  const openFiles = useEffectEvent(() => {
    setExpanded(false)
    setPanel({ tab: "files", docked: true })
  })
  useEffect(() => {
    if (pendingPreview?.agent === agentName) openFiles()
  }, [pendingPreview, agentName])
  if (visibleTool && !visited.has(visibleTool) && !away) {
    setVisited(new Set(visited).add(visibleTool))
  }

  const show = (id: string) => {
    setPanel({ tab: id, docked: true })
    if (id === "browser" && readiness.kind === "asleep") wake()
  }
  const togglePanel = (id = (active ?? views[0])?.id) => {
    if (visibleTool === id) browser.closePanel()
    else if (docked && id) show(id)
    else if (id) glide(() => show(id))
  }

  const onKeyDown = useEffectEvent((event: KeyboardEvent) => {
    if (event.defaultPrevented) return
    if (event.key === "Escape" && overlay && !fullscreen && event.target === closeButton.current) {
      togglePanel()
      return
    }
    if (!(event.ctrlKey || event.metaKey) || !event.shiftKey || event.code !== "KeyB") return
    event.preventDefault()
    event.stopPropagation()
    togglePanel()
  })
  useEffect(() => {
    const listener = (event: KeyboardEvent) => onKeyDown(event)
    window.addEventListener("keydown", listener, true)
    return () => window.removeEventListener("keydown", listener, true)
  }, [])

  if (!views.length) return null
  const expandLabel = expanded ? "Restore panel size" : "Expand panel"

  return (
    <>
      <FocusScope
        asChild
        trapped={covering}
        loop={covering}
        onMountAutoFocus={(event) => event.preventDefault()}
        onUnmountAutoFocus={(event) => event.preventDefault()}
      >
        <aside
          ref={aside}
          role={covering ? "dialog" : undefined}
          aria-modal={covering || undefined}
          aria-label="Workspace panel"
          onKeyDown={(event) => {
            // Keys meant for a controlled page never arrive here unhandled.
            if (event.key !== "Escape" || event.defaultPrevented || !docked || !fullscreen) return
            event.stopPropagation()
            if (compact) browser.closePanel()
            else glide(() => setExpanded(false))
          }}
          data-overlay={overlay || undefined}
          className={cn(
            "min-h-0 min-w-0 shrink-0 flex-col bg-background",
            docked
              ? "absolute inset-0 z-30 flex lg:relative lg:inset-auto lg:z-auto lg:w-auto lg:max-w-[calc(100%-22rem)] lg:border-l"
              : "contents",
            docked && "[view-transition-name:workspace-panel]",
            docked &&
              expanded &&
              "lg:absolute lg:inset-y-0 lg:right-12 lg:left-0 lg:w-auto lg:max-w-none lg:border-l-0",
            docked && covering && "fixed inset-0 z-50"
          )}
          style={docked ? { flexBasis: width } : undefined}
        >
          {docked && !expanded ? (
            <WorkspaceResizeHandle
              label="Resize workspace panel"
              width={width}
              min={360}
              max={1000}
              onResize={(width) => setPanel({ width })}
            />
          ) : null}
          <header
            className={cn(
              "flex h-(--workspace-topbar-height) shrink-0 items-center gap-1 border-b px-2",
              !docked && "hidden"
            )}
          >
            {visibleTool === "browser" && !away && browser.tab && !browser.isPrivate ? (
              <BrowserTabs />
            ) : (
              <span className="px-1 text-sm font-semibold">{active?.label}</span>
            )}
            <span className="flex-1" />
            <Button
              ref={expandButton}
              className="hidden lg:inline-flex"
              aria-label={expandLabel}
              title={expandLabel}
              size="icon"
              variant="ghost"
              onClick={() => glide(() => setExpanded(!expanded))}
            >
              {expanded ? <Minimize2 /> : <Maximize2 />}
            </Button>
            <Button
              ref={closeButton}
              aria-label="Close panel"
              title="Close panel"
              size="icon"
              variant="ghost"
              className="lg:hidden"
              onClick={browser.closePanel}
            >
              <PanelRightClose />
            </Button>
          </header>
          {docked && away ? (
            <p
              role="status"
              className="flex flex-1 items-center justify-center gap-2 px-6 text-center text-sm text-muted-foreground"
            >
              <AgentStatusGlyph readiness={readiness} />
              {readiness.kind === "failed"
                ? `${agentName} couldn't wake up.`
                : `Opens when ${agentName} is awake.`}
            </p>
          ) : null}
          {views.map((view) =>
            visited.has(view.id) ? (
              <div
                key={view.id}
                className={cn(
                  "flex min-h-0 flex-1 flex-col",
                  (away || visibleTool !== view.id) && "hidden"
                )}
              >
                {view.render({
                  visible: visibleTool === view.id,
                  expanded,
                  onExpand: () => setExpanded(true),
                  onClose: () => {
                    if (visibleTool === view.id) setPanel({ docked: false })
                  },
                })}
              </div>
            ) : null
          )}
          {docked && !fullscreen ? footer : null}
        </aside>
      </FocusScope>
      {compact &&
        header &&
        createPortal(
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                ref={trigger}
                size="icon"
                variant="ghost"
                aria-label="Workspace tools"
                className="relative order-last text-muted-foreground"
              >
                <PanelRight />
                {!!browser.tabs.length && (
                  <span className="absolute top-1 right-1 size-2 rounded-full bg-primary" />
                )}
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent
              align="end"
              className="w-48"
              onCloseAutoFocus={(event) => {
                if (closeButton.current?.offsetWidth) event.preventDefault()
              }}
            >
              {views.map(({ id, icon: Icon, label, count }) => (
                <DropdownMenuItem key={id} className="min-h-10" onSelect={() => togglePanel(id)}>
                  <Icon />
                  {label}
                  <span className="ml-auto text-xs text-muted-foreground">
                    {count ?? (id === "browser" && browser.tabs.length ? "Active" : null)}
                  </span>
                </DropdownMenuItem>
              ))}
            </DropdownMenuContent>
          </DropdownMenu>,
          header
        )}
      <nav
        aria-label="Workspace tools"
        className="hidden w-12 shrink-0 flex-col items-center gap-1 border-l bg-sidebar py-2 lg:flex"
      >
        {views.map(({ id, label, icon: Icon, count }) => {
          const pressed = visibleTool === id
          const browsing = id === "browser" && !pressed && browser.tabs.length > 0
          return (
            <Tooltip key={id}>
              <TooltipTrigger asChild>
                <Button
                  aria-label={label}
                  aria-description={browsing ? "Browser active" : undefined}
                  aria-pressed={pressed}
                  variant={pressed ? "secondary" : "ghost"}
                  size="icon"
                  className={cn("relative", pressed && "text-primary")}
                  onPointerEnter={id === "files" ? () => void loadFiles() : undefined}
                  onClick={() => togglePanel(id)}
                >
                  <Icon />
                  {browsing ? (
                    <span
                      aria-hidden
                      className="absolute top-0.5 right-0.5 size-2 rounded-full bg-primary ring-2 ring-sidebar"
                    />
                  ) : null}
                  {count ? (
                    <span className="absolute top-0 right-0 min-w-3.5 rounded-full bg-primary px-0.5 text-[11px] leading-3.5 text-primary-foreground tabular-nums">
                      {count}
                    </span>
                  ) : null}
                </Button>
              </TooltipTrigger>
              <TooltipContent side="left">{label}</TooltipContent>
            </Tooltip>
          )
        })}
      </nav>
    </>
  )
}

function WorkspaceResizeHandle({
  label,
  width,
  min,
  max,
  onResize,
}: {
  label: string
  width: number
  min: number
  max: number
  onResize: (width: number) => void
}) {
  const drag = useRef<{ start: number; x: number; panel: HTMLElement }>(null)
  return (
    <div
      role="separator"
      tabIndex={0}
      aria-label={label}
      aria-orientation="vertical"
      aria-valuemin={min}
      aria-valuemax={max}
      aria-valuenow={width}
      className="edge-line absolute inset-y-0 -left-1.5 z-30 hidden w-3 cursor-col-resize touch-none after:left-1.25 lg:block"
      onKeyDown={(event) => {
        if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") return
        event.preventDefault()
        onResize(Math.min(max, Math.max(min, width + (event.key === "ArrowLeft" ? 16 : -16))))
      }}
      onPointerDown={(event) => {
        const panel = event.currentTarget.parentElement
        if (!panel || !event.isPrimary || event.button !== 0) return
        event.currentTarget.setPointerCapture(event.pointerId)
        drag.current = { start: panel.offsetWidth, x: event.clientX, panel }
      }}
      onPointerMove={(event) => {
        if (!drag.current || !event.currentTarget.hasPointerCapture(event.pointerId)) return
        const { start, x, panel } = drag.current
        const next = Math.min(max, Math.max(min, start + x - event.clientX))
        panel.style.flexBasis = `${next}px`
      }}
      onLostPointerCapture={() => {
        if (!drag.current) return
        // Commit the constrained width once. A drag never rerenders the chat.
        const next = drag.current.panel.offsetWidth
        drag.current.panel.style.flexBasis = `${next}px`
        drag.current = null
        if (next !== width) onResize(next)
      }}
    />
  )
}
