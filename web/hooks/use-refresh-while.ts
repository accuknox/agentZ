"use client"

import { useRouter } from "next/navigation"
import { useEffect } from "react"

/** useRefreshWhile re-renders the route every 10 seconds while it is active and visible. */
export function useRefreshWhile(active: boolean) {
  const router = useRouter()
  useEffect(() => {
    if (!active) return
    const timer = window.setInterval(() => {
      if (document.visibilityState === "visible") router.refresh()
    }, 10_000)
    return () => window.clearInterval(timer)
  }, [active, router])
}
