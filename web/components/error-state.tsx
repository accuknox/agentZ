"use client"

import Link from "next/link"
import type { Route } from "next"
import { usePathname, useRouter } from "next/navigation"
import { useEffect, type ReactNode } from "react"
import { routeFallback } from "@/lib/page-selection"
import { ArrowLeft, CloudOff, FileQuestionMark, RefreshCw } from "lucide-react"

import { Button } from "@/components/ui/button"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { Empty, EmptyContent, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { StateIllustration } from "@/components/state-illustration"

export function ErrorState({
  action,
  error,
  kind,
  onRetry,
}: {
  action?: { href: Route; label: string }
  error?: Error & { digest?: string }
  kind?: "not-found"
  onRetry?: () => void
}) {
  useEffect(() => {
    if (error) {
      console.error(error)
    }
  }, [error])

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
        {error?.digest ? (
          <p className="font-mono text-xs text-muted-foreground">Reference: {error.digest}</p>
        ) : null}
      </EmptyHeader>
      <EmptyContent className="flex-row flex-wrap justify-center">
        <Button onClick={() => window.history.back()} type="button" variant="outline">
          <ArrowLeft data-icon="inline-start" />
          Go back
        </Button>
        {onRetry ? (
          <Button onClick={onRetry} type="button">
            <RefreshCw data-icon="inline-start" />
            Try again
          </Button>
        ) : null}
        {action ? (
          <Button asChild>
            <Link href={action.href}>{action.label}</Link>
          </Button>
        ) : null}
      </EmptyContent>
    </Empty>
  )
}

type RouteErrorProps = {
  error: Error & { digest?: string }
  retry: () => void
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

/** Unknown saved paths recover only when this boundary actually mounts. */
export function MissingPage({ standalone = false }: { standalone?: boolean }) {
  const pathname = usePathname()
  const router = useRouter()
  const fallback = routeFallback(pathname)
  useEffect(() => {
    if (new URLSearchParams(location.search).has("__restore")) {
      router.replace(`${fallback}?__recovered=1` as Route)
    }
  }, [fallback, router])
  return (
    <ErrorFrame standalone={standalone}>
      <ErrorState
        action={{ href: fallback, label: "Return to available pages" }}
        kind="not-found"
      />
    </ErrorFrame>
  )
}

/** Replaces the whole document body, outside any app shell. */
export function PageError({ error, retry }: RouteErrorProps) {
  return (
    <ErrorFrame standalone>
      <ErrorState error={error} onRetry={retry} />
    </ErrorFrame>
  )
}

export function NestedPageError({ error, retry }: RouteErrorProps) {
  return (
    <ErrorFrame>
      <ErrorState error={error} onRetry={retry} />
    </ErrorFrame>
  )
}
