"use client"

import { useRouter } from "next/navigation"
import { Fragment, type ReactNode } from "react"

/** Start a new draft on navigation, preserving it on refresh and browser Back. */
export function FormVisit({ children }: { children: ReactNode }) {
  const { bfcacheId } = useRouter()
  return <Fragment key={bfcacheId}>{children}</Fragment>
}
