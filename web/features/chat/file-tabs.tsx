import * as React from "react"
import { Code2, X } from "lucide-react"
import { useFileWorkspace } from "./file-workspace-store"
import { Button } from "@/components/ui/button"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { FileTypeIcon } from "./directory-tree"
import { type Draft, EditorPane } from "./file-editor"

export type Confirmation = {
  description: string
  label: string
  onConfirm: () => void
  title: string
}

export function FileTabs({
  agentName,
  workspaceId,
  workspaceKey,
  explorerWidth,
  editorWidth,
  onEditorOpenChange,
  drafts,
  setDrafts,
  setConfirmation,
  reducedMotion,
}: {
  agentName: string
  workspaceId: string
  workspaceKey: string
  explorerWidth: number
  editorWidth: number
  onEditorOpenChange: (open: boolean) => void
  drafts: Record<string, Draft>
  setDrafts: React.Dispatch<React.SetStateAction<Record<string, Draft>>>
  setConfirmation: (confirmation: Confirmation) => void
  reducedMotion: boolean
}) {
  const { closeTab, setSelected, roots } = useFileWorkspace()
  const rootState = roots[workspaceKey]
  const tabsRef = React.useRef<HTMLDivElement>(null)
  const tabScrollFrame = React.useRef<number | null>(null)
  const tabScrollTarget = React.useRef(0)
  const [tabOverflow, setTabOverflow] = React.useState({ left: false, right: false })

  const selected = rootState?.selected ?? null
  const tabs = rootState?.tabs ?? []

  const setSelectedDraft = React.useCallback(
    (draft: Draft) => {
      if (!selected) {
        return
      }
      setDrafts((current) => ({ ...current, [selected]: draft }))
    },
    [selected, setDrafts]
  )

  const updateTabOverflow = React.useCallback(() => {
    const element = tabsRef.current
    if (!element) return
    const left = element.scrollLeft > 2
    const right = element.scrollLeft + element.clientWidth < element.scrollWidth - 2
    setTabOverflow((current) => {
      if (current.left === left && current.right === right) return current
      return { left, right }
    })
  }, [])

  const stopTabScroll = React.useCallback(() => {
    if (tabScrollFrame.current === null) return
    window.cancelAnimationFrame(tabScrollFrame.current)
    tabScrollFrame.current = null
  }, [])

  const scrollTabsBy = React.useCallback(
    (delta: number) => {
      const element = tabsRef.current
      if (!element) return

      if (tabScrollFrame.current === null) {
        tabScrollTarget.current = element.scrollLeft
      }
      const maxScroll = element.scrollWidth - element.clientWidth
      const boundedDelta = Math.max(-120, Math.min(120, delta))
      tabScrollTarget.current = Math.max(
        0,
        Math.min(maxScroll, tabScrollTarget.current + boundedDelta)
      )
      if (reducedMotion) {
        element.scrollLeft = tabScrollTarget.current
        return
      }
      if (tabScrollFrame.current !== null) return

      const tick = () => {
        const current = tabsRef.current
        if (!current) {
          tabScrollFrame.current = null
          return
        }

        const currentMaxScroll = current.scrollWidth - current.clientWidth
        tabScrollTarget.current = Math.max(0, Math.min(currentMaxScroll, tabScrollTarget.current))
        const distance = tabScrollTarget.current - current.scrollLeft
        if (Math.abs(distance) < 0.5) {
          current.scrollLeft = tabScrollTarget.current
          tabScrollFrame.current = null
          return
        }

        current.scrollLeft += distance * 0.2
        tabScrollFrame.current = window.requestAnimationFrame(tick)
      }
      tabScrollFrame.current = window.requestAnimationFrame(tick)
    },
    [reducedMotion]
  )

  React.useEffect(() => {
    return stopTabScroll
  }, [stopTabScroll])

  React.useEffect(() => {
    const element = tabsRef.current
    if (!element) return

    updateTabOverflow()
    element.addEventListener("scroll", updateTabOverflow, { passive: true })
    const observer = new ResizeObserver(updateTabOverflow)
    observer.observe(element)
    return () => {
      element.removeEventListener("scroll", updateTabOverflow)
      observer.disconnect()
    }
  }, [tabs.length, updateTabOverflow])

  React.useEffect(() => {
    if (!selected) {
      stopTabScroll()
      return
    }
    const element = tabsRef.current
    if (!element) return

    stopTabScroll()
    const tab = Array.from(element.querySelectorAll<HTMLElement>("[data-file-tab]")).find(
      (item) => item.dataset.fileTab === selected
    )
    tab?.scrollIntoView({ block: "nearest", inline: "nearest" })
    updateTabOverflow()
  }, [selected, stopTabScroll, updateTabOverflow])

  return (
    <div
      className="absolute inset-y-0 z-10 w-(--editor-width) overflow-hidden transition-[width] duration-200 ease-linear starting:w-0"
      style={{ right: explorerWidth, "--editor-width": `${editorWidth}px` } as React.CSSProperties}
    >
      <section
        className="flex h-full min-w-0 flex-col bg-background"
        style={{ width: editorWidth }}
      >
        <div className="flex h-9 shrink-0 items-stretch overflow-hidden border-b border-transparent">
          <div className="relative flex min-w-0 flex-1 overflow-hidden">
            {tabOverflow.left ? (
              <div className="pointer-events-none absolute inset-y-0 left-0 z-20 w-6 bg-linear-to-r from-background to-transparent" />
            ) : null}
            {tabOverflow.right ? (
              <div className="pointer-events-none absolute inset-y-0 right-0 z-20 w-6 bg-linear-to-l from-background to-transparent" />
            ) : null}
            <div
              ref={tabsRef}
              aria-label="Open files"
              className="flex min-w-0 flex-1 scrollbar-none items-stretch overflow-x-auto overflow-y-hidden"
              onWheel={(event) => {
                if (event.ctrlKey || event.deltaY === 0) return
                if (Math.abs(event.deltaX) >= Math.abs(event.deltaY)) {
                  stopTabScroll()
                  return
                }

                const element = event.currentTarget
                const maxScroll = element.scrollWidth - element.clientWidth
                const position =
                  tabScrollFrame.current === null ? element.scrollLeft : tabScrollTarget.current
                const canScroll = event.deltaY < 0 ? position > 0 : position < maxScroll
                if (!canScroll) return

                event.preventDefault()
                const unit =
                  event.deltaMode === WheelEvent.DOM_DELTA_LINE
                    ? 32
                    : event.deltaMode === WheelEvent.DOM_DELTA_PAGE
                      ? element.clientWidth
                      : 1
                scrollTabsBy(event.deltaY * unit)
              }}
              role="tablist"
            >
              {tabs.map((tab) => (
                <div
                  className="group relative flex max-w-56 min-w-32 shrink-0 items-center text-sm text-muted-foreground transition-colors after:absolute after:inset-x-0 after:bottom-0 after:h-[3px] after:rounded-t-sm after:bg-primary after:opacity-0 after:content-[''] hover:text-foreground data-[active=true]:text-foreground data-[active=true]:after:opacity-100"
                  data-active={selected === tab.path}
                  data-file-tab={tab.path}
                  key={tab.path}
                >
                  <button
                    aria-selected={selected === tab.path}
                    className="flex h-full min-w-0 flex-1 items-center gap-1.5 px-3 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset"
                    onClick={() => setSelected(workspaceKey, tab.path)}
                    role="tab"
                    type="button"
                  >
                    <span className="flex size-4 shrink-0 items-center justify-center transition-opacity group-focus-within:opacity-0 group-hover:opacity-0">
                      <FileTypeIcon className="text-current" name={tab.name} />
                    </span>
                    <span className="min-w-0 flex-1 truncate">{tab.name}</span>
                    {drafts[tab.path]?.dirty ? (
                      <span
                        aria-hidden="true"
                        className="size-1.5 shrink-0 rounded-full bg-primary"
                      />
                    ) : null}
                  </button>
                  <Button
                    aria-label={`Close ${tab.name}`}
                    className="absolute left-1.5 z-10 size-7 shrink-0 text-muted-foreground opacity-0 transition-opacity group-focus-within:opacity-100 group-hover:opacity-100 hover:text-foreground focus-visible:opacity-100"
                    onClick={() => {
                      const close = () => {
                        setDrafts((current) => {
                          const next = { ...current }
                          delete next[tab.path]
                          return next
                        })
                        closeTab(workspaceKey, tab.path)
                        if (tabs.length === 1) {
                          onEditorOpenChange(false)
                        }
                      }
                      if (drafts[tab.path]?.dirty) {
                        setConfirmation({
                          description: `Your unsaved changes to ${tab.name} will be discarded.`,
                          label: "Discard changes",
                          onConfirm: close,
                          title: `Close ${tab.name}?`,
                        })
                        return
                      }
                      close()
                    }}
                    size="icon-sm"
                    variant="plain"
                  >
                    <X className="size-3.5" />
                  </Button>
                </div>
              ))}
            </div>
          </div>
          <div className="flex shrink-0 items-center gap-1 px-1.5">
            <Tooltip>
              <TooltipTrigger asChild>
                <Button
                  aria-label="Close editor"
                  className="shrink-0"
                  onClick={() => onEditorOpenChange(false)}
                  size="icon-sm"
                  variant="ghost"
                >
                  <X />
                </Button>
              </TooltipTrigger>
              <TooltipContent>Close editor</TooltipContent>
            </Tooltip>
          </div>
        </div>
        <div className="min-h-0 flex-1" role="tabpanel">
          {selected ? (
            <EditorPane
              agentName={agentName}
              draft={drafts[selected]}
              path={selected}
              setDraft={setSelectedDraft}
              workspaceId={workspaceId}
            />
          ) : (
            <div className="flex h-full flex-col items-center justify-center gap-3 text-sm text-muted-foreground">
              <div className="flex size-12 items-center justify-center rounded-2xl bg-muted">
                <Code2 className="size-5" />
              </div>
              No file selected
            </div>
          )}
        </div>
      </section>
    </div>
  )
}
