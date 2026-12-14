import type { Route } from "next"
import type { ReactNode } from "react"
import { CloudOff, FileQuestionMark } from "lucide-react"
import { Button } from "@/components/ui/button"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { Empty, EmptyContent, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { StateIllustration } from "@/components/state-illustration"
import { GoBackButton } from "@/components/go-back-button"

/** ErrorState renders as server markup; only its buttons hydrate, keeping every boundary's chunk small. */
export function ErrorState({
  action,
  digest,
  kind,
  retry,
}: {
  action?: { href: Route; label: string }
  digest?: string
  kind?: "not-found"
  retry?: ReactNode
}) {
  const missing = kind === "not-found"
  return (
    <Empty className="min-h-80 gap-5 rounded-none border-0 py-10" role="alert">
      <EmptyHeader className="gap-3">
        <EmptyMedia className="mb-1">
          <StateIllustration
            icon={missing ? FileQuestionMark : CloudOff}
            badge={missing ? "?" : "!"}
          />
        </EmptyMedia>
        <EmptyTitle className="text-base font-semibold">
          <h1>{missing ? "Page not found" : "Page could not load"}</h1>
        </EmptyTitle>
        {digest ? (
          <p className="font-mono text-xs text-muted-foreground">Reference: {digest}</p>
        ) : null}
      </EmptyHeader>
      <EmptyContent className="flex-row flex-wrap justify-center">
        <GoBackButton />
        {retry}
        {action ? (
          <Button asChild>
            <a href={action.href}>{action.label}</a>
          </Button>
        ) : null}
      </EmptyContent>
    </Empty>
  )
}

/** Frames an error state inside the app shell, or as the page's only landmark when standalone. */
export function ErrorFrame({
  children,
  standalone = false,
}: {
  children: ReactNode
  standalone?: boolean
}) {
  const body = (
    <div className="flex w-full min-w-0 flex-1 items-center justify-center p-4 md:p-6">
      {children}
    </div>
  )
  return standalone ? (
    <main className="flex min-h-svh w-full flex-col" id="main-content">
      {body}
    </main>
  ) : (
    <div className="flex min-w-0 flex-1 flex-col">
      <div className="px-4 pt-4.5 md:px-6 md:pt-6.5">
        <SidebarTrigger className="-ml-1.5" />
      </div>
      {body}
    </div>
  )
}
