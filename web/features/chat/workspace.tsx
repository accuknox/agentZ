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
  Settings2,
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
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover"
import { Button } from "@/components/ui/button"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { cn } from "@/lib/utils"
import { BrowserStatus, StopRecording } from "./browser-controls"
import { useBrowserSession } from "./browser-session"

const BrowserSites = dynamic(
  () => import("./browser-sites").then((module) => module.BrowserSites),
  { ssr: false }
)

const Browser = dynamic(() => import("./browser").then((module) => module.Browser), { ssr: false })

const FilesWorkspace = dynamic(
  () => import("./files-workspace").then((module) => module.FilesWorkspace),
  {
    ssr: false,
    loading: () => (
      <div
        role="status"
        className="flex flex-1 items-center justify-center text-sm text-muted-foreground"
      >
        Loading files...
      </div>
    ),
  }
)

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
  const humanControl = browser.isPrivate || browser.controlling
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
  const closeButton = useRef<HTMLButtonElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  const aside = useRef<HTMLElement>(null)
  useEffect(() => {
    if (!overlay) return
    // A menu that opened the panel is gone by the time focus returns.
    const active = document.activeElement
    const previous =
      active?.closest("[role=menu]") || active === document.body ? trigger.current : active
    const frame = requestAnimationFrame(() => closeButton.current?.focus({ preventScroll: true }))
    return () => {
      cancelAnimationFrame(frame)
      if (previous instanceof HTMLElement && previous.isConnected)
        previous.focus({ preventScroll: true })
    }
  }, [overlay])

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

  const togglePanel = (id: string) => {
    setExpanded(false)
    const opening = visibleTool !== id
    setPanel({ tab: id, docked: opening })
    if (opening && id === "browser" && readiness.kind === "asleep") wake()
  }

  const onKeyDown = useEffectEvent((event: KeyboardEvent) => {
    if (event.defaultPrevented) return
    if (event.key === "Escape" && overlay && !fullscreen && event.target === closeButton.current) {
      togglePanel(tab)
      return
    }
    if (!(event.ctrlKey || event.metaKey) || !event.shiftKey || event.code !== "KeyB") return
    event.preventDefault()
    event.stopPropagation()
    const tool = active ?? views[0]
    if (tool) togglePanel(tool.id)
  })
  useEffect(() => {
    const listener = (event: KeyboardEvent) => onKeyDown(event)
    window.addEventListener("keydown", listener, true)
    return () => window.removeEventListener("keydown", listener, true)
  }, [])

  if (!views.length) return null
  let expandLabel = expanded ? "Restore panel size" : "Expand panel"
  if (tab === "browser") expandLabel = expanded ? "Exit fullscreen" : "Fullscreen"

  return (
    <>
      <FocusScope
        asChild
        trapped={docked && fullscreen}
        loop={docked && fullscreen}
        onMountAutoFocus={(event) => event.preventDefault()}
        onUnmountAutoFocus={(event) => event.preventDefault()}
      >
        <aside
          ref={aside}
          role={docked && fullscreen ? "dialog" : undefined}
          aria-modal={(docked && fullscreen) || undefined}
          aria-label="Workspace panel"
          onKeyDown={(event) => {
            // Keys meant for a controlled page never arrive here unhandled.
            if (event.key !== "Escape" || event.defaultPrevented || !docked || !fullscreen) return
            event.stopPropagation()
            if (compact) browser.closePanel()
            else setExpanded(false)
          }}
          data-overlay={overlay || undefined}
          className={cn(
            "min-h-0 min-w-0 shrink-0 flex-col bg-background",
            docked
              ? "absolute inset-0 z-30 flex lg:relative lg:inset-auto lg:z-auto lg:w-auto lg:max-w-[calc(100%-22rem)] lg:border-l"
              : "contents",
            docked &&
              expanded &&
              "lg:absolute lg:inset-y-0 lg:right-12 lg:left-0 lg:z-30 lg:w-auto lg:max-w-none",
            docked && fullscreen && "fixed inset-0 z-50 lg:fixed lg:inset-0 lg:z-50"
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
              "flex h-(--workspace-topbar-height) shrink-0 items-center gap-2 border-b px-3",
              !docked && "hidden"
            )}
          >
            <span className="text-sm font-semibold">{active?.label}</span>
            {visibleTool === "browser" && !away ? (
              <>
                <BrowserStatus />
                <StopRecording />
              </>
            ) : null}
            <span className="flex-1" />
            {visibleTool === "browser" && !away && agent?.capabilities.modify && sessionId ? (
              <Popover>
                <PopoverTrigger asChild>
                  <Button
                    variant="ghost"
                    size="icon-sm"
                    title="Site data"
                    aria-label="Manage site data"
                  >
                    <Settings2 />
                  </Button>
                </PopoverTrigger>
                <PopoverContent
                  align="end"
                  className="max-h-(--radix-popover-content-available-height) w-[min(24rem,92vw)] overflow-y-auto"
                >
                  <BrowserSites
                    workspaceId={workspaceId}
                    agentName={agentName}
                    sessionId={sessionId}
                  />
                </PopoverContent>
              </Popover>
            ) : null}
            {active?.count !== undefined ? (
              <span className="text-xs text-muted-foreground tabular-nums">
                {active.count} {active.count === 1 ? "file" : "files"}
              </span>
            ) : null}
            <Button
              className="hidden lg:inline-flex"
              aria-label={expandLabel}
              title={expandLabel}
              size="icon-sm"
              variant="ghost"
              onClick={() => setExpanded(!expanded)}
            >
              {expanded ? <Minimize2 /> : <Maximize2 />}
            </Button>
            <Button
              ref={closeButton}
              aria-label="Close workspace panel"
              title="Close workspace panel"
              size="icon-sm"
              variant="ghost"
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
          const active = pressed || (id === "browser" && humanControl)
          const showActivity = id === "browser" && !active && !!browser.tabs.length
          return (
            <Tooltip key={id}>
              <TooltipTrigger asChild>
                <Button
                  aria-label={label}
                  aria-description={showActivity ? "Browser active" : undefined}
                  aria-pressed={pressed}
                  variant={active ? "secondary" : "ghost"}
                  size="icon"
                  className={cn("relative", active && "text-primary")}
                  onClick={() => togglePanel(id)}
                >
                  <Icon />
                  {showActivity && (
                    <span
                      aria-hidden="true"
                      className="absolute top-0.5 right-0.5 size-2 rounded-full bg-primary ring-2 ring-sidebar"
                    />
                  )}
                  {count !== undefined && count > 0 ? (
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
  const drag = useRef<{ width: number; x: number }>(null)
  return (
    <div
      role="separator"
      tabIndex={0}
      aria-label={label}
      aria-orientation="vertical"
      aria-valuemin={min}
      aria-valuemax={max}
      aria-valuenow={width}
      className="absolute inset-y-0 left-0 z-30 hidden w-1 cursor-col-resize touch-none transition-colors hover:bg-border focus-visible:bg-ring lg:block"
      onKeyDown={(event) => {
        if (event.key !== "ArrowLeft" && event.key !== "ArrowRight") return
        event.preventDefault()
        onResize(Math.min(max, Math.max(min, width + (event.key === "ArrowLeft" ? 16 : -16))))
      }}
      onPointerDown={(event) => {
        event.currentTarget.setPointerCapture(event.pointerId)
        drag.current = { width, x: event.clientX }
      }}
      onPointerMove={(event) => {
        if (!drag.current) return
        onResize(Math.min(max, Math.max(min, drag.current.width + drag.current.x - event.clientX)))
      }}
      onLostPointerCapture={() => {
        drag.current = null
      }}
    />
  )
}
