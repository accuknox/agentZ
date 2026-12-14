"use client"

import type { Route } from "next"
import { useSearchParams } from "next/navigation"
import { RouteTabs, type RouteTab } from "@/components/route-tabs"
import type { RuntimeTelemetryTab } from "@/data/types"
import { tabsListVariants } from "@/components/ui/tabs"
import { cn } from "@/lib/utils"

export function TelemetryTabs({ basePath }: { basePath: string }) {
  const searchParams = useSearchParams()

  const href = (tab: RuntimeTelemetryTab): Route => {
    const next = new URLSearchParams(searchParams.toString())
    next.delete("agent_name")
    next.delete("telemetry_page_token")
    next.delete("telemetry_token_stack")
    const query = next.toString()
    const path = tab === "process" ? basePath : `${basePath}/${tab}`

    if (!query) {
      return path as Route
    }

    return `${path}?${query}` as Route
  }

  const tabs = [
    { href: href("process"), activePath: basePath as Route, label: "Process" },
    { href: href("file"), activePath: `${basePath}/file` as Route, label: "File" },
    { href: href("network"), activePath: `${basePath}/network` as Route, label: "Network" },
  ] satisfies RouteTab[]

  return <RouteTabs label="Runtime telemetry" tabs={tabs} />
}

export function TelemetryTabsSkeleton() {
  return (
    <div className="no-scrollbar flex min-w-0 flex-col overflow-x-auto overflow-y-hidden overscroll-x-contain">
      <div className={cn(tabsListVariants(), "min-w-max")} aria-hidden="true">
        {["Process", "File", "Network"].map((label) => (
          <span
            className="inline-flex h-[calc(100%-1px)] flex-1 items-center justify-center rounded-md border border-transparent px-2.5 py-0.5 text-sm font-medium whitespace-nowrap text-foreground"
            key={label}
          >
            {label}
          </span>
        ))}
      </div>
    </div>
  )
}
