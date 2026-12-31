"use client"

import { useSelectedLayoutSegments } from "next/navigation"
import type { ReactNode } from "react"
import { useRefreshWhile } from "@/hooks/use-refresh-while"

/** While an organization is being deleted, only its existing clusters can still be managed. */
export function RemovalPages({ children, progress }: { children: ReactNode; progress: ReactNode }) {
  const [section, page] = useSelectedLayoutSegments()
  const managingClusters = children !== null && section === "clusters" && page !== "new"
  useRefreshWhile(!managingClusters)
  return managingClusters ? children : progress
}
