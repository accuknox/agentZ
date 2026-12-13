"use client"

import type { Route } from "next"
import { usePathname, useRouter } from "next/navigation"
import { Suspense, useEffect } from "react"
import { routeFallback } from "@/lib/page-selection"
import { ErrorFrame, ErrorState } from "@/components/error-state"

/** Unknown saved paths recover only when this boundary actually mounts. */
export function MissingPage({ standalone = false }: { standalone?: boolean }) {
  return (
    <ErrorFrame standalone={standalone}>
      <Suspense fallback={<MissingPageState fallback="/" />}>
        <RecoveringMissingPageState />
      </Suspense>
    </ErrorFrame>
  )
}

function RecoveringMissingPageState() {
  const router = useRouter()
  const fallback = routeFallback(usePathname())
  useEffect(() => {
    if (new URLSearchParams(location.search).has("__restore")) {
      router.replace(`${fallback}?__recovered=1` as Route)
    }
  }, [fallback, router])
  return <MissingPageState fallback={fallback} />
}

function MissingPageState({ fallback }: { fallback: Route }) {
  return (
    <ErrorState action={{ href: fallback, label: "Return to available pages" }} kind="not-found" />
  )
}
