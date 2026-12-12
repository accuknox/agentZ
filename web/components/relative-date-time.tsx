"use client"

import * as React from "react"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { dayjs, guessTimeZone } from "@/lib/format"
import { cn } from "@/lib/utils"

const minute = 60_000
const listeners = new Set<() => void>()
let timer = 0

const currentMinute = () => Math.floor(Date.now() / minute) * minute

function notify() {
  for (const listener of listeners) listener()
}

function schedule() {
  timer = window.setTimeout(
    () => {
      notify()
      schedule()
    },
    minute - (Date.now() % minute)
  )
}

// Every relative date shares one timer that fires on minute boundaries while any is shown.
function subscribe(listener: () => void) {
  listeners.add(listener)
  if (listeners.size === 1) {
    schedule()
    document.addEventListener("visibilitychange", notify)
  }
  return () => {
    listeners.delete(listener)
    if (listeners.size) return
    window.clearTimeout(timer)
    document.removeEventListener("visibilitychange", notify)
  }
}

export function RelativeDateTime({
  value,
  className,
}: {
  value: string | number | Date
  className?: string
}) {
  const now = React.useSyncExternalStore(subscribe, currentMinute, currentMinute)

  const date = dayjs(value)
  const exactLabel = date.tz(guessTimeZone()).format("LLLL z")
  const age = now - date.valueOf()
  const relativeLabel = Math.abs(age) < minute ? "just now" : date.from(now)
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <time
          className={cn("text-muted-foreground tabular-nums", className)}
          dateTime={date.toISOString()}
          suppressHydrationWarning
          tabIndex={0}
        >
          {relativeLabel}
        </time>
      </TooltipTrigger>
      <TooltipContent>{exactLabel}</TooltipContent>
    </Tooltip>
  )
}
