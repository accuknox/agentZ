"use client"

import { useRouter, useSelectedLayoutSegments } from "next/navigation"
import { useEffect, type ReactNode } from "react"

/** While an organization is being deleted, only its existing clusters can still be managed. */
export function RemovalPages({ children, progress }: { children: ReactNode; progress: ReactNode }) {
  const router = useRouter()
  const [section, page] = useSelectedLayoutSegments()
  const managingClusters = children !== null && section === "clusters" && page !== "new"
  useEffect(() => {
    if (managingClusters) return
    const timer = window.setInterval(() => {
      if (document.visibilityState === "visible") router.refresh()
    }, 10_000)
    return () => window.clearInterval(timer)
  }, [managingClusters, router])

  return managingClusters ? children : progress
}
