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
}: {
  canGoNext: boolean
  canGoPrevious: boolean
  goNext: () => void
  goPrevious: () => void
  pending?: boolean
}) {
  return (
    <nav aria-label="Table pagination" className="flex items-center justify-end gap-2 px-2">
      <Button variant="ghost" size="sm" onClick={goPrevious} disabled={!canGoPrevious || pending}>
        <ArrowLeft data-icon="inline-start" />
        Previous
      </Button>
      <Button variant="ghost" size="sm" onClick={goNext} disabled={!canGoNext || pending}>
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
