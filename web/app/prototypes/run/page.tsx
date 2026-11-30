"use client"

import dynamic from "next/dynamic"
import { notFound } from "next/navigation"

// Throwaway layout prototype for ticket 19; development builds only.
const RunPrototype = dynamic(() => import("./prototype"), { ssr: false })

export default function Page() {
  if (process.env.NODE_ENV !== "development") notFound()
  return <RunPrototype />
}
