"use client"

import { ArrowLeft, ArrowRight } from "lucide-react"
import { Button } from "@/components/ui/button"
import { useTokenPagination } from "@/lib/use-token-pagination"

export function TablePagination({
  canGoNext,
  canGoPrevious,
  goNext,
  goPrevious,
  pending = false,
  page,
}: {
  canGoNext: boolean
  canGoPrevious: boolean
  goNext: () => void
  goPrevious: () => void
  pending?: boolean
  page?: number
}) {
  const previous = canGoPrevious && !pending
  const next = canGoNext && !pending
  return (
    <nav
      aria-label="Table pagination"
      className="flex items-center justify-end gap-2 px-2 [&_button[aria-disabled=true]]:opacity-50"
    >
      {page !== undefined && (
        <span className="mr-auto pl-2 text-xs text-muted-foreground tabular-nums">Page {page}</span>
      )}
      <Button
        variant="ghost"
        size="sm"
        aria-disabled={!previous}
        tabIndex={previous ? 0 : -1}
        onClick={previous ? goPrevious : undefined}
      >
        <ArrowLeft data-icon="inline-start" />
        Previous
      </Button>
      <Button
        variant="ghost"
        size="sm"
        aria-disabled={!next}
        tabIndex={next ? 0 : -1}
        onClick={next ? goNext : undefined}
      >
        Next
        <ArrowRight data-icon="inline-end" />
      </Button>
    </nav>
  )
}

export function TokenTablePagination({
  nextPageToken,
  onNavigate,
  pageTokenKey = "page_token",
  pinned,
}: {
  nextPageToken: string
  onNavigate?: () => void
  pageTokenKey?: string
  pinned?: Record<string, string>
}) {
  const pagination = useTokenPagination({ pageTokenKey, tokenStackKey: "token_stack" })
  const hasNextPage = nextPageToken.length > 0
  if (!hasNextPage && !pagination.canGoPrevious) return null

  return (
    <TablePagination
      canGoNext={hasNextPage}
      canGoPrevious={pagination.canGoPrevious}
      goNext={() => {
        onNavigate?.()
        pagination.goNext(nextPageToken, pinned)
      }}
      goPrevious={() => {
        onNavigate?.()
        pagination.goPrevious()
      }}
      pending={pagination.pending}
    />
  )
}
