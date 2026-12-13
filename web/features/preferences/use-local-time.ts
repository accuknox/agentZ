"use client"

import { useSyncExternalStore } from "react"
import { dayjs } from "@/lib/format"

const subscribe = () => () => {}

// The server and hydration must agree even when midnight falls on different days.
export function useLocalTime() {
  return useSyncExternalStore(
    subscribe,
    () => dayjs,
    () => dayjs.utc
  )
}

export function useDateRangeLabel(from?: string, to?: string) {
  const localTime = useLocalTime()
  if (!from || !to) return
  return `${localTime(from).format("MMM D, YYYY")} - ${localTime(to).format("MMM D, YYYY")}`
}
