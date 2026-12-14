"use client"

import {
  experimental_streamedQuery as streamedQuery,
  queryOptions,
  useQuery,
  type QueryKey,
} from "@tanstack/react-query"

/**
 * useStreamedRows keeps server-rendered rows live by applying a watch
 * stream's updates in place. The stream reconnects with backoff.
 */
export function useStreamedRows<Row, Event>({
  queryKey,
  rows,
  enabled = rows.length > 0,
  id,
  updates,
  stream,
}: {
  queryKey: QueryKey
  rows: Row[]
  enabled?: boolean
  id: (row: Row) => string
  updates: (event: Event) => Row[]
  stream: (signal: AbortSignal) => Promise<AsyncIterable<Event>>
}): Row[] {
  const query = useQuery(
    queryOptions({
      queryKey,
      enabled,
      placeholderData: rows,
      queryFn: streamedQuery<Event, Row[]>({
        initialValue: rows,
        reducer: (current, event) => {
          const next = new Map(updates(event).map((row) => [id(row), row]))
          return current.map((row) => next.get(id(row)) ?? row)
        },
        refetchMode: "reset",
        streamFn: ({ signal }) => stream(signal),
      }),
      refetchOnMount: "always",
      refetchOnReconnect: "always",
      refetchOnWindowFocus: false,
      retry: true,
      retryDelay: (attempt) => Math.min(1000 * 2 ** attempt, 10_000),
      staleTime: Infinity,
    })
  )
  return query.data ?? rows
}
