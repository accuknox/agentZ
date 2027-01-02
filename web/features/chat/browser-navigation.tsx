import { useState } from "react"
import { ArrowLeft, ArrowRight, RefreshCw } from "lucide-react"
import { toast } from "sonner"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { cn } from "@/lib/utils"
import { useBrowserSession } from "./browser-session"
import progress from "./browser-progress.module.css"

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
  const { tab, tabKey, isPrivate, controlling, hasFrame, action, openPage } = useBrowserSession()
  const url = tab && !isPrivate && URL.canParse(tab.url) ? new URL(tab.url) : undefined
  const stoppable = controlling && tab?.loading
  return (
    <nav
      aria-label="Browser navigation"
      className={cn("relative flex h-11 shrink-0 items-center gap-0.5 px-2", !tab && "border-b")}
    >
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label="Back"
        title="Back"
        disabled={!controlling || !tab?.canGoBack}
        onClick={() => void action({ operation: "history", delta: -1 })}
      >
        <ArrowLeft />
      </Button>
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label="Forward"
        title="Forward"
        disabled={!controlling || !tab?.canGoForward}
        onClick={() => void action({ operation: "history", delta: 1 })}
      >
        <ArrowRight />
      </Button>
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label={stoppable ? "Stop loading" : "Reload"}
        title={stoppable ? "Stop loading" : "Reload"}
        disabled={!controlling || !url?.host}
        onClick={() => void action({ operation: stoppable ? "stopLoading" : "reload" })}
      >
        <RefreshCw className={cn(stoppable && "motion-safe:animate-spin")} />
      </Button>
      <AddressBar
        key={tab ? tabKey(tab.id) : "new"}
        url={url}
        readOnly={(Boolean(tab) || isPrivate) && !controlling}
        autoFocus={controlling && Boolean(tab) && !url?.host}
        onSubmit={(url) => void (tab ? action({ operation: "navigate", url }) : openPage(url))}
      />
      <span
        aria-hidden
        data-loading={Boolean(url?.host) && (tab?.loading || !hasFrame)}
        className={cn(progress.line, "absolute inset-x-0 bottom-0 z-10 h-0.5 bg-primary")}
      />
    </nav>
  )
}

function AddressBar({
  url,
  readOnly,
  autoFocus,
  onSubmit,
}: {
  url?: URL
  readOnly: boolean
  autoFocus: boolean
  onSubmit: (url: string) => void
}) {
  const { addressInput } = useBrowserSession()
  const [draft, setDraft] = useState<string>()
  const current = url?.host ? url.href : ""
  return (
    <form
      className="min-w-24 flex-1"
      onSubmit={(event) => {
        event.preventDefault()
        if (readOnly) return
        const address = webAddress(draft ?? current)
        if (!address) {
          toast.error("Enter a web address")
          return
        }
        setDraft(undefined)
        if (document.activeElement instanceof HTMLElement) document.activeElement.blur()
        onSubmit(address)
      }}
    >
      <Input
        ref={addressInput}
        aria-label="Address"
        placeholder="Enter a web address"
        inputMode="url"
        autoCapitalize="none"
        autoComplete="off"
        autoCorrect="off"
        spellCheck={false}
        readOnly={readOnly}
        className="text-ellipsis"
        autoFocus={autoFocus}
        value={draft ?? current}
        onFocus={(event) => event.currentTarget.select()}
        onKeyDown={(event) => {
          if (event.key !== "Escape") return
          event.preventDefault()
          event.stopPropagation()
          event.currentTarget.blur()
        }}
        onChange={(event) => setDraft(event.currentTarget.value)}
        onBlur={() => setDraft(undefined)}
      />
    </form>
  )
}
