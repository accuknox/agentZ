"use client"

import { RemovalTable } from "@/components/removal-table"
import type { listWorkspaceRemovals } from "@/data/retirement"
import { useRefreshWhile } from "@/hooks/use-refresh-while"

export function WorkspaceRemovals({
  rows,
}: {
  rows: Awaited<ReturnType<typeof listWorkspaceRemovals>>
}) {
  useRefreshWhile(rows.some((row) => row.phase !== "abandoned"))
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
