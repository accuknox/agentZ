"use client"

import { createPortal } from "react-dom"
import { ChatHeaderContext } from "./chat-context"
import { useMediaQuery } from "@/hooks/use-media-query"
import {
  DropdownMenu,
  DropdownMenuTrigger,
  DropdownMenuItem,
  DropdownMenuContent,
} from "@/components/ui/dropdown-menu"
import { useContext, useCallback, useEffect, useRef, useState, type ReactNode } from "react"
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
  watchAgentsQueryOptions,
} from "@/components/agent-readiness"
import { useFileWorkspace } from "./file-workspace-store"
import { Button } from "@/components/ui/button"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { cn } from "@/lib/utils"
import { browserQueryOptions } from "./browser-query"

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
  initialTool = "files",
  footer,
}: {
  agentName: string
  sessionId?: string
  workspaceId: string
  onPreviewerOpenChange: (open: boolean) => void
  tools?: WorkspaceTool[]
  initialTool?: string
  footer?: ReactNode
}): React.JSX.Element {
  const { pendingPreview } = useFileWorkspace()
  const { data: agents = [] } = useQuery(watchAgentsQueryOptions(workspaceId))
  const agent = agents.find((agent) => agent.name === agentName)
  // Tools talk to the Agent: none opens while it is away, and open ones stay
  // mounted behind the status so unsaved edits survive a sleep.
  const readiness = agentReadiness(agent)
  const away = readiness.kind !== "idle" && readiness.kind !== "unknown"
  const browserAvailable = !!sessionId && agent?.status === "IDLE" && agent.browser.enabled
  const [{ tab, docked }, setPanel] = useState({ tab: initialTool, docked: false })
  const visibleTool = docked ? tab : undefined
  const [visited, setVisited] = useState(() => new Set<string>())
  const [width, setWidth] = useState(480)
  const [expanded, setExpanded] = useState(false)
  const [editorOpen, setEditorOpen] = useState(false)
  const browser = useQuery({
    ...browserQueryOptions(workspaceId, agentName, sessionId),
    enabled: browserAvailable,
    refetchInterval: visibleTool === "browser" ? 3000 : 30000,
  })
  const humanControl = browser.data?.tabs.some((item) => item.owner === "human")
  const views: WorkspaceTool[] = [
    {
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
    },
  ]
  if (browserAvailable) {
    views.push({
      id: "browser",
      label: "Browser",
      icon: Globe,
      render: ({ visible }) => (
        <Browser
          agentName={agentName}
          sessionId={sessionId}
          workspaceId={workspaceId}
          visible={visible}
          query={browser}
        />
      ),
    })
  }
  views.push(...tools)
  const active = views.find((view) => view.id === tab)
  const toolAvailable = Boolean(active) || away
  const header = useContext(ChatHeaderContext)
  const compact = useMediaQuery("(width < 64rem)")
  const overlay = docked && (compact || expanded)
  const closeButton = useRef<HTMLButtonElement>(null)
  const trigger = useRef<HTMLButtonElement>(null)
  if (docked && !toolAvailable) setPanel({ tab: "files", docked: false })
  useEffect(() => {
    if (!overlay) return
    const previous = compact ? trigger.current : document.activeElement
    const frame = requestAnimationFrame(() => closeButton.current?.focus({ preventScroll: true }))
    return () => {
      cancelAnimationFrame(frame)
      if (previous instanceof HTMLElement && previous.isConnected)
        previous.focus({ preventScroll: true })
    }
  }, [overlay, compact])

  useEffect(() => {
    onPreviewerOpenChange(docked && tab === "files" && editorOpen)
    return () => onPreviewerOpenChange(false)
  }, [docked, tab, editorOpen, onPreviewerOpenChange])

  const [handledPreview, setHandledPreview] = useState<typeof pendingPreview>()
  if (pendingPreview?.agent === agentName && pendingPreview !== handledPreview) {
    setHandledPreview(pendingPreview)
    setExpanded(false)
    setPanel({ tab: "files", docked: true })
  }
  if (visibleTool && !visited.has(visibleTool) && !away) {
    setVisited(new Set(visited).add(visibleTool))
  }

  const togglePanel = useCallback((id: string) => {
    setExpanded(false)
    setPanel((current) => ({
      tab: id,
      docked: current.tab !== id || !current.docked,
    }))
  }, [])

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented) return
      if (event.key === "Escape" && overlay && event.target === closeButton.current) {
        togglePanel(tab)
        return
      }
      if (!(event.ctrlKey || event.metaKey) || !event.shiftKey || event.code !== "KeyB") return
      event.preventDefault()
      event.stopPropagation()
      togglePanel(toolAvailable ? tab : "files")
    }
    window.addEventListener("keydown", onKeyDown, true)
    return () => window.removeEventListener("keydown", onKeyDown, true)
  }, [tab, togglePanel, overlay, toolAvailable])

  return (
    <>
      <aside
        aria-label="Workspace panel"
        data-overlay={overlay || undefined}
        className={cn(
          "min-h-0 min-w-0 shrink-0 flex-col bg-background",
          docked
            ? "absolute inset-0 z-30 flex lg:relative lg:inset-auto lg:z-auto lg:w-auto lg:max-w-[calc(100%-22rem)] lg:border-l"
            : "contents",
          docked &&
            expanded &&
            "lg:absolute lg:inset-y-0 lg:right-12 lg:left-0 lg:z-30 lg:w-auto lg:max-w-none"
        )}
        style={docked ? { flexBasis: width } : undefined}
      >
        {docked && !expanded ? (
          <WorkspaceResizeHandle
            label="Resize workspace panel"
            width={width}
            min={360}
            max={1000}
            onResize={setWidth}
          />
        ) : null}
        <header
          className={cn(
            "flex h-(--workspace-topbar-height) shrink-0 items-center gap-2 border-b px-3",
            !docked && "hidden"
          )}
        >
          <span className="flex-1 text-sm font-semibold">{active?.label ?? "Browser"}</span>
          {active?.count !== undefined ? (
            <span className="text-xs text-muted-foreground tabular-nums">
              {active.count} {active.count === 1 ? "file" : "files"}
            </span>
          ) : null}
          {tab !== "browser" && (
            <Button
              className="hidden lg:inline-flex"
              aria-label={expanded ? "Restore panel size" : "Expand panel"}
              title={expanded ? "Restore panel size" : "Expand panel"}
              size="icon-sm"
              variant="ghost"
              onClick={() => setExpanded(!expanded)}
            >
              {expanded ? <Minimize2 /> : <Maximize2 />}
            </Button>
          )}
          <Button
            ref={closeButton}
            aria-label="Close workspace panel"
            title="Close workspace panel"
            size="icon-sm"
            variant="ghost"
            onClick={() => setPanel((current) => ({ tab: current.tab, docked: false }))}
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
                onClose: () =>
                  setPanel((current) =>
                    current.docked && current.tab === view.id
                      ? { tab: current.tab, docked: false }
                      : current
                  ),
              })}
            </div>
          ) : null
        )}
        {docked ? footer : null}
      </aside>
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
                {!!browser.data?.tabs.length && (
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
                    {count ?? (id === "browser" && browser.data?.tabs.length ? "Active" : null)}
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
          const showActivity = id === "browser" && !active && !!browser.data?.tabs.length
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
