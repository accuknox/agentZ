"use client"

import { useSelectedLayoutSegments } from "next/navigation"
import type { ReactNode } from "react"

export function WorkflowActions({ children }: { children: ReactNode }) {
  const [section, runName] = useSelectedLayoutSegments()
  return section === "runs" && runName ? null : children
}
