import type { GatewayScope } from "@/lib/gateway/call"
import { infiniteQueryOptions, useInfiniteQuery } from "@tanstack/react-query"
import { CircleAlert } from "lucide-react"
import { useState } from "react"
import { TablePagination } from "@/components/table-pagination"
import { Alert, AlertDescription } from "@/components/ui/alert"

type CursorPage<T> = {
  rows: T[]
  nextPageToken: string
}

export function useCursorPage<T>(
  resource: string,
  gatewayScope: GatewayScope,
  sort: string,
  initial: CursorPage<T> | undefined,
  load: (signal: AbortSignal, pageToken?: string) => Promise<CursorPage<T>>
) {
  const [cursor, setCursor] = useState({ sort, index: 0 })
  if (cursor.sort !== sort) setCursor({ sort, index: 0 })
  const query = useInfiniteQuery(
    infiniteQueryOptions({
      queryKey: ["sandbox-selection", resource, gatewayScope, sort],
      initialPageParam: "",
      initialData: initial ? { pages: [initial], pageParams: [""] } : undefined,
      queryFn: ({ signal, pageParam }) => load(signal, pageParam || undefined),
      getNextPageParam: (page) => page.nextPageToken || undefined,
      staleTime: Infinity,
      gcTime: 0,
      retry: false,
    })
  )
  const index = cursor.index
  const page = query.data?.pages[index]
  return {
    rows: page?.rows ?? [],
    pending: query.isFetching,
    error: query.error,
    canGoNext: !!page?.nextPageToken,
    canGoPrevious: index > 0,
    goPrevious: () => setCursor({ sort, index: Math.max(index - 1, 0) }),
    goNext: async () => {
      if (!page?.nextPageToken) return
      if (!query.data?.pages[index + 1] && !(await query.fetchNextPage()).data?.pages[index + 1])
        return
      setCursor((current) => (current.sort === sort ? { sort, index: index + 1 } : current))
    },
  }
}
export function SelectionPagination({ page }: { page: ReturnType<typeof useCursorPage> }) {
  return (
    <div className="space-y-2">
      {page.error ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden="true" />
          <AlertDescription>{page.error.message}</AlertDescription>
        </Alert>
      ) : null}
      <TablePagination
        canGoNext={page.canGoNext}
        canGoPrevious={page.canGoPrevious}
        goNext={page.goNext}
        goPrevious={page.goPrevious}
        pending={page.pending}
      />
    </div>
  )
}
