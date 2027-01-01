import { useState } from "react"
import { ArrowLeft, ArrowRight, Globe, LockKeyhole, RefreshCw, X } from "lucide-react"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { useBrowserSession } from "./browser-session"

export const siteName = (url = "") =>
  URL.canParse(url) ? new URL(url).host.replace(/^www\./, "") : ""

// People type addresses without a scheme. Anything that cannot be a web
// address is reported instead of guessed at.
function webAddress(text: string) {
  const value = text.trim()
  const address = /^https?:\/\//i.test(value) ? value : `https://${value}`
  return value && !/\s/.test(value) && URL.canParse(address) ? address : undefined
}

export function BrowserNavigation() {
  const { tab, controlling, busy, action } = useBrowserSession()
  const [draft, setDraft] = useState<string>()
  if (!tab || tab.private) return null
  const url = URL.canParse(tab.url) ? new URL(tab.url) : undefined
  const blank = !url?.host
  const secure = url?.protocol === "https:"
  const Icon = secure ? LockKeyhole : Globe
  const icon = (
    <Icon
      className="size-3.5 shrink-0 text-muted-foreground"
      aria-label={secure ? "Secure connection" : "Website"}
    />
  )
  return (
    <nav
      aria-label="Browser navigation"
      className="flex shrink-0 items-center gap-1 border-b px-3 py-2"
    >
      {controlling ? (
        <>
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label="Back"
            title="Back"
            disabled={busy || !tab.canGoBack}
            onClick={() => void action({ operation: "history", delta: -1 })}
          >
            <ArrowLeft />
          </Button>
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label="Forward"
            title="Forward"
            disabled={busy || !tab.canGoForward}
            onClick={() => void action({ operation: "history", delta: 1 })}
          >
            <ArrowRight />
          </Button>
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={tab.loading ? "Stop loading" : "Reload"}
            title={tab.loading ? "Stop loading" : "Reload"}
            disabled={(busy && !tab.loading) || blank}
            onClick={() => void action({ operation: tab.loading ? "stopLoading" : "reload" })}
          >
            {tab.loading ? <X /> : <RefreshCw />}
          </Button>
          <form
            className="relative min-w-0 flex-1"
            onSubmit={(event) => {
              event.preventDefault()
              const address = webAddress(draft ?? tab.url)
              if (!address) {
                toast.error("Enter a web address")
                return
              }
              setDraft(undefined)
              if (document.activeElement instanceof HTMLElement) document.activeElement.blur()
              void action({ operation: "navigate", url: address })
            }}
          >
            <span className="pointer-events-none absolute inset-y-0 left-2.5 flex items-center">
              {icon}
            </span>
            <Input
              key={tab.id}
              aria-label="Address"
              placeholder="Enter a web address"
              inputMode="url"
              autoCapitalize="none"
              autoComplete="off"
              autoCorrect="off"
              spellCheck={false}
              className="pl-8"
              autoFocus={blank}
              value={draft ?? (blank ? "" : tab.url)}
              onFocus={(event) => event.currentTarget.select()}
              onChange={(event) => setDraft(event.currentTarget.value)}
              onBlur={() => setDraft(undefined)}
            />
          </form>
        </>
      ) : (
        <p
          title={tab.url}
          className="flex h-8 min-w-0 flex-1 items-center gap-2 rounded-lg bg-muted px-2.5 text-[13px] text-muted-foreground"
        >
          {icon}
          <span className="truncate">
            <span className="font-medium text-foreground">{url?.host || "New tab"}</span>
            {url?.host ? `${url.pathname}${url.search}`.replace(/^\/$/, "") : null}
          </span>
        </p>
      )}
    </nav>
  )
}
