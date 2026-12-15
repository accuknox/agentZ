"use client"

import {
  experimental_streamedQuery as streamedQuery,
  queryOptions,
  useQuery,
  type QueryKey,
} from "@tanstack/react-query"
import { follow, type Page } from "./stream"

type StreamedRows<Row, Event> = {
  queryKey: QueryKey
  rows: Row[]
  enabled?: boolean
  id: (row: Row) => string
  updates: (event: Event) => Row[]
  watch: (options: { signal: AbortSignal; sseMaxRetryAttempts: 1 }) => Promise<{
    stream: AsyncIterable<Event>
  }>
}

export function streamedRowsOptions<Row, Event>(
  { queryKey, rows, enabled = rows.length > 0, id, updates, watch }: StreamedRows<Row, Event>,
  page?: Page
) {
  const ids = new Set(rows.map(id))
  return queryOptions({
    queryKey,
    enabled,
    queryFn: streamedQuery<Event, Map<string, Row>>({
      initialValue: new Map(),
      reducer: (current, event) => {
        const next = new Map(current)
        for (const row of updates(event)) {
          const key = id(row)
          if (ids.has(key)) next.set(key, row)
        }
        return next
      },
      streamFn: ({ signal }) =>
        follow(
          signal,
          async (connection) => {
            const { stream } = await watch({ signal: connection, sseMaxRetryAttempts: 1 })
            return stream
          },
          undefined,
          page
        ),
    }),
    // Inherited rows come only from the latest server page, never the workspace watch.
    select: (live) => rows.map((row) => live.get(id(row)) ?? row),
    refetchOnMount: "always",
    refetchOnReconnect: false,
    refetchOnWindowFocus: false,
    retry: false,
    staleTime: Infinity,
  })
}

export function useStreamedRows<Row, Event>(options: StreamedRows<Row, Event>): Row[] {
  const query = useQuery(streamedRowsOptions(options))
  return query.data ?? options.rows
}
