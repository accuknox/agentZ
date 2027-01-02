"use client"

import { useLayoutEffect, useRef, type ComponentProps, type ReactNode } from "react"
import {
  ArrowDownToLine,
  ChevronDown,
  ChevronRight,
  Globe,
  LockKeyhole,
  Minus,
  MousePointer2,
  SquareMousePointer,
  type LucideIcon,
} from "lucide-react"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import type { BrowserEntry } from "@/features/transcript/timeline"
import { WorkGroup } from "@/features/transcript/work"
import { formatByteSize } from "@/lib/format"
import { cn } from "@/lib/utils"
import {
  DownloadFile,
  LiveDot,
  privateStatus,
  RecordingDot,
  StopRecording,
} from "./browser-controls"
import { BrowserLogin } from "./browser-login"
import { siteName } from "./browser-navigation"
import { useBrowserSession, type BrowserSession } from "./browser-session"

const quietRow =
  "flex min-h-8 max-w-full items-center gap-1.5 rounded-lg text-sm text-muted-foreground"

function summary({ sites, outcome }: BrowserEntry) {
  const [site] = sites
  const place = sites.length > 1 ? `${sites.length} sites` : site
  switch (outcome) {
    case "completed":
      return place ? `Browsed ${place}` : "Used the browser"
    case "partial":
      return place ? `Browsed ${place}, with problems` : "Browsing had problems"
    case "failed":
      return place ? `Couldn’t finish on ${place}` : "Browsing failed"
    case "stopped":
      return place ? `Stopped browsing ${place}` : "Browser stopped"
  }
}

type Details = Pick<ComponentProps<typeof WorkGroup>, "scope" | "onAgentFileOpen">

export function BrowserCard({ entry, ...details }: Details & { entry: BrowserEntry }) {
  const { step, parts, running, live } = entry
  const steps = parts.length > 0 && (
    <WorkGroup
      parts={parts}
      active={running}
      title={live ? step : summary(entry)}
      openTitle={live ? "Steps" : undefined}
      {...details}
    />
  )
  let content = steps
  if (live) content = <LiveBrowser>{steps}</LiveBrowser>
  return (
    <SmoothHeight>
      {content || (
        <p className={quietRow}>
          <Globe aria-hidden className="size-4 shrink-0" />
          <span className="truncate" title={entry.sites.join(", ")}>
            {summary(entry)}
          </span>
        </p>
      )}
    </SmoothHeight>
  )
}

/** Glides between the heights of its content, so nothing around it jumps. */
function SmoothHeight({ children }: { children: ReactNode }) {
  const outer = useRef<HTMLDivElement>(null)
  const inner = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const frame = outer.current
    const content = inner.current
    if (!frame || !content) return
    let shown = { width: content.offsetWidth, height: content.offsetHeight }
    let motion: Animation | undefined
    const observer = new ResizeObserver(() => {
      const next = { width: content.offsetWidth, height: content.offsetHeight }
      const from = motion?.playState === "running" ? frame.offsetHeight : shown.height
      const resized = next.width !== shown.width
      if (next.height === shown.height && !resized) return
      shown = next
      motion?.cancel()
      if (resized || matchMedia("(prefers-reduced-motion: reduce)").matches) return
      motion = frame.animate([{ height: `${from}px` }, { height: `${next.height}px` }], {
        duration: 180,
        easing: "cubic-bezier(0.2, 0, 0, 1)",
      })
    })
    observer.observe(content)
    return () => {
      motion?.cancel()
      observer.disconnect()
    }
  }, [])
  return (
    <div ref={outer} className="overflow-y-clip">
      <div ref={inner} className="flow-root">
        {children}
      </div>
    </div>
  )
}

/** Shows a sub-agent's browsing once it has opened a page of its own. */
export function DelegatedBrowser({ since }: { since: number }) {
  const { tabs } = useBrowserSession()
  return tabs.some((tab) => !tab.manual && (tab.reveal ?? 0) > since) ? <LiveBrowser /> : null
}

/** Names the page and what is happening to it. */
function describe(session: BrowserSession): { icon: LucideIcon; title: string; detail: string } {
  const { tab, isPrivate, controlling, signingIn, login, activity } = session
  const site = siteName(tab?.url)
  if (isPrivate) return { icon: MousePointer2, title: privateStatus(session), detail: "" }
  if (signingIn || (tab?.needsHelp && !controlling))
    return {
      icon: LockKeyhole,
      title: login?.kind === "code" ? "Verify your account" : "Sign in to continue",
      detail: siteName(login?.origin) || site,
    }
  if (controlling) return { icon: MousePointer2, title: "You have control", detail: site }
  // An untitled page reports its address, which is already shown.
  const named = tab?.title && tab.title !== "New tab" && !tab.title.includes(site || "://")
  const page = named ? tab.title : undefined
  return {
    icon: SquareMousePointer,
    title: activity?.progress ?? page ?? activity?.step ?? "Browser",
    detail: site || "Browser",
  }
}

