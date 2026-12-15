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
  /**
   * snapshots: every event lists every watched row.
   * changes: each connection opens with a snapshot, then sends changed rows and DELETE events.
   */
  events: "snapshots" | "changes"
  id: (row: Row) => string
  /** Whether the watch reports this row. Other rows show as the page lists them. */
  watched?: (row: Row) => boolean
  updates: (event: Event) => Row[]
  watch: (options: {
    signal: AbortSignal
    sseMaxRetryAttempts: 1
    onSseEvent: (event: { event?: string }) => void
  }) => Promise<{ stream: AsyncIterable<Event> }>
}

type Change<Row> = { rows: Row[]; kind: "snapshot" | "upsert" | "delete" }

export function streamedRowsOptions<Row, Event>(
  { queryKey, rows, events, id, watched = () => true, updates, watch }: StreamedRows<Row, Event>,
  page?: Page
) {
  return queryOptions({
    queryKey,
    enabled: rows.some(watched),
    queryFn: streamedQuery<Change<Row>, Map<string, Row>>({
      initialValue: new Map(),
      reducer: (live, { rows, kind }) => {
        const next = new Map(kind === "snapshot" ? [] : live)
        for (const row of rows) {
          if (kind === "delete") next.delete(id(row))
          else next.set(id(row), row)
        }
        return next
      },
      streamFn: ({ signal }) =>
        follow(
          signal,
          async (connection) => {
            let deleted = false
            const { stream } = await watch({
              signal: connection,
              sseMaxRetryAttempts: 1,
              // Only the SSE event name marks a deletion. The stream yields just the data.
              onSseEvent: (event) => {
                deleted = event.event === "DELETE"
              },
            })
            return (async function* (): AsyncGenerator<Change<Row>> {
              let kind: "snapshot" | "upsert" = "snapshot"
              for await (const event of stream) {
                yield { rows: updates(event), kind: deleted ? "delete" : kind }
                if (!deleted && events === "changes") kind = "upsert"
              }
            })()
          },
          undefined,
          page
        ),
    }),
    // Rows come only from the latest server page. The watch updates or removes watched ones.
    select: (live) =>
      rows.flatMap((row) => {
        if (!watched(row)) return [row]
        const latest = live.get(id(row))
        return latest ? [latest] : []
      }),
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
