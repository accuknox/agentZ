"use client"

import { CircleAlert, Globe, LockKeyhole, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Spinner } from "@/components/ui/spinner"
import { formatByteSize } from "@/lib/format"
import { BrowserControls, DownloadFile } from "./browser-controls"
import { BrowserNavigation } from "./browser-navigation"
import { useBrowserSession } from "./browser-session"
import { BrowserTabs } from "./browser-tabs"

export function Browser({ visible }: { visible: boolean }) {
  const {
    tab,
    isPrivate,
    query,
    busy,
    openPage,
    downloads,
    downloadingBytes,
    clearDownloads,
    fullscreen,
    setPanelSlot,
    setApprovalSlot,
  } = useBrowserSession()
  const notice = tab?.error ?? (query.isError && tab ? "Reconnecting to the browser..." : undefined)
  return (
    <section aria-label="Browser" className="@container flex min-h-0 flex-1 flex-col">
      <BrowserTabs />
      <BrowserNavigation />
      {notice ? (
        <p role="status" className="flex items-center gap-2 border-b px-4 py-2 text-sm">
          <CircleAlert aria-hidden className="size-4 shrink-0 text-muted-foreground" />
          {notice}
        </p>
      ) : null}
      <div className="relative flex min-h-0 flex-1 bg-sidebar">
        {visible && tab ? (
          <div ref={setPanelSlot} className="[container-type:size] absolute inset-0" />
        ) : null}
        {isPrivate ? (
          // The view stays connected underneath, so a handback appears at once.
          <div className="absolute inset-0 flex bg-sidebar">
            <BrowserEmpty icon={<LockKeyhole />} title="Private session" />
          </div>
        ) : null}
        {!tab && !isPrivate && query.isLoading ? <Spinner className="m-auto" /> : null}
        {!tab && !isPrivate && !query.isLoading ? (
          <BrowserEmpty
            icon={<Globe />}
            title={query.isError ? "Can’t reach the browser" : "No open pages"}
          >
            <Button
              disabled={busy}
              onClick={() => void (query.isError ? query.refetch() : openPage())}
            >
              {busy ? <Spinner /> : null}
              {query.isError ? "Retry" : "Open browser"}
            </Button>
          </BrowserEmpty>
        ) : null}
      </div>
      {downloads.length > 0 || downloadingBytes !== undefined ? (
        <div aria-label="Downloads" className="flex shrink-0 items-center border-t">
          <div className="flex max-h-24 min-w-0 flex-1 flex-wrap gap-1 overflow-auto p-2">
            {downloadingBytes !== undefined ? (
              <span className="flex h-7 items-center gap-1.5 px-2.5 text-[0.8rem] text-muted-foreground tabular-nums">
                <Spinner className="size-3.5" aria-label="Downloading" />
                {formatByteSize(downloadingBytes)}
              </span>
            ) : null}
            {downloads.map((file) => (
              <DownloadFile key={file.id} file={file} />
            ))}
          </div>
          {downloads.length > 0 ? (
            <Button
              aria-label="Close downloads"
              variant="ghost"
              size="icon-sm"
              className="m-2"
              onClick={clearDownloads}
            >
              <X />
            </Button>
          ) : null}
        </div>
      ) : null}
      {visible && fullscreen && (
        <div ref={setApprovalSlot} className="shrink-0 not-empty:px-2 not-empty:pt-2" />
      )}
      <BrowserControls />
    </section>
  )
}

function BrowserEmpty({
  icon,
  title,
  children,
}: {
  icon: React.ReactNode
  title: string
  children?: React.ReactNode
}) {
  return (
    <Empty>
      <EmptyHeader>
        <EmptyMedia variant="icon">{icon}</EmptyMedia>
        <EmptyTitle>{title}</EmptyTitle>
      </EmptyHeader>
      {children ? <EmptyContent>{children}</EmptyContent> : null}
    </Empty>
  )
}
