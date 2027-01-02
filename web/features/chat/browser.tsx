"use client"

import { CircleAlert, Globe, X } from "lucide-react"
import { useEffect, useEffectEvent, useState } from "react"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Spinner } from "@/components/ui/spinner"
import { formatByteSize } from "@/lib/format"
import { cn } from "@/lib/utils"
import { BrowserControl, DownloadFile } from "./browser-controls"
import { BrowserNavigation } from "./browser-navigation"
import { useBrowserSession } from "./browser-session"

export function Browser({ visible }: { visible: boolean }) {
  const {
    tab,
    isPrivate,
    query,
    addressInput,
    downloads,
    downloadingBytes,
    clearDownloads,
    compact,
    fullscreen,
    setPanelSlot,
    setApprovalSlot,
  } = useBrowserSession()
  // Opening an empty browser leaves the person ready to type, unless they are typing elsewhere.
  const focusAddress = useEffectEvent(() => {
    if (!tab && document.activeElement instanceof HTMLButtonElement) addressInput.current?.focus()
  })
  useEffect(() => {
    if (!visible) return
    // The press that opened this moves focus to its own button first.
    const frame = requestAnimationFrame(() => focusAddress())
    return () => cancelAnimationFrame(frame)
  }, [visible])
  return (
    <section aria-label="Browser" className="flex min-h-0 flex-1 flex-col">
      <BrowserNavigation />
      {compact ? null : <BrowserControl />}
      <div className="relative flex min-h-0 flex-1 bg-background">
        {visible ? (
          // Mounted before the first page, so that page opens at the right size.
          <div
            ref={setPanelSlot}
            className={cn(
              "[container-type:size] absolute inset-0",
              (!tab || isPrivate) && "invisible"
            )}
          />
        ) : null}
        {tab?.error && !isPrivate ? (
          <BrowserNotice key={`${tab.id}:${tab.error}`} message={tab.error} />
        ) : null}
        {!tab && !isPrivate && query.isError ? (
          <Empty>
            <EmptyHeader>
              <EmptyMedia variant="icon">
                <Globe />
              </EmptyMedia>
              <EmptyTitle>Can’t reach the browser</EmptyTitle>
            </EmptyHeader>
            <EmptyContent>
              <Button onClick={() => void query.refetch()}>Retry</Button>
            </EmptyContent>
          </Empty>
        ) : null}
      </div>
      {downloads.length > 0 || downloadingBytes !== undefined ? (
        <div aria-label="Downloads" className="flex shrink-0 items-center border-t">
          <div className="flex max-h-24 min-w-0 flex-1 flex-wrap gap-1 overflow-auto p-1">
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
              className="m-1"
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
      {compact ? <BrowserControl /> : null}
    </section>
  )
}

function BrowserNotice({ message }: { message: string }) {
  const [dismissed, setDismissed] = useState(false)
  if (dismissed) return null
  return (
    <div
      role="status"
      className="absolute inset-x-2 bottom-3 mx-auto flex w-fit items-center gap-2 rounded-lg border bg-popover py-1 pr-1 pl-3 text-xs text-popover-foreground shadow-sm"
    >
      <CircleAlert aria-hidden className="size-4 shrink-0 text-muted-foreground" />
      {message}
      <Button
        aria-label="Dismiss"
        variant="ghost"
        size="icon-sm"
        onClick={() => setDismissed(true)}
      >
        <X />
      </Button>
    </div>
  )
}
