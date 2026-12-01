"use client"

import * as React from "react"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { dayjs } from "@/lib/format"
import { cn } from "@/lib/utils"

type RelativeDateTimeProps = {
  value: string | number | Date
  exact?: boolean
  className?: string
}

export function RelativeDateTime({ value, exact = false, className }: RelativeDateTimeProps) {
  const [now, setNow] = React.useState(Date.now)

  React.useEffect(() => {
    if (exact) return
    const interval = window.setInterval(() => setNow(Date.now()), 60_000)
    return () => window.clearInterval(interval)
  }, [exact])

  const date = dayjs(value)
  const exactLabel = date.tz(dayjs.tz.guess()).format("LLLL z")
  const age = now - date.valueOf()
  const relativeLabel = Math.abs(age) < 60_000 ? "just now" : date.from(now)
  const timestamp = (
    <time
      className={cn("text-muted-foreground tabular-nums", className)}
      dateTime={date.toISOString()}
      suppressHydrationWarning
      tabIndex={exact ? undefined : 0}
    >
      {exact ? exactLabel : relativeLabel}
    </time>
  )

  if (exact) return timestamp

  return (
    <Tooltip>
      <TooltipTrigger asChild>{timestamp}</TooltipTrigger>
      <TooltipContent>{exactLabel}</TooltipContent>
    </Tooltip>
  )
}