function LiveBrowser({ children }: { children?: ReactNode }) {
  const session = useBrowserSession()
  const {
    tab,
    login,
    signingIn,
    unclaimed,
    open,
    openPanel,
    isRecording,
    recording,
    downloadingBytes,
    action,
    busy,
    closePanel,
    controlling,
    folded,
    fullscreen,
    hasFrame,
    isPrivate,
    setApprovalSlot,
    setCardSlot,
    setFolded,
    switching,
    takeControl,
  } = session
  const { icon: Icon, title, detail } = describe(session)
  const waiting = isPrivate || controlling || Boolean(tab?.needsHelp)
  const framed = !open || signingIn
  const dot = isRecording ? <RecordingDot /> : <LiveDot />

  if (folded && framed && !waiting)
    return (
      <div className="flex max-w-full items-center gap-1">
        <button
          type="button"
          aria-label={`Show browser preview. ${title}`}
          className={cn(
            quietRow,
            "-ml-1.5 min-w-0 px-1.5 outline-none hover:bg-muted hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring"
          )}
          onClick={() => setFolded(false)}
        >
          {dot}
          <span className="truncate">{title}</span>
          <ChevronDown aria-hidden className="size-4 shrink-0" />
        </button>
        <StopRecording />
      </div>
    )

  let status = <span className="truncate">{isRecording ? `Recording ${detail}` : detail}</span>
  if (downloadingBytes !== undefined)
    status = (
      <span className="flex items-center gap-1 tabular-nums">
        <ArrowDownToLine role="img" aria-label="Downloading" className="size-3.5" />
        {formatByteSize(downloadingBytes)}
      </span>
    )
  return (
    <section
      aria-label="Browser activity"
      className={cn(
        "group/browser mt-1 mb-3 w-full max-w-md",
        framed && "overflow-clip rounded-xl border bg-background px-2.5 pb-2.5 shadow-xs"
      )}
    >
      <div className={cn("flex items-center gap-0.5", framed && "py-2.5 pl-1")}>
        <button
          type="button"
          aria-expanded={open}
          title={open ? "Close browser" : "Open browser"}
          className="flex min-h-9.5 min-w-0 flex-1 items-center gap-3 rounded-lg text-left outline-none focus-visible:ring-2 focus-visible:ring-ring"
          onClick={open ? closePanel : openPanel}
        >
          <Icon aria-hidden className="size-5.5 shrink-0 stroke-[1.6] text-muted-foreground" />
          <span className="min-w-0 flex-1">
            <span aria-live="polite" className="block truncate text-[15px] leading-5 font-medium">
              {title}
            </span>
            <span className="mt-0.5 flex items-center gap-1.5 truncate text-[13px] leading-4 text-muted-foreground empty:hidden">
              {waiting ? (
                detail
              ) : (
                <>
                  {dot}
                  {status}
                </>
              )}
            </span>
          </span>
        </button>
        {framed ? <StopRecording /> : null}
        {framed && !waiting ? (
          <Button
            aria-label="Hide preview"
            title="Hide preview"
            size="icon"
            variant="ghost"
            className="text-muted-foreground opacity-0 group-focus-within/browser:opacity-100 group-hover/browser:opacity-100 pointer-coarse:opacity-100"
            onClick={() => setFolded(true)}
          >
            <Minus />
          </Button>
        ) : null}
        {framed && !signingIn ? (
          <Button
            aria-label="Open browser"
            title="Open browser"
            size="icon"
            variant="ghost"
            className="text-muted-foreground"
            onClick={openPanel}
          >
            <ChevronRight />
          </Button>
        ) : null}
      </div>
      {recording && !isRecording && framed ? (
        <div className="pb-2">
          <DownloadFile file={recording} />
        </div>
      ) : null}
      {framed ? (
        // Every state of the page shares this frame, so moving between them keeps the chat still.
        <div className="relative -mx-2.5 grid aspect-[1.6] overflow-clip bg-muted ring-1 ring-foreground/10 has-[+div:empty:last-child]:-mb-2.5 has-[+div:not(:empty)]:hidden">
          <div className="absolute inset-0">
            {hasFrame || isPrivate ? null : <Skeleton className="absolute inset-0 rounded-none" />}
            {tab ? (
              <div ref={setCardSlot} className="[container-type:size] relative size-full" />
            ) : null}
            <button
              type="button"
              tabIndex={-1}
              aria-hidden
              className="absolute inset-0 cursor-zoom-in"
              onClick={openPanel}
            />
          </div>
          {login ? (
            <BrowserLogin login={login} busy={busy} action={action} onInspect={openPanel} />
          ) : null}
          {unclaimed || tab?.controlledElsewhere ? (
            <div className="relative grid place-items-center bg-background/60 backdrop-blur-sm">
              <Button disabled={Boolean(switching)} onClick={() => void takeControl()}>
                {unclaimed ? "Sign in" : "Take control"}
              </Button>
            </div>
          ) : null}
        </div>
      ) : null}
      {!fullscreen && <div ref={setApprovalSlot} className="not-empty:mt-2.5" />}
      {children ? <div className={cn(framed && "-mb-1 px-1 pt-1.5")}>{children}</div> : null}
    </section>
  )
}
