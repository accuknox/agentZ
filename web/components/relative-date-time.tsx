"use client"

import * as React from "react"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { dayjs, guessTimeZone } from "@/lib/format"
import { cn } from "@/lib/utils"

const minute = 60_000
const listeners = new Set<() => void>()
let timer = 0

const currentMinute = () => Math.floor(Date.now() / minute) * minute
const serverMinute = () => null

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

export function useIsPast(value: Date) {
  return React.useSyncExternalStore(
    subscribe,
    () => value.getTime() <= Date.now(),
    () => false
  )
}

export function RelativeDateTime({
  value,
  className,
}: {
  value: string | number | Date
  className?: string
}) {
  const now = React.useSyncExternalStore<number | null>(subscribe, currentMinute, serverMinute)

  const date = dayjs(value)
  const relativeLabel =
    now === null
      ? date.utc().format("MMM D, YYYY")
      : Math.abs(now - date.valueOf()) < minute
        ? "just now"
        : date.from(now)
  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <time
          className={cn("text-muted-foreground tabular-nums", className)}
          dateTime={date.toISOString()}
          tabIndex={0}
        >
          {relativeLabel}
        </time>
      </TooltipTrigger>
      <TooltipContent>
        <ExactDateTime value={value} />
      </TooltipContent>
    </Tooltip>
  )
}

// Time-zone formatting costs about ten relative labels, so it waits for the tooltip to open.
function ExactDateTime({ value }: { value: string | number | Date }) {
  return dayjs(value).tz(guessTimeZone()).format("LLLL z")
}
