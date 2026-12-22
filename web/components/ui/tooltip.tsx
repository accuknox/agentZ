"use client"

import * as React from "react"
import { Tooltip as TooltipPrimitive } from "radix-ui"

import { cn } from "@/lib/utils"

function TooltipProvider({
  delayDuration = 0,
  ...props
}: React.ComponentProps<typeof TooltipPrimitive.Provider>) {
  return (
    <TooltipPrimitive.Provider
      data-slot="tooltip-provider"
      delayDuration={delayDuration}
      {...props}
    />
  )
}

function Tooltip(props: React.ComponentProps<typeof TooltipPrimitive.Root>) {
  return <TooltipPrimitive.Root data-slot="tooltip" {...props} />
}

function TooltipTrigger(props: React.ComponentProps<typeof TooltipPrimitive.Trigger>) {
  return <TooltipPrimitive.Trigger data-slot="tooltip-trigger" {...props} />
}

function TooltipContent({
  className,
  sideOffset = 0,
  children,
  ...props
}: React.ComponentProps<typeof TooltipPrimitive.Content>) {
  return (
    <TooltipPrimitive.Portal>
      <TooltipPrimitive.Content
        data-slot="tooltip-content"
        sideOffset={sideOffset}
        className={cn(
          "z-50 inline-flex w-fit max-w-xs origin-(--radix-tooltip-content-transform-origin) animate-in items-center gap-1.5 rounded-md bg-foreground px-3 py-1.5 text-xs text-background duration-150 fade-in-0 zoom-in-95 has-data-[slot=kbd]:pr-1.5 **:data-[slot=kbd]:relative **:data-[slot=kbd]:isolate **:data-[slot=kbd]:z-50 **:data-[slot=kbd]:rounded-sm data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=closed]:zoom-out-95",
          className
        )}
        {...props}
      >
        {children}
        <TooltipPrimitive.Arrow className="z-50 size-2.5 translate-y-[calc(-50%-2px)] rotate-45 rounded-xs bg-foreground fill-foreground" />
      </TooltipPrimitive.Content>
    </TooltipPrimitive.Portal>
  )
}

type DisabledReasonProps = {
  reason: string | undefined
  children: React.ReactElement
}

function DisabledReason({ reason, children }: DisabledReasonProps) {
  const descriptionId = React.useId()
  if (!reason) return children

  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span
          aria-describedby={descriptionId}
          className="inline-flex cursor-not-allowed rounded-md outline-none *:pointer-events-none *:grow focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-1 focus-visible:ring-offset-background"
          tabIndex={0}
        >
          {children}
        </span>
      </TooltipTrigger>
      <TooltipContent>{reason}</TooltipContent>
      <span className="sr-only" id={descriptionId}>
        {reason}
      </span>
    </Tooltip>
  )
}

// One observer serves every TruncatedText because tables can render hundreds.
const truncationListeners = new Map<Element, (truncated: boolean) => void>()
let truncationObserver: ResizeObserver | undefined

function observeTruncation(element: HTMLElement, onChange: (truncated: boolean) => void) {
  truncationObserver ??= new ResizeObserver((entries) => {
    for (const { target } of entries)
      truncationListeners.get(target)?.(target.scrollWidth > target.clientWidth + 1)
  })
  truncationListeners.set(element, onChange)
  truncationObserver.observe(element)
  return () => {
    truncationObserver?.unobserve(element)
    truncationListeners.delete(element)
  }
}

function TruncatedText({ className, value }: { className?: string; value: string }) {
  const ref = React.useRef<HTMLSpanElement>(null)
  const [truncated, setTruncated] = React.useState(false)

  // Re-observing on a new value delivers a fresh measurement before paint.
  React.useLayoutEffect(() => observeTruncation(ref.current!, setTruncated), [value])

  return (
    <Tooltip>
      <TooltipTrigger asChild>
        <span className={cn("truncate", className)} ref={ref} tabIndex={truncated ? 0 : undefined}>
          {value}
        </span>
      </TooltipTrigger>
      {truncated ? <TooltipContent>{value}</TooltipContent> : null}
    </Tooltip>
  )
}

export { DisabledReason, Tooltip, TooltipContent, TooltipProvider, TooltipTrigger, TruncatedText }
