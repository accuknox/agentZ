"use client"

import type { Route } from "next"
import { TabsGroup, TabIndicator } from "@/components/interior/tabs"
import { SelectionLink } from "@/components/page-selection"
import { usePathname, useSearchParams } from "next/navigation"
import { useLayoutEffect, useRef } from "react"
import { tabsListVariants } from "@/components/ui/tabs"
import { cn } from "@/lib/utils"

export type RouteTab<T extends string = string> = {
  href: Route<T>
  activePath?: Route<T>
  label: string
  disabled?: boolean
}

export function RouteTabs<T extends string>({
  label,
  tabs,
}: {
  label: string
  tabs: readonly RouteTab<T>[]
}) {
  const pathname = usePathname()
  const searchParams = useSearchParams()
  const current = searchParams.size ? `${pathname}?${searchParams}` : pathname
  const active = tabs.reduce<RouteTab<T> | undefined>((selected, tab) => {
    const path = tab.activePath ?? tab.href
    let matches = pathname === path || pathname.startsWith(`${path}/`)
    if (!tab.activePath && tab.href.includes("?")) matches = current === tab.href
    if (!matches) {
      return selected
    }

    if (!selected || path.length > (selected.activePath ?? selected.href).length) {
      return tab
    }

    return selected
  }, undefined)
  const navRef = useRef<HTMLElement>(null)
  const activeHref = active?.href

  // A deep link or narrow layout can leave the selected tab outside the strip's scrolled range.
  useLayoutEffect(() => {
    const nav = navRef.current
    if (!nav || !activeHref) return
    const reveal = () => {
      const tab = nav.querySelector('[aria-current="page"]')
      if (!tab) return
      const strip = nav.getBoundingClientRect()
      const { left, right } = tab.getBoundingClientRect()
      if (left < strip.left) nav.scrollLeft -= strip.left - left
      else if (right > strip.right) nav.scrollLeft += right - strip.right
    }
    const observer = new ResizeObserver(reveal)
    observer.observe(nav)
    return () => observer.disconnect()
  }, [activeHref])

  return (
    <TabsGroup>
      <nav
        aria-label={label}
        ref={navRef}
        className="no-scrollbar min-w-0 overflow-x-auto overflow-y-hidden overscroll-x-contain"
      >
        <div
          className="group/tabs flex gap-2 data-horizontal:flex-col"
          data-orientation="horizontal"
        >
          <div className={cn(tabsListVariants(), "min-w-max")} data-variant="default">
            {tabs.map((tab) =>
              tab.disabled ? (
                <span
                  aria-disabled="true"
                  className={cn(routeTabClassName, "pointer-events-none opacity-50")}
                  key={tab.href}
                >
                  {tab.label}
                </span>
              ) : (
                <SelectionLink
                  aria-current={active === tab ? "page" : undefined}
                  className={routeTabClassName}
                  data-active={active === tab ? "" : undefined}
                  href={tab.href}
                  key={tab.href}
                >
                  {active === tab ? <TabIndicator className="dark:bg-input/50" /> : null}
                  {tab.label}
                </SelectionLink>
              )
            )}
          </div>
        </div>
      </nav>
    </TabsGroup>
  )
}

const routeTabClassName = cn(
  "relative isolate inline-flex h-[calc(100%-1px)] flex-1 items-center justify-center gap-1.5 rounded-md border border-transparent px-2.5 py-0.5 text-sm font-medium whitespace-nowrap text-foreground/60 transition-[background-color,border-color,color,box-shadow] hover:bg-background/70 hover:text-foreground focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50 focus-visible:outline-1 focus-visible:outline-ring",
  "data-active:text-foreground data-active:shadow-sm dark:data-active:border-input dark:data-active:text-foreground"
)
