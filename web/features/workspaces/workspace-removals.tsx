"use client"

import { useRouter } from "next/navigation"
import { useEffect } from "react"
import type { listWorkspaceRemovals } from "@/data/cleanup"

import { RemovalTable } from "@/components/removal-table"
type Deletions = Awaited<ReturnType<typeof listWorkspaceRemovals>>

export function WorkspaceRemovals({ rows }: { rows: Deletions }) {
  const router = useRouter()
  const waiting = rows.some((row) => row.phase !== "abandoned")
  useEffect(() => {
    if (!waiting) return
    const timer = window.setInterval(() => {
      if (document.visibilityState === "visible") router.refresh()
    }, 10000)
    return () => window.clearInterval(timer)
  }, [router, waiting])

  return (
    <RemovalTable
      title="Workspace deletions"
      rows={rows.map((row) => ({
        ...row,
        outcome: row.phase === "abandoned" ? "unverified" : "pending",
      }))}
    />
  )
}
