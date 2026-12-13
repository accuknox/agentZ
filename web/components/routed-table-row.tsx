"use client"

import type { Route } from "next"
import { useRouter } from "@bprogress/next/app"
import type { ComponentProps, MouseEvent } from "react"
import { TableRow } from "@/components/ui/table"
import { cn } from "@/lib/utils"

type RoutedTableRowProps<T extends string> = Omit<
  ComponentProps<typeof TableRow>,
  "onAuxClick" | "onClick"
> & {
  href: Route<T>
}

/** Pointer shortcut for a row whose primary cell holds the real link to `href`. */
export function RoutedTableRow<T extends string>({
  className,
  href,
  ...props
}: RoutedTableRowProps<T>) {
  const router = useRouter()

  function blocksRowNavigation(target: EventTarget | null, row: HTMLTableRowElement) {
    return (
      !(target instanceof Node) ||
      !row.contains(target) ||
      (target instanceof Element && target.closest("a,button,input,select,textarea") !== null)
    )
  }

  function open(event: MouseEvent<HTMLTableRowElement>) {
    if (blocksRowNavigation(event.target, event.currentTarget)) return
    if (event.metaKey || event.ctrlKey) {
      window.open(href, "_blank", "noopener,noreferrer")
      return
    }
    router.push(href)
  }

  return (
    <TableRow
      {...props}
      className={cn("cursor-pointer touch-manipulation", className)}
      onAuxClick={(event) => {
        if (event.button !== 1 || blocksRowNavigation(event.target, event.currentTarget)) return
        window.open(href, "_blank", "noopener,noreferrer")
      }}
      onClick={open}
    />
  )
}
