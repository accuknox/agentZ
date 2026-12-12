"use client"

import { queryOptions, useQuery, type QueryKey } from "@tanstack/react-query"
import { useRouter } from "next/navigation"
import { useEffect } from "react"

/**
 * useRefreshWhenSettled polls one cheap gateway read while server-rendered
 * state is pending, and refreshes the route only once that read settles.
 * Polling continues until the refreshed render reports the state settled.
 */
export function useRefreshWhenSettled({
  interval,
  pending,
  queryKey,
  settled,
}: {
  interval: number
  pending: boolean
  queryKey: QueryKey
  settled: (signal: AbortSignal) => Promise<boolean>
}) {
  const router = useRouter()
  const { data, dataUpdatedAt } = useQuery(
    queryOptions({
      enabled: pending,
      queryFn: ({ signal }) => settled(signal),
      queryKey,
      refetchInterval: interval,
      retry: false,
    })
  )

  useEffect(() => {
    if (pending && data) router.refresh()
  }, [data, dataUpdatedAt, pending, router])
}
