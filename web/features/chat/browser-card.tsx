"use client"

import type { ComponentProps, ReactNode } from "react"
import { ArrowDownToLine, ChevronDown, ChevronRight, Globe, Minus } from "lucide-react"
import { Button } from "@/components/ui/button"
import type { Activity, BrowserEntry } from "@/features/transcript/timeline"
import { WorkGroup } from "@/features/transcript/work"
import { formatByteSize } from "@/lib/format"
import { cn } from "@/lib/utils"
import {
  browserStatus,
  DownloadFile,
  LiveDot,
  RecordingDot,
  StopRecording,
} from "./browser-controls"
import { BrowserLogin } from "./browser-login"
import { useBrowserSession, type BrowserActivity } from "./browser-session"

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
  const { step, progress, parts, running, live } = entry
  if (live)
    return (
      <LiveBrowser activity={{ step, progress }}>
        {parts.length ? (
          <WorkGroup parts={parts} active={running} title={step} openTitle="Steps" {...details} />
        ) : null}
      </LiveBrowser>
    )
  if (parts.length)
    return <WorkGroup parts={parts} active={false} title={summary(entry)} {...details} />
  return (
    <p className={quietRow}>
      <Globe aria-hidden className="size-4 shrink-0" />
      <span className="truncate" title={entry.sites.join(", ")}>
        {summary(entry)}
      </span>
    </p>
  )
}

/** Shows a sub-agent's browsing once it has opened a page of its own. */
export function DelegatedBrowser({ task, since }: NonNullable<Activity["delegated"]>) {
  const { tabs } = useBrowserSession()
  const browsing = tabs.some((tab) => !tab.manual && (tab.reveal ?? 0) > since)
  return browsing ? <LiveBrowser activity={{ step: "Browsing", progress: task }} /> : null
}

function LiveBrowser({ activity, children }: { activity: BrowserActivity; children?: ReactNode }) {
  const {
    agentName,
    tab,
    isPrivate,
    controlling,
    canOperate,
    busy,
    action,
    takeControl,
    open,
    openPanel,
    closePanel,
    folded,
    setFolded,
    setCardSlot,
    setApprovalSlot,
    fullscreen,
    isRecording,
    recording,
    downloadingBytes,
  } = useBrowserSession()
  const status = browserStatus({ tab, isPrivate, controlling, agentName, activity })
  const needsHelp = Boolean(tab?.needsHelp) && !controlling && !isPrivate
  const waiting = isPrivate || controlling || needsHelp
  // Taking control needs a connected viewer, so a page asking for help stays in view.
  const preview = !isPrivate && !controlling && !open

  if (controlling && tab?.login)
    return (
      <div className="my-1 w-full max-w-md">
        <BrowserLogin login={tab.login} busy={busy} action={action} onInspect={openPanel} />
      </div>
    )

  if (preview && folded && !needsHelp)
    return (
      <div className="flex max-w-full items-center gap-1">
        <button
          type="button"
          aria-label={`Show browser preview. ${status.title}`}
          className={cn(
            quietRow,
            "-ml-1.5 min-w-0 px-1.5 outline-none hover:bg-muted hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring"
          )}
          onClick={() => setFolded(false)}
        >
          {isRecording ? <RecordingDot /> : <LiveDot />}
          <span className="truncate">{status.title}</span>
          <ChevronDown aria-hidden className="size-4 shrink-0" />
        </button>
        <StopRecording />
      </div>
    )

  const Icon = status.icon
  let detail: ReactNode = status.detail
  const downloading = downloadingBytes !== undefined
  if (!waiting)
    detail = (
      <>
        {isRecording ? <RecordingDot /> : <LiveDot />}
        {downloading ? (
          <span className="flex items-center gap-1 tabular-nums">
            <ArrowDownToLine role="img" aria-label="Downloading" className="size-3.5" />
            {formatByteSize(downloadingBytes)}
          </span>
        ) : (
          <>
            {isRecording ? "Recording" : "Browser"}
            {status.detail ? (
              <>
                <span aria-hidden>·</span>
                <span className="truncate">{status.detail}</span>
              </>
            ) : null}
          </>
        )}
      </>
    )
  const framed = !open
  return (
    <section
      aria-label="Browser activity"
      className={cn(
        "group/browser my-1 w-full max-w-md",
        framed && "rounded-2xl border bg-background px-2.5 pb-2.5 shadow-xs"
      )}
    >
      <div className={cn("flex items-center gap-0.5", framed && "py-2.5 pl-1")}>
        <button
          type="button"
          aria-expanded={open}
          title={open ? "Close browser" : "Open browser"}
          className="flex min-w-0 flex-1 items-center gap-3 rounded-lg text-left outline-none focus-visible:ring-2 focus-visible:ring-ring"
          onClick={open ? closePanel : openPanel}
        >
          <Icon aria-hidden className="size-5.5 shrink-0 stroke-[1.6] text-muted-foreground" />
          <span className="min-w-0 flex-1">
            <span aria-live="polite" className="block truncate text-[15px] leading-5 font-medium">
              {status.title}
            </span>
            <span className="mt-0.5 flex items-center gap-1.5 truncate text-[13px] leading-4 text-muted-foreground">
              {detail}
            </span>
          </span>
        </button>
        {framed ? <StopRecording /> : null}
        {preview ? (
          <>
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
          </>
        ) : null}
      </div>
      {recording && !isRecording && framed ? (
        <div className="pb-2">
          <DownloadFile file={recording} />
        </div>
      ) : null}
      {preview ? (
        <div className="relative aspect-[1.6] overflow-hidden rounded-[9px] bg-muted has-[+div:not(:empty)]:hidden">
          {tab ? <div ref={setCardSlot} className="[container-type:size] size-full" /> : null}
          <button
            type="button"
            tabIndex={-1}
            aria-hidden
            className="absolute inset-0 cursor-zoom-in rounded-[9px] ring-1 ring-foreground/10 ring-inset"
            onClick={openPanel}
          />
        </div>
      ) : null}
      {needsHelp && framed ? (
        <Button
          className="mt-2.5 w-full"
          disabled={!canOperate || busy}
          onClick={() => void takeControl()}
        >
          Sign in
        </Button>
      ) : null}
      {controlling && framed ? (
        <Button className="w-full" onClick={openPanel}>
          Open browser
        </Button>
      ) : null}
      {!fullscreen && <div ref={setApprovalSlot} className="not-empty:mt-2.5" />}
      {children ? <div className={cn(framed && "-mb-1 px-1 pt-1.5")}>{children}</div> : null}
    </section>
  )
}
