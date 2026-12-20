import { ArrowLeft, ArrowRight, Globe, LockKeyhole, RefreshCw, X } from "lucide-react"
import { Button } from "@/components/ui/button"
import type { useBrowser } from "./use-browser"

export function BrowserNavigation({
  tab,
  tabs,
  control,
  busy,
  action,
  setSelected,
}: ReturnType<typeof useBrowser>) {
  if (!tab || (!control && tabs.length < 2)) return null
  const url = URL.canParse(tab.url) ? new URL(tab.url) : undefined
  const Icon = url?.protocol === "https:" ? LockKeyhole : Globe
  return (
    <nav aria-label="Browser navigation" className="flex min-w-0 flex-1 items-center gap-1">
      {control && (
        <>
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label="Back"
            disabled={busy || !tab.canGoBack}
            onClick={() => void action({ operation: "history", delta: -1 })}
          >
            <ArrowLeft />
          </Button>
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label="Forward"
            disabled={busy || !tab.canGoForward}
            onClick={() => void action({ operation: "history", delta: 1 })}
          >
            <ArrowRight />
          </Button>
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={tab.loading ? "Stop loading" : "Reload"}
            disabled={busy && !tab.loading}
            onClick={() => void action({ operation: tab.loading ? "stopLoading" : "reload" })}
          >
            {tab.loading ? <X /> : <RefreshCw />}
          </Button>
        </>
      )}
      <Icon
        className="mx-1 size-3.5 shrink-0 text-muted-foreground"
        aria-label={url?.protocol === "https:" ? "HTTPS" : "Website"}
      />
      <span className="min-w-0 flex-1 truncate text-xs font-medium" title={tab.url}>
        {url?.host || "Browser"}
      </span>
      {tabs.length > 1 && (
        <select
          aria-label="Switch tab"
          className="max-w-1/4 truncate rounded-md border bg-background p-1 text-xs"
          value={tab.id}
          onChange={(event) => setSelected(event.target.value)}
        >
          {tabs.map((item) => (
            <option key={item.id} value={item.id}>
              {item.title || item.url}
            </option>
          ))}
        </select>
      )}
    </nav>
  )
}
